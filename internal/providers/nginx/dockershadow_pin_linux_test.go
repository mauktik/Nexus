// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// The tests of SEC-2 (planning/nginx-docker-runtime/security-review.md): the
// docker shadow test pins the container's main process by pidfd before it
// reads anything by its PID.

package nginx

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// nginx-docker-runtime SEC-2: A kernel without pidfd_open refuses the docker shadow test before
// any namespace is opened
// Owner WI 5.3. Type: integration (T0-linux). Requirements: FR-11, NFR-2 (D-13, A-9; review SEC-2).
func TestDockerShadowPinNoPidfd(t *testing.T) {
	f := newFakeEngine(t)
	f.start()
	standIn := shadowStandIn(t, "standin")
	useShadowExe(t, standIn)
	r := &dshadowRig{f: f, test: 30 * time.Second, log: &syncBuffer{}}
	r.fc = &fakeContainer{includeDir: t.TempDir()}
	s, _ := r.tester(t)
	saved := pidfdOpen
	t.Cleanup(func() { pidfdOpen = saved })
	pidfdOpen = func(int, int) (int, error) { return -1, syscall.ENOSYS }
	before := fdTargets(t)
	_, err := s.Test(shadowTestCtx(t), "c.conf", candidateFile(t, validSite))
	if err == nil || !strings.Contains(err.Error(), "cannot be pinned") ||
		!strings.Contains(err.Error(), "Linux 5.3 or later") || !strings.Contains(err.Error(), "nothing was tested") {
		t.Errorf("Test: %v; want a refusal that the main process cannot be pinned (Linux 5.3 or later), nothing tested", err)
	}
	if after := fdTargets(t); len(after) != len(before) || len(nsOrCgroupFds(after, nil)) != 0 {
		t.Errorf("descriptors before %v, after %v: a namespace was opened", before, after)
	}
	if ran := standInRan(standIn); len(ran) != 0 {
		t.Errorf("the shadow child was started: %q", ran)
	}
	stageClean(t, s.dir)
}

// nginx-docker-runtime SEC-2: A main process that the pidfd does not name any more (it exited, and
// its PID could be reused) refuses the docker shadow test, however the Engine's second inspect reads
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, NFR-2 (D-13, A-9; review SEC-2).
func TestDockerShadowPinGone(t *testing.T) {
	requireShadowRoot(t)
	r := newDShadowRig(t, fakeOptions{})
	standIn := shadowStandIn(t, "standin")
	useShadowExe(t, standIn)
	s, _ := r.tester(t)
	// The pidfd names a process that has been reaped, as one would when the
	// container's init exited before pidfd_open and its PID was reused:
	// whatever /proc/<pid> shows is then another process's.
	saved := pidfdOpen
	t.Cleanup(func() { pidfdOpen = saved })
	pidfdOpen = func(pid, flags int) (int, error) {
		cmd := exec.Command("sleep", "60")
		if err := cmd.Start(); err != nil {
			return -1, err
		}
		fd, err := unix.PidfdOpen(cmd.Process.Pid, 0)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fd, err
	}
	before := fdTargets(t)
	_, err := s.Test(shadowTestCtx(t), "c.conf", candidateFile(t, validSite))
	if err == nil || !strings.Contains(err.Error(), "exited while the shadow test was being prepared") ||
		!strings.Contains(err.Error(), "nothing was tested") {
		t.Errorf("Test: %v; want a refusal that the main process exited, nothing tested", err)
	}
	if after := fdTargets(t); len(after) != len(before) {
		t.Errorf("%d descriptors after the run, %d before:\nbefore %v\nafter  %v", len(after), len(before), before, after)
	}
	if ran := standInRan(standIn); len(ran) != 0 {
		t.Errorf("the shadow child was started: %q", ran)
	}
	stageClean(t, s.dir)
}

// nginx-docker-runtime SEC-2: statStartTime reads field 22 of /proc/<pid>/stat whatever the comm holds
// Owner WI 5.3. Type: unit (T0-linux). Requirements: FR-11 (review SEC-2).
func TestStatStartTime(t *testing.T) {
	// A process whose comm holds spaces and parentheses, which a split on
	// spaces would misread: a copy of sleep under that name (comm is the
	// executable's name, at most 15 bytes).
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip(err)
	}
	src, err := os.ReadFile(sleep)
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), "a) (b c) d")
	if err := os.WriteFile(exe, src, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "60")
	cmd.Args[0] = "sleep"
	if err := cmd.Start(); err != nil {
		t.Skipf("the renamed sleep does not start: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	b, err := os.ReadFile("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/stat")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "(a) (b c) d)") {
		t.Fatalf("the comm is not the odd one: %q", b)
	}
	// Field 22 is the 20th after the last ')' (field 3, the state, is the first).
	rest := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	got, err := statStartTime(cmd.Process.Pid)
	if err != nil || got != rest[19] {
		t.Errorf("statStartTime = %q, %v; want %q", got, err, rest[19])
	}
	if _, err := strconv.ParseUint(got, 10, 64); err != nil {
		t.Errorf("the start time %q is not a number", got)
	}
	if _, err := statStartTime(1 << 30); err == nil {
		t.Error("statStartTime of a process that does not exist: nil error")
	}
}
