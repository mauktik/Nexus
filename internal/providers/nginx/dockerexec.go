// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

const (
	// execPoll is how often ExecInspect is asked again while it still says
	// Running after the output stream ended (A-34).
	execPoll = 50 * time.Millisecond
	// execPIDTimeout bounds the ExecInspect that learns a timed-out exec's
	// PID, after the exec's own bound expired (A-10).
	execPIDTimeout = 5 * time.Second
)

// execIdentity is what a timed-out exec's process must be before it is
// killed (A-9, F13). The kill compares, in host /proc: the process's
// ns/pid with the container master's, its exe link with exe, and its
// cmdline with cmdline.
type execIdentity struct {
	// master is the container master's host PID, State.Pid of the target's
	// last inspect: the exec runs in its PID namespace.
	master int
	// exe is container.nginx: the exe link of an exec'd process names the
	// binary by its path in the container (exec-pid.txt, A-7).
	exe string
	// cmdline is "<nginx> -t" or "<nginx> -v", NULs read as spaces.
	cmdline string
}

// execTester runs `nginx -t` and `nginx -v` in the container by Engine exec
// (FR-6, CON-4): argv [container.nginx, -t|-v], user 0, workdir /, no TTY
// and no stdin, and an environment reduced to PATH and LC_ALL (execEnv).
// The exit code comes from ExecInspect, never from the stream.
type execTester struct {
	t           *dockerTarget
	nginx       string // container.nginx
	testTimeout time.Duration
	log         io.Writer // the operation log; nil logs nothing
	// kill kills a timed-out exec's process once it is provably the exec:
	// killExec in the helper (Linux: the identity check, then
	// pidfdSignal(pid, SIGKILL, …)). nil, as in nexusd, leaves it and logs.
	kill func(pid int, id execIdentity) error
}

// Test runs `nginx -t` in the container, bounded by testTimeout. Its output
// goes to the log as the stream delivers it, and the first TestOutputCap
// bytes into the result. An invalid configuration is a TestOutput with
// Valid false; the error is for a test that could not run or did not
// finish.
func (x execTester) Test(ctx context.Context) (TestOutput, error) {
	w := &capWriter{max: TestOutputCap, tee: x.log}
	code, err := x.exec(ctx, "-t", x.testTimeout, w)
	switch {
	case errors.Is(err, errTimedOut):
		return TestOutput{}, fmt.Errorf("nginx -t did not finish within %s", x.testTimeout)
	case err != nil:
		return TestOutput{}, fmt.Errorf("nginx -t could not run in container %s: %w", x.t.ref(), err)
	}
	// nginx -t exits 0 or 1. An exit of 126 or 127 with the runtime's own
	// message, or with no output, is the runtime failing to start the
	// binary, not an invalid configuration (CR-13): as in host mode, a test
	// that could not run.
	if (code == 126 || code == 127) && (len(w.buf) == 0 || bytes.Contains(w.buf, []byte("OCI runtime exec failed"))) {
		msg := fmt.Sprintf("nginx -t could not run in container %s: the runtime could not start %s (exit %d)",
			x.t.ref(), x.nginx, code)
		if out := strings.TrimSpace(string(validUTF8Prefix(w.buf))); out != "" {
			msg += ": " + out
		}
		return TestOutput{}, errors.New(msg)
	}
	// A failed write to the log only stops the copy there (capWriter): the
	// result still has the output, which is what the test reports.
	return TestOutput{Valid: code == 0, Output: string(validUTF8Prefix(w.buf)), Truncated: w.dropped}, nil
}

// Version runs `nginx -v` in the container, bounded by timeout, and parses
// the version from its output, as nginxBin.Version does on the host.
func (x execTester) Version(ctx context.Context, timeout time.Duration) (string, error) {
	w := &capWriter{max: versionOutputCap}
	code, err := x.exec(ctx, "-v", timeout, w)
	if err != nil {
		return "", err
	}
	m := versionRE.FindSubmatch(w.buf)
	if code != 0 || m == nil {
		return "", fmt.Errorf("%s -v exited %d without a version in container %s", x.nginx, code, x.t.ref())
	}
	return string(m[1]), nil
}

