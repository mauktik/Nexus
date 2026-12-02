// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"

	"github.com/mauktik/nexus/internal/problem"
	"github.com/mauktik/nexus/internal/svcctl"
)

// dockerStableWindow is how long a started container must be seen running
// unrestarted before a start or restart counts it running: two running
// inspects this far apart with the same StartedAt and RestartCount (A-33).
const dockerStableWindow = time.Second

// The last log lines of a container that failed to start (A-12): how many,
// the bound on fetching them, and the most of them the helper reads.
const (
	dockerTailLines   = 50
	dockerTailTimeout = 5 * time.Second
	dockerTailCap     = 64 << 10
)

// dockerEnv is the docker-mode part of a helper env: env.docker is nil in
// host mode, and every docker branch tests it.
type dockerEnv struct {
	// target is the container, pinned by the operation's first inspect. Its
	// eng is the env's only Engine handle (F22): the controller, the exec
	// tester and tail read it at each call and never copy it.
	target *dockerTarget
	// validate identifies pid as the container's nginx master (FR-9): the
	// docker master policy, which pins the container's PID namespace on its
	// first call in the operation (F7). It is identifyMaster.
	validate func(ctx context.Context, r ProcReader, pid int, nginxPath string) (Master, error)
	// unsupported is the phase gate (FR-12): why feature ("reload",
	// "shadow") cannot run yet with runtime docker, or "" once it ships.
	unsupported func(feature string) string
	// tail is the container's last log lines, for a start or restart that
	// did not end running (A-12), or "" when they cannot be read.
	tail func(ctx context.Context) string
	// signal sends sig to pid only when same() passes after a pidfd for pid
	// is open: pidfdSignal (D-15). Tests replace it with one that records
	// the call and hands the signal to the fake Engine's side of the kernel.
	signal func(pid int, sig syscall.Signal, same func() error) error
	// close releases what the env holds. runAction calls it once the action
	// is done.
	close func()

	// mu guards pidNS, the container's PID namespace as pinned by the
	// operation's first identification, or "" before it, and the main pid
	// and StartedAt the pin read.
	mu         sync.Mutex
	pidNS      string
	pinPID     int
	pinStarted string
}

// newDockerEnv builds the env of a docker-mode operation: one Engine client
// on the input's socket, shared through one pinning dockerTarget by the
// docker service controller, the exec tester and the log tail. It never
// builds a host component (svcctl.New, nginxBin, shadowBin), so no docker
// operation can reach the host's init system or nginx (FR-12, FR-14). A
// socket the client cannot use fails with newEngine's own error.
func newDockerEnv(in helperInput, out io.Writer) (env, error) {
	eng, err := newEngine(in.DockerSocket)
	if err != nil {
		return env{}, err
	}
	if in.Container == nil {
		_ = eng.Close()
		return env{}, errors.New("the helper's input has runtime docker but no container")
	}
	t := &dockerTarget{eng: eng, name: in.Container.Name, timeout: in.Settings.StateTimeout, log: out, pin: true}
	d := &dockerEnv{target: t, unsupported: dockerUnsupported, signal: pidfdSignal}
	d.tail = d.logTail
	d.validate = d.identifyMaster
	// The handle is read when the env closes, as every other use reads it.
	d.close = func() { _ = d.target.eng.Close() }
	return env{
		nginx: execTester{t: t, nginx: in.Container.Nginx, testTimeout: in.Settings.TestTimeout, log: out,
			kill: killExec},
		svc:    dockerController{t: t, stateTimeout: in.Settings.StateTimeout},
		proc:   HostProcReader(),
		out:    out,
		docker: d,
	}, nil
}

// identifyMaster is dockerEnv.validate (Data Flow 5 step 2): pid, the
// container's State.Pid, must be the container's nginx master. The checks
// are validateMaster's: the exe is nginxPath (container.nginx) or its
// " (deleted)" form, as the host's /proc/<pid>/exe link shows it (A-7), the
// title is the nginx master's, the real uid is root's, and the PID namespace
// is the one pinned for the operation.
//
// The first call in the operation pins the namespace (pinPIDNamespace),
// which makes the identification's one Engine call, with ctx (F10). Every
// later call reads only the host's /proc, so WI 4.2's identity re-check
// before the HUP makes no Engine call, returns a Master equal to the first
// for the same process, and a different one, or a refusal, for a PID that
// now names another process (A-54).
func (d *dockerEnv) identifyMaster(ctx context.Context, r ProcReader, pid int, nginxPath string) (Master, error) {
	p := d.masterPolicy(pid)
	if pid > 0 {
		// The pin comes first, so a container that started again during it
		// is refused before any check of the process.
		if _, _, err := p.wantNS(ctx, r); err != nil {
			return Master{}, err
		}
	}
	return validateMaster(ctx, r, pid, nginxPath, p)
}

