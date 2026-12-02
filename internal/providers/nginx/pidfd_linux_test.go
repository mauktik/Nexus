// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Tests of planning/nginx-docker-runtime/test-cases.md TC-138 (WI 2.3): the
// shared pidfd send (D-15, A-54) against real processes on the T0 kernel.

package nginx

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// pidfdChildEnv makes the test binary, re-executed by TestPidfdSignal, the
// signal target instead of a test run (N-24: no TestMain is needed).
const pidfdChildEnv = "NEXUS_PIDFD_CHILD"

// pidfdShortWait is TC-138's "short wait".
const pidfdShortWait = 200 * time.Millisecond

// pidfdChildMain reports each SIGHUP it handles as a line on fd 3, after a
// first "ready" line, and otherwise blocks until it is killed.
func pidfdChildMain() {
	report := os.NewFile(3, "report")
	hups := make(chan os.Signal, 8)
	signal.Notify(hups, syscall.SIGHUP)
	if _, err := report.WriteString("ready\n"); err != nil {
		os.Exit(3)
	}
	for range hups {
		if _, err := report.WriteString("HUP\n"); err != nil {
			os.Exit(3)
		}
	}
}

// pidfdChild is one re-executed signal target and the lines it reported.
type pidfdChild struct {
	cmd   *exec.Cmd
	lines chan string
}

// startPidfdChild starts a target and waits for its "ready" line. A
// t.Cleanup kills and reaps it unless the test already did.
func startPidfdChild(t *testing.T) *pidfdChild {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestPidfdSignal$")
	cmd.Env = append(os.Environ(), pidfdChildEnv+"=1")
	cmd.ExtraFiles = []*os.File{w}
	if err := cmd.Start(); err != nil {
		t.Fatal(errors.Join(err, r.Close(), w.Close()))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	c := &pidfdChild{cmd: cmd, lines: make(chan string, 16)}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		_ = r.Close()
	})
	go func() {
		defer close(c.lines)
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			c.lines <- sc.Text()
		}
	}()
	select {
	case l := <-c.lines:
		if l != "ready" {
			t.Fatalf("the child's first line is %q, not ready", l)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the child did not report ready within 10s")
	}
	return c
}

// hups counts the HUP lines that arrive within d.
func (c *pidfdChild) hups(d time.Duration) int {
	n := 0
	deadline := time.After(d)
	for {
		select {
		case l, ok := <-c.lines:
			if !ok {
				return n
			}
			if l == "HUP" {
				n++
			}
		case <-deadline:
			return n
		}
	}
}

// pending reports, without blocking, whether a HUP line is already there.
func (c *pidfdChild) pending() bool {
	select {
	case l := <-c.lines:
		return l == "HUP"
	default:
		return false
	}
}

// openFDs counts the entries of /proc/self/fd.
func openFDs(t *testing.T) int {
	t.Helper()
	e, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(e)
}

// recordPidfdOpen wraps the pidfdOpen seam for one subtest: it appends
// "open" to order, then calls open (unix.PidfdOpen unless given).
func recordPidfdOpen(t *testing.T, order *[]string, open func(int, int) (int, error)) {
	t.Helper()
	saved := pidfdOpen
	t.Cleanup(func() { pidfdOpen = saved })
	pidfdOpen = func(pid, flags int) (int, error) {
		*order = append(*order, "open")
		return open(pid, flags)
	}
}

var errNotSame = errors.New("not the same process")