// execEnv is the exec's Env: PATH and LC_ALL as the host runs nginx, then
// HOSTNAME, TERM and every other key of the container's Config.Env as a
// bare name. The Engine merges the exec's Env over the container's, and a
// bare name unsets its key (A-8, D-3), so no variable of the container's
// reaches nginx. The keys come from c, the target's last inspect.
func execEnv(c container.InspectResponse) []string {
	env := nginxEnv()
	seen := map[string]bool{"PATH": true, "LC_ALL": true}
	add := func(k string) {
		if k != "" && !seen[k] {
			seen[k] = true
			env = append(env, k)
		}
	}
	add("HOSTNAME")
	add("TERM")
	if c.Config != nil {
		for _, kv := range c.Config.Env {
			k, _, _ := strings.Cut(kv, "=")
			add(k)
		}
	}
	return env
}

// exec runs `nginx arg` in the container by the exec sequence (FR-6),
// bounded by timeout, writing the process's stdout and stderr to w, and
// returns its exit code from ExecInspect. The error wraps errTimedOut when
// the bound stopped it. Only -t and -v run (CON-4). The hijacked stream is
// closed, and its copy goroutine joined, before exec returns on every path
// (F9).
func (x execTester) exec(ctx context.Context, arg string, timeout time.Duration, w io.Writer) (int, error) {
	if arg != "-t" && arg != "-v" {
		return 0, fmt.Errorf("refusing to exec nginx %q in container %s: only -t and -v run there (CON-4)", arg,
			x.t.ref())
	}
	// The Env and the kill's identity come from the inspect that preceded
	// the exec, so the exec makes no inspect of its own (F10).
	last, ok := x.t.lastInspect()
	if !ok {
		return 0, fmt.Errorf("no inspect of container %s precedes nginx %s", x.t.ref(), arg)
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ref := x.t.callRef()
	created, err := engineCall(bounded, func(ctx context.Context) (client.ExecCreateResult, error) {
		return x.t.eng.ExecCreate(ctx, ref, client.ExecCreateOptions{User: "0", WorkingDir: "/",
			AttachStdout: true, AttachStderr: true, Env: execEnv(last), Cmd: []string{x.nginx, arg}})
	})
	// The Engine calls go to the target's log, the operation log (FR-15);
	// the tester's own log gets nginx's output.
	x.t.logf("docker: exec create [%s %s] user 0 in container %s (%s): %s", x.nginx, arg, x.t.ref(), shortID(ref),
		callOutcome(err))
	if err != nil {
		return 0, x.unfinished(ctx, bounded, arg, timeout, fmt.Errorf("exec create: %w", err))
	}
	// ExecAttach starts the exec on a hijacked connection. It dials on its
	// own, so it is not tracked: delivery does not matter for a read-only
	// nginx -t or -v.
	res, err := x.t.eng.ExecAttach(bounded, created.ID, client.ExecAttachOptions{})
	if err != nil {
		if bounded.Err() != nil {
			// The start may have reached the Engine before the bound cut
			// the handshake, so the process may be running.
			x.abandon(ctx, arg, created.ID, last)
		}
		return 0, x.unfinished(ctx, bounded, arg, timeout, fmt.Errorf("exec start: %w", err))
	}
	defer res.Close()
	// The moby client does not end a hijacked connection with its context:
	// closing it is the only way to end the copy.
	copied := make(chan error, 1)
	go func() {
		_, err := stdcopy.StdCopy(w, w, res.Reader)
		copied <- err
	}()
	select {
	case err = <-copied:
	case <-bounded.Done():
		res.Close()
		<-copied
		x.abandon(ctx, arg, created.ID, last)
		return 0, x.unfinished(ctx, bounded, arg, timeout, bounded.Err())
	}
	if err != nil {
		return 0, fmt.Errorf("the output stream of nginx %s ended early: %w", arg, err)
	}
	for {
		ins, err := engineCall(bounded, func(ctx context.Context) (client.ExecInspectResult, error) {
			return x.t.eng.ExecInspect(ctx, created.ID, client.ExecInspectOptions{})
		})
		switch {
		case err != nil && bounded.Err() != nil:
			x.abandon(ctx, arg, created.ID, last)
			return 0, x.unfinished(ctx, bounded, arg, timeout, err)
		case err != nil:
			return 0, fmt.Errorf("exec inspect: %w", err)
		case !ins.Running:
			x.t.logf("docker: exec inspect %s: nginx %s exited %d", shortID(created.ID), arg, ins.ExitCode)
			return ins.ExitCode, nil
		}
		poll := time.NewTimer(execPoll)
		select {
		case <-poll.C:
		case <-bounded.Done():
			poll.Stop()
			x.abandon(ctx, arg, created.ID, last)
			return 0, x.unfinished(ctx, bounded, arg, timeout, bounded.Err())
		}
	}
}

// unfinished is the error of a step that failed: one that wraps
// errTimedOut when the exec's own bound expired (not ctx), else err as is.
func (x execTester) unfinished(ctx, bounded context.Context, arg string, timeout time.Duration, err error) error {
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("nginx %s in container %s was stopped: %w", arg, x.t.ref(), ctx.Err())
	case bounded.Err() != nil:
		return fmt.Errorf("nginx %s in container %s did not finish within %s: %w", arg, x.t.ref(), timeout,
			errTimedOut)
	}
	return err
}