// masterPolicy is the docker master policy for pid: the container is named
// where the host policy names the init system, the namespace is the pinned
// one, and a master not run by root is refused as rootless Docker or
// user-namespace remapping, which are not supported (CON-5).
func (d *dockerEnv) masterPolicy(pid int) masterPolicy {
	name := d.target.ref()
	return masterPolicy{
		noPID: "the container " + name + " reports no main pid",
		wantNS: func(ctx context.Context, r ProcReader) (string, string, error) {
			ns, err := d.pinPIDNamespace(ctx, r, pid)
			return ns, "container " + name + "'s", err
		},
		uidWhy: "rootless Docker and user-namespace remapping are not supported",
		nsWhy:  "the container restarted during the operation",
	}
}

// pinPIDNamespace returns the container's PID namespace, pinning it on the
// operation's first call (Data Flow 5 step 2): it reads the namespace of
// pid, which must be State.Pid of the target's last inspect (the Status
// just before), then inspects the container again with ctx and requires the
// same Pid and StartedAt. A container that started again between the two
// reads is refused, and nothing is pinned, so the next call pins afresh; a
// cancelled ctx likewise pins nothing. Once pinned, it makes no read at all.
func (d *dockerEnv) pinPIDNamespace(ctx context.Context, r ProcReader, pid int) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pidNS != "" {
		return d.pidNS, nil
	}
	t := d.target
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("the PID namespace of container %s was not pinned: %w", t.ref(), err)
	}
	last, ok := t.lastInspect()
	if !ok || last.State == nil {
		return "", fmt.Errorf("container %s was not inspected before its master was identified", t.ref())
	}
	if last.State.Pid != pid {
		return "", fmt.Errorf("main pid %d is not container %s's main process (%d)", pid, t.ref(), last.State.Pid)
	}
	ns, err := r.PIDNamespace(pid)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("main pid %d is gone", pid)
	}
	if err != nil {
		return "", fmt.Errorf("cannot read the PID namespace of main pid %d: %w", pid, err)
	}
	again, err := t.Inspect(ctx)
	if err != nil {
		return "", fmt.Errorf("container %s could not be inspected again to pin its PID namespace: %w", t.ref(), err)
	}
	if again.State == nil || again.State.Pid != pid || again.State.StartedAt != last.State.StartedAt {
		nowPid, nowStarted := 0, ""
		if again.State != nil {
			nowPid, nowStarted = again.State.Pid, again.State.StartedAt
		}
		return "", fmt.Errorf("container %s started again while its master was identified: main pid %d started %s, "+
			"now main pid %d started %s", t.ref(), pid, last.State.StartedAt, nowPid, nowStarted)
	}
	d.pidNS, d.pinPID, d.pinStarted = ns, pid, last.State.StartedAt
	t.logf("docker: container %s's PID namespace is %s (main pid %d, started %s)", t.ref(), ns, pid,
		last.State.StartedAt)
	return ns, nil
}

// dockerUnsupported is the phase gate (FR-12). Every docker feature has
// shipped: reload, the toggles and enabled-site writes (WI 4.2), and the
// shadow test, so whatIf and writes to disabled sites (WI 5.3).
func dockerUnsupported(string) string { return "" }

// newDockerShadowTester is the docker mode's shadow tester, which runAction
// chooses for an env with a docker part (F4): dockerShadowFor, the docker
// shadow on Linux and a refusal elsewhere. The host newShadowTester keeps
// its signature.
func newDockerShadowTester(dir string, in helperInput, out io.Writer, d *dockerEnv) ShadowTester {
	return dockerShadowFor(dir, in, out, d)
}

