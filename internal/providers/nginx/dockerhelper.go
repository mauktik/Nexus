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
	"time"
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
	// close releases what the env holds. runAction calls it once the action
	// is done.
	close func()

	// mu guards pidNS, the container's PID namespace as pinned by the
	// operation's first identification, or "" before it.
	mu    sync.Mutex
	pidNS string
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
	d := &dockerEnv{target: t, unsupported: dockerUnsupported}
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
	d.pidNS = ns
	t.logf("docker: container %s's PID namespace is %s (main pid %d, started %s)", t.ref(), ns, pid,
		last.State.StartedAt)
	return ns, nil
}

// dockerUnsupported is the phase gate of this phase (FR-12): reload
// verification (Phase 4) and the shadow test (Phase 5) are not shipped yet.
func dockerUnsupported(feature string) string {
	switch feature {
	case "reload":
		return "reload verification is not yet supported with runtime: docker; nothing was changed"
	case "shadow":
		return errDockerShadowUnsupported.Error() + "; nothing was changed"
	}
	return ""
}

// errDockerShadowUnsupported is the docker shadow tester's refusal until the
// docker shadow test ships (FR-12).
var errDockerShadowUnsupported = errors.New("the shadow test is not yet supported with runtime: docker")

// newDockerShadowTester is the docker mode's shadow tester, which runAction
// chooses for an env with a docker part (F4). Until the docker shadow test
// ships it refuses every test; runWrite's phase gate refuses before it is
// reached, so a refusal never follows a change.
func newDockerShadowTester(string, helperInput, io.Writer, *dockerEnv) ShadowTester {
	return unsupportedShadow{}
}

// unsupportedShadow is the docker mode's shadow test until it ships.
type unsupportedShadow struct{}

func (unsupportedShadow) Test(context.Context, string, string) (TestOutput, error) {
	return TestOutput{}, errDockerShadowUnsupported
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
	return failure(problem.DependencyUnavailable, "nginx's container %s is %s: with runtime: docker a change is "+
		"tested inside the running container, so it is not made while the container is not running; start nginx "+
		"first; nothing was changed", service, st.State)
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
	text := strings.TrimRight(string(validUTF8Prefix(w.buf)), "\n")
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