// abandon deals with an exec whose bound expired, after its stream was
// closed. With a kill it learns the exec's PID by ExecInspect, bounded by
// execPIDTimeout (A-10), and kills the process only through kill's
// identity check (A-9). Without a kill (nexusd, A-37), or without a PID,
// it leaves the exec and logs it.
func (x execTester) abandon(ctx context.Context, arg, id string, last container.InspectResponse) {
	left := fmt.Sprintf("nginx %s exec %s may still be running in container %s", arg, id, x.t.ref())
	if x.kill == nil {
		x.logf("%s: it was left (nothing here kills an exec)", left)
		return
	}
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), execPIDTimeout)
	defer cancel()
	ins, err := engineCall(ictx, func(ctx context.Context) (client.ExecInspectResult, error) {
		return x.t.eng.ExecInspect(ctx, id, client.ExecInspectOptions{})
	})
	master := 0
	if last.State != nil {
		master = last.State.Pid
	}
	switch {
	case err != nil:
		x.logf("%s: it was left, its PID could not be read: %v", left, err)
		return
	case !ins.Running:
		x.logf("nginx %s exec %s in container %s ended after its bound (exit %d)", arg, id, x.t.ref(),
			ins.ExitCode)
		return
	case ins.PID <= 0:
		x.logf("%s: it was left, the Engine gave no PID for it", left)
		return
	case master <= 0:
		x.logf("%s (pid %d): it was left, the container's master PID is not known", left, ins.PID)
		return
	}
	x.killOrLeave(arg, id, ins.PID, execIdentity{master: master, exe: x.nginx, cmdline: x.nginx + " " + arg})
}

// killOrLeave kills the exec's process pid through kill, which checks
// ident first, and logs the outcome: killed, or left with kill's reason.
func (x execTester) killOrLeave(arg, id string, pid int, ident execIdentity) {
	if err := x.kill(pid, ident); err != nil {
		x.logf("nginx %s exec %s may still be running in container %s (pid %d): it was left: %v", arg, id,
			x.t.ref(), pid, err)
		return
	}
	x.logf("nginx %s exec %s (pid %d) in container %s was killed after its bound", arg, id, pid, x.t.ref())
}

func (x execTester) logf(format string, args ...any) {
	if x.log != nil {
		say(x.log, "docker: "+format, args...)
	}
}