// dockerGate refuses feature with dependency-unavailable while it is not
// shipped in docker mode (FR-12), before anything is changed.
func dockerGate(e env, feature string) *helperError {
	if msg := e.docker.unsupported(feature); msg != "" {
		say(e.out, "nginx-op: %s", msg)
		return failure(problem.DependencyUnavailable, "%s", msg)
	}
	return nil
}

// requireRunning is OQ-1's stopped-container policy for what runs nginx -t
// inside the container without reloading: the test action and whatIf
// (forTest, nginx-not-running) and a write to a disabled site
// (dependency-unavailable). It reads the container's state, which is the
// inspect the exec then uses (F10), and refuses anything but running before
// anything is done (A-20).
func requireRunning(ctx context.Context, e env, in helperInput, forTest bool) *helperError {
	service := in.Settings.Service
	st, herr := serviceStatus(ctx, e, service)
	if herr != nil {
		return herr
	}
	if st.State == svcctl.Running {
		return nil
	}
	say(e.out, "nginx-op: nginx's container %s is %s (docker: %s)", service, st.State, st.Raw)
	if forTest {
		return failure(problem.NginxNotRunning, "nginx's container %s is %s: with runtime: docker nginx -t runs "+
			"inside the running container; start nginx first; nothing was tested", service, st.State).
			with("state", string(st.State))
	}
	return changeRefused(service, st)
}

// changeRefused is OQ-1's refusal of a change while the container is not
// running (A-20): a toggle, or a write to an enabled or a disabled site, is
// tested inside the running container, so it is not made.
func changeRefused(service string, st svcctl.Status) *helperError {
	now := "not running"
	if st.State == svcctl.Stopped {
		now = "stopped"
	}
	return failure(problem.DependencyUnavailable, "nginx's container %s is %s: with runtime: docker a change is "+
		"tested inside the running container, so it is not made while the container is %s; start nginx first; "+
		"nothing was changed", service, st.State, now)
}

// refuseStoppedChange is the docker branch that follows resolveMaster in
// runToggle and in runWrite for an enabled site (A-20, F10): a container
// that is not running refuses the change before the rename or the backup.
// The state is resolveMaster's own Status: no other inspect is made.
func refuseStoppedChange(e env, in helperInput, running bool, st svcctl.Status) *helperError {
	if e.docker == nil || running {
		return nil
	}
	say(e.out, "nginx-op: nginx's container %s is %s (docker: %s)", in.Settings.Service, st.State, st.Raw)
	return changeRefused(in.Settings.Service, st)
}

// restartClause names the container's start as the operation pinned it and
// as its last inspect shows it, when the two differ: the container started
// again after the operation identified its master. It is "" before the pin
// and while the start is the pinned one.
func (d *dockerEnv) restartClause() string {
	d.mu.Lock()
	pinPID, pinStarted := d.pinPID, d.pinStarted
	d.mu.Unlock()
	last, ok := d.target.lastInspect()
	if pinStarted == "" || !ok || last.State == nil || last.State.StartedAt == pinStarted {
		return ""
	}
	return fmt.Sprintf("; container %s started again during the operation: main pid %d started %s, now main pid "+
		"%d started %s", d.target.ref(), pinPID, pinStarted, last.State.Pid, last.State.StartedAt)
}

// hupNotSent is dockerEnv.reload's error: no HUP was sent. It wraps
// svcctl.ErrNotStarted, so reloadAndVerify reads it as a reload that could
// not run, and also errContainerReplaced when the pre-send inspect found the
// container removed or replaced (FR-5). It wraps nothing else: an inspect's
// error, a deadline included, is only quoted (D-14, D-15).
type hupNotSent struct {
	msg      string
	replaced bool
}

func (e hupNotSent) Error() string { return e.msg }

func (e hupNotSent) Unwrap() []error {
	if e.replaced {
		return []error{svcctl.ErrNotStarted, errContainerReplaced}
	}
	return []error{svcctl.ErrNotStarted}
}

// errNotIdentified is the identity re-check's refusal (A-54): the process
// behind the pidfd is no longer the master the operation identified.
type errNotIdentified struct{ reason string }

func (e errNotIdentified) Error() string { return e.reason }