// nginx-docker-runtime TC-138: pidfdSignal sends only after same passes, through a pidfd opened
// first
// Owner WI 2.3. Type: integration (T0-linux). Requirements: FR-9 (as amended), CON-4 (as
// amended), ASM-6 (D-15, A-9, A-31, A-54).
func TestPidfdSignal(t *testing.T) {
	if os.Getenv(pidfdChildEnv) == "1" {
		pidfdChildMain()
		return
	}

	t.Run("same passes: one HUP, sent after the check", func(t *testing.T) {
		c := startPidfdChild(t)
		var order []string
		recordPidfdOpen(t, &order, unix.PidfdOpen)
		var early bool
		before := openFDs(t)
		err := pidfdSignal(c.cmd.Process.Pid, syscall.SIGHUP, func() error {
			order = append(order, "same")
			early = c.pending()
			return nil
		})
		after := openFDs(t)
		if err != nil {
			t.Fatalf("pidfdSignal: %v", err)
		}
		if !slices.Equal(order, []string{"open", "same"}) {
			t.Errorf("order %q; want [open same]", order)
		}
		if early {
			t.Error("a HUP line was on the pipe while same ran: the signal was sent before the check")
		}
		if n := c.hups(pidfdShortWait); n != 1 {
			t.Errorf("%d HUP lines within %s; want exactly 1", n, pidfdShortWait)
		}
		if n := c.hups(pidfdShortWait); n != 0 {
			t.Errorf("%d more HUP lines within a further %s; want none", n, pidfdShortWait)
		}
		if after != before {
			t.Errorf("%d open fds after the call, %d before: the pidfd was not closed", after, before)
		}
	})

	t.Run("same fails: its error, nothing sent", func(t *testing.T) {
		c := startPidfdChild(t)
		var order []string
		recordPidfdOpen(t, &order, unix.PidfdOpen)
		before := openFDs(t)
		err := pidfdSignal(c.cmd.Process.Pid, syscall.SIGHUP, func() error {
			order = append(order, "same")
			return errNotSame
		})
		after := openFDs(t)
		if !errors.Is(err, errNotSame) {
			t.Fatalf("pidfdSignal: %v; want errNotSame", err)
		}
		if !slices.Equal(order, []string{"open", "same"}) {
			t.Errorf("order %q; want [open same]", order)
		}
		if n := c.hups(pidfdShortWait); n != 0 {
			t.Errorf("%d HUP lines within %s; want none", n, pidfdShortWait)
		}
		if err := syscall.Kill(c.cmd.Process.Pid, 0); err != nil || c.cmd.ProcessState != nil {
			t.Errorf("the child is not running: kill 0 %v, state %v", err, c.cmd.ProcessState)
		}
		if after != before {
			t.Errorf("%d open fds after the call, %d before: the pidfd was not closed", after, before)
		}
	})

	t.Run("reaped child: ESRCH, same not called", func(t *testing.T) {
		c := startPidfdChild(t)
		pid := c.cmd.Process.Pid
		if err := c.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = c.cmd.Wait() // killed: the error is the signal, which the state holds
		var order []string
		recordPidfdOpen(t, &order, unix.PidfdOpen)
		before := openFDs(t)
		err := pidfdSignal(pid, syscall.SIGHUP, func() error {
			order = append(order, "same")
			return nil
		})
		after := openFDs(t)
		if !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("pidfdSignal of a reaped child: %v; want ESRCH", err)
		}
		if slices.Contains(order, "same") {
			t.Errorf("same was called for a reaped child: %q", order)
		}
		if after != before {
			t.Errorf("%d open fds after the call, %d before", after, before)
		}
	})

	t.Run("no pidfd support: ENOSYS, nothing sent", func(t *testing.T) {
		c := startPidfdChild(t)
		var order []string
		recordPidfdOpen(t, &order, func(int, int) (int, error) { return -1, unix.ENOSYS })
		before := openFDs(t)
		err := pidfdSignal(c.cmd.Process.Pid, syscall.SIGHUP, func() error {
			order = append(order, "same")
			return nil
		})
		after := openFDs(t)
		if !errors.Is(err, syscall.ENOSYS) {
			t.Fatalf("pidfdSignal: %v; want ENOSYS", err)
		}
		if !strings.Contains(err.Error(), "Linux 5.3 or later") {
			t.Errorf("the error %q does not say pidfd needs Linux 5.3 or later", err)
		}
		if !slices.Equal(order, []string{"open"}) {
			t.Errorf("order %q; want [open]: same must not run", order)
		}
		if n := c.hups(pidfdShortWait); n != 0 {
			t.Errorf("%d HUP lines within %s; want none", n, pidfdShortWait)
		}
		if after != before {
			t.Errorf("%d open fds after the call, %d before", after, before)
		}
	})

	t.Run("SIGKILL ends the child", func(t *testing.T) {
		c := startPidfdChild(t)
		var order []string
		recordPidfdOpen(t, &order, unix.PidfdOpen)
		before := openFDs(t)
		err := pidfdSignal(c.cmd.Process.Pid, syscall.SIGKILL, func() error {
			order = append(order, "same")
			return nil
		})
		after := openFDs(t)
		if err != nil {
			t.Fatalf("pidfdSignal: %v", err)
		}
		_ = c.cmd.Wait() // killed: the error is the signal, which the state holds
		ws, ok := c.cmd.ProcessState.Sys().(syscall.WaitStatus)
		if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
			t.Errorf("the child ended %v; want killed by SIGKILL", c.cmd.ProcessState)
		}
		if !slices.Equal(order, []string{"open", "same"}) {
			t.Errorf("order %q; want [open same]", order)
		}
		if after != before {
			t.Errorf("%d open fds after the call, %d before", after, before)
		}
	})
}