// masterExited reports whether pid is gone from /proc or a zombie, as far
// as a fresh read shows.
func masterExited(r ProcReader, pid int) bool {
	snap, err := r.Snapshot()
	if err != nil {
		return false
	}
	p, ok := snap[pid]
	return !ok || p.ended()
}

// reload is docker mode's reload signal (D-15, Data Flow 5 step 3), which
// reloadAndVerify's docker branch calls in place of the init system's
// reload. It runs in the helper, host root in the host PID namespace, so it
// joins no namespace (A-55):
//  1. the pre-send check (D-14, A-52): one inspect of the pinned ID,
//     bounded by the target's stateTimeout. The container must be running,
//     not paused, with State.Pid the identified master m. A paused master
//     would hold the HUP until it is thawed, and a restarting container has
//     no master;
//  2. the send (A-54): signal(m.PID, SIGHUP, same), where same requires
//     validate to return exactly m once the pidfd is open. After the pin
//     validate reads only the host's /proc, so the send makes no Engine
//     call.
//
// nil means the kernel accepted the HUP: Result{ExitCode: 0}. Every error
// is a hupNotSent, so nothing was sent, naming the cause: the pre-send
// check, the master gone (ESRCH), the identity mismatch, no pidfd support
// (ENOSYS: Linux 5.3 or later, A-31), or a refusal (EPERM, EACCES; A-55).
// A docker reload is never "possibly delivered".
func (d *dockerEnv) reload(ctx context.Context, r ProcReader, m Master, nginxPath string) (svcctl.Result, error) {
	t := d.target
	name := t.ref()
	notSent := func(replaced bool, format string, args ...any) (svcctl.Result, error) {
		msg := fmt.Sprintf(format, args...)
		t.logf("nginx-op: SIGHUP not sent: %s", msg)
		return svcctl.Result{}, hupNotSent{msg: msg, replaced: replaced}
	}
	c, err := t.Inspect(ctx)
	if err != nil {
		return notSent(errors.Is(err, errContainerReplaced), "container %s could not be inspected before the HUP: "+
			"%v; no HUP was sent", name, err)
	}
	st := dockerStatus(c)
	switch {
	case st.State != svcctl.Running:
		return notSent(false, "container %s is not running (docker: %s); no HUP was sent", name, st.Raw)
	case st.MainPID != m.PID:
		return notSent(false, "container %s's main process is now %d, not the identified master %d; no HUP was sent",
			name, st.MainPID, m.PID)
	}
	same := func() error {
		now, err := d.validate(ctx, r, m.PID, nginxPath)
		switch {
		case err != nil && masterExited(r, m.PID):
			// A zombie master would take the signal and do nothing with it.
			return syscall.ESRCH
		case err != nil:
			return errNotIdentified{err.Error()}
		case now != m:
			return errNotIdentified{fmt.Sprintf("main pid %d started at tick %d, not %d", m.PID, now.StartTicks,
				m.StartTicks)}
		}
		return nil
	}
	err = d.signal(m.PID, syscall.SIGHUP, same)
	var mismatch errNotIdentified
	switch {
	case err == nil:
		t.logf("nginx-op: SIGHUP sent to nginx master %d (container %s) by pidfd", m.PID, name)
		return svcctl.Result{ExitCode: 0}, nil
	case errors.As(err, &mismatch):
		return notSent(false, "nginx master %d is no longer the process identified (%s); no HUP was sent", m.PID,
			mismatch.reason)
	case errors.Is(err, syscall.ESRCH):
		return notSent(false, "nginx master %d exited before the HUP; no HUP was sent", m.PID)
	case errors.Is(err, syscall.ENOSYS):
		return notSent(false, "sending the HUP needs pidfd_open (Linux 5.3 or later): %v; no HUP was sent", err)
	case errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES):
		return notSent(false, "the kernel refused the HUP to nginx master %d: %v; no HUP was sent", m.PID, err)
	}
	return notSent(false, "the HUP to nginx master %d could not be sent: %v; no HUP was sent", m.PID, err)
}

// skipPretest logs why a start of a container that is not running is not
// tested first: nginx -t can run only inside the running container (OQ-1).
func skipPretest(e env, service string, st svcctl.Status) {
	say(e.out, "nginx-op: the configuration is not tested before the start: with runtime: docker nginx -t runs "+
		"inside the running container, and container %s is %s", service, st.State)
}

// stableAnchor is the first running inspect of a (StartedAt, RestartCount)
// pair in awaitStateDocker, timed when its answer returned.
type stableAnchor struct {
	startedAt    string
	restartCount int
	answered     time.Time
}

// awaitStateDocker is awaitState in docker mode (Data Flow 4 step 5). It
// reads the container's state at once and then every statePoll, for at most
// stateTimeout, with these differences from the host's wait:
//   - running counts only when stable: a running inspect sent at least
//     dockerStableWindow after the answer of an earlier running inspect with
//     the same StartedAt and RestartCount (A-33). Any other read resets the
//     anchor, so neither the order in which the Engine changes the two
//     values nor their simultaneity matters;
//   - a container removed or replaced during the wait ends it at once,
//     outcome-unknown (FR-5);
//   - each inspect is bounded by the wait's own deadline, so none outlives
//     it (F10), and no inspect is started once the deadline has passed.
func awaitStateDocker(ctx context.Context, e env, in helperInput, action svcctl.Action, want svcctl.State,
	res svcctl.Result) (svcctl.Status, *helperError) {
	service, timeout := in.Settings.Service, in.Settings.StateTimeout
	deadline := time.Now().Add(timeout)
	var anchor *stableAnchor
	var st svcctl.Status
	var last string
	for {
		sent := time.Now()
		sctx, cancel := context.WithDeadline(ctx, deadline)
		cur, err := e.svc.Status(sctx, service)
		cancel()
		answered := time.Now()
		switch {
		case errors.Is(err, errContainerReplaced):
			return cur, failure(problem.OutcomeUnknown, "nginx's container changed while it was not yet %s after "+
				"%s: %v; whether nginx is %s is unknown", want, action, err, want)
		case err != nil:
			anchor = nil
			last = fmt.Sprintf("its state cannot be read: %v", err)
		case cur.State == svcctl.Running && want == svcctl.Running:
			st = cur
			started, restarts := e.docker.runIdentity()
			if anchor != nil && anchor.startedAt == started && anchor.restartCount == restarts &&
				sent.Sub(anchor.answered) >= dockerStableWindow {
				say(e.out, "nginx-op: %s is %s, unrestarted for %s", service, want, sent.Sub(anchor.answered).Round(
					time.Millisecond))
				return cur, nil
			}
			if anchor == nil || anchor.startedAt != started || anchor.restartCount != restarts {
				anchor = &stableAnchor{startedAt: started, restartCount: restarts, answered: answered}
			}
			last = fmt.Sprintf("it is running but not yet stable for %s (%s: %s)", dockerStableWindow,
				e.svc.Init(), cur.Raw)
		case cur.State == want:
			say(e.out, "nginx-op: %s is %s", service, want)
			return cur, nil
		case want == svcctl.Stopped && cur.State == svcctl.Failed && cur.MainPID == 0:
			say(e.out, "nginx-op: %s is %s, with no main process: it is not running", service, cur.State)
			return cur, nil
		case definite(cur, want, res):
			return cur, failure(problem.DependencyUnavailable, "nginx is %s after %s, not %s (%s: %s)%s",
				cur.State, action, want, e.svc.Init(), cur.Raw, initClause(e, action, res))
		default:
			st = cur
			anchor = nil
			last = fmt.Sprintf("it is %s (%s: %s)", cur.State, e.svc.Init(), cur.Raw)
		}
		left := time.Until(deadline)
		if left > 0 {
			t := time.NewTimer(min(statePoll, left))
			select {
			case <-ctx.Done():
				t.Stop()
				return st, failure(problem.OutcomeUnknown, "the helper was stopped while nginx was not yet %s "+
					"after %s: %s (%v)", want, action, last, ctx.Err())
			case <-t.C:
			}
			left = time.Until(deadline)
		}
		if left <= 0 {
			return st, failure(problem.OutcomeUnknown, "nginx did not become %s within %s after %s: %s%s", want,
				timeout, action, last, initClause(e, action, res))
		}
	}
}

// runIdentity is the StartedAt and RestartCount of the target's last
// inspect, the one Status just made: what a restart of the container
// changes (A-33).
func (d *dockerEnv) runIdentity() (startedAt string, restartCount int) {
	r, ok := d.target.lastInspect()
	if !ok {
		return "", -1
	}
	if r.State != nil {
		startedAt = r.State.StartedAt
	}
	return startedAt, r.RestartCount
}

// logTail is dockerEnv.tail: the container's last dockerTailLines log
// lines, stdout and stderr, demultiplexed unless the container has a TTY,
// read within dockerTailTimeout and at most dockerTailCap bytes (A-12). It
// writes the lines to the operation log. The logs stream is closed on every
// path, the cap included, and the copy runs on the caller's goroutine, so
// nothing is left running when it returns (F9).
func (d *dockerEnv) logTail(ctx context.Context) string {
	t := d.target
	ctx, cancel := context.WithTimeout(ctx, dockerTailTimeout)
	defer cancel()
	ref := t.callRef()
	tty := false
	if last, ok := t.lastInspect(); ok && last.Config != nil {
		tty = last.Config.Tty
	}
	rc, err := engineCall(ctx, func(ctx context.Context) (client.ContainerLogsResult, error) {
		return t.eng.ContainerLogs(ctx, ref, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true,
			Tail: strconv.Itoa(dockerTailLines)})
	})
	if err != nil {
		t.logf("docker: logs %s (%s, tail %d): not read: %v", t.ref(), shortID(ref), dockerTailLines, err)
		return ""
	}
	defer func() { _ = rc.Close() }()
	w := &limitWriter{max: dockerTailCap}
	if tty {
		_, err = io.Copy(w, rc)
	} else {
		_, err = stdcopy.StdCopy(w, w, rc)
	}
	text := plainLogText(strings.TrimRight(string(validUTF8Prefix(w.buf)), "\n"))
	switch {
	case errors.Is(err, errTailCap):
		t.logf("docker: logs %s (%s, tail %d): cut at %d bytes", t.ref(), shortID(ref), dockerTailLines,
			dockerTailCap)
	case err != nil:
		t.logf("docker: logs %s (%s, tail %d): read %d bytes, then: %v", t.ref(), shortID(ref), dockerTailLines,
			len(w.buf), err)
	default:
		t.logf("docker: logs %s (%s, tail %d): read %d bytes", t.ref(), shortID(ref), dockerTailLines, len(w.buf))
	}
	return text
}

// plainLogText makes the container's log text safe to show: the lines are
// the container's own output, which for nginx's access and error logs holds
// text an internet client chose (SEC-5), so control characters that would
// move a terminal's cursor or retitle it, and the bidirectional overrides
// that make text read differently from what it holds, are shown as \xNN or
// \uNNNN escapes. Newline and tab pass through.
func plainLogText(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case unicode.IsControl(r) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069):
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// errTailCap stops the copy of a log tail at dockerTailCap.
var errTailCap = errors.New("the log tail reached its cap")

// limitWriter keeps the first max bytes written to it and then fails, so a
// copy into it stops at the cap.
type limitWriter struct {
	buf []byte
	max int
}

func (w *limitWriter) Write(p []byte) (int, error) {
	room := w.max - len(w.buf)
	if len(p) > room {
		w.buf = append(w.buf, p[:room]...)
		return room, errTailCap
	}
	w.buf = append(w.buf, p...)
	return len(p), nil
}

// withLogTail adds the container's last log lines to herr, the failure of a
// docker start, restart or stop that did not reach its state (A-12): all of
// them to the operation log, and the latest that fit to the detail, which
// stays at most initOutputCap bytes.
func withLogTail(ctx context.Context, e env, herr *helperError) *helperError {
	tail := e.docker.tail(ctx)
	if tail == "" {
		return herr
	}
	say(e.out, "nginx-op: the container's last log lines:\n%s", tail)
	const lead, cut = "; its last log lines:\n", "…\n"
	room := initOutputCap - len(herr.Detail) - len(lead)
	if room <= len(cut) {
		return herr
	}
	if len(tail) > room {
		// The latest lines matter most: keep the end, from a line start.
		kept := tail[len(tail)-(room-len(cut)):]
		if i := strings.IndexByte(kept, '\n'); i >= 0 {
			kept = kept[i+1:]
		}
		for kept != "" && !utf8.RuneStart(kept[0]) {
			kept = kept[1:]
		}
		tail = cut + kept
	}
	herr.Detail += lead + tail
	return herr
}
