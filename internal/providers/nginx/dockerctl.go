// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/mauktik/nexus/internal/platform"
	"github.com/mauktik/nexus/internal/svcctl"
)

// errContainerReplaced is matched by the error of an inspect that found the
// pinned container removed, or its name taken by another container, after
// the operation pinned it (FR-5).
var errContainerReplaced = errors.New("the container was removed or replaced during the operation")

// replacedError says which container was removed or replaced. It wraps
// errContainerReplaced and nothing else.
type replacedError struct{ msg string }

func (e replacedError) Error() string { return e.msg }
func (e replacedError) Unwrap() error { return errContainerReplaced }

// errNoEngineReload is Do(Reload)'s refusal (D-15). It wraps
// svcctl.ErrNotStarted and nothing else: nothing was sent.
var errNoEngineReload = notSentError("docker mode does not reload through the Engine: the reload is a " +
	"SIGHUP the helper sends to the identified master by pidfd (D-15); nothing was sent")

// notSentError is a refusal made before any Engine call. Its text is its
// own, and it wraps only svcctl.ErrNotStarted.
type notSentError string

func (e notSentError) Error() string { return string(e) }
func (e notSentError) Unwrap() error { return svcctl.ErrNotStarted }

// dockerDefaultStopTimeout is the Engine's default stop timeout for a
// Linux container, in seconds: the grace when the container sets none
// (A-11).
const dockerDefaultStopTimeout = 10

// containerIDRef matches a container ID as container.name may hold it: the
// Engine resolves any unique prefix of an ID (after an exact ID and a name),
// so any run of lowercase hex digits may be one (CR-3).
var containerIDRef = regexp.MustCompile(`^[0-9a-f]+$`)

// dockerTarget is one container, by name. Each Inspect is bounded by
// timeout (stateTimeout). With pin (the helper), the first successful
// inspect records the container's ID, every later inspect goes by that ID,
// and a removal or replacement is errContainerReplaced (FR-5). Without pin
// (nexusd reads), every inspect resolves the name.
type dockerTarget struct {
	eng     engineAPI
	name    string // container.name; one leading "/" is ignored (A-22)
	timeout time.Duration
	log     io.Writer // the operation log; nil logs nothing
	pin     bool

	mu     sync.Mutex
	id     string                     // the pinned ID
	last   *container.InspectResponse // the last successful inspect of the container
	logged string                     // the state, Pid and StartedAt last logged
}

// ref is the container's configured name, without the leading "/".
func (t *dockerTarget) ref() string { return containerName(t.name) }

// callRef is what a mutating call names: the pinned ID once there is one.
func (t *dockerTarget) callRef() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.id != "" {
		return t.id
	}
	return t.ref()
}

// lastInspect is the target's last successful inspect, if any. Do reads
// the stop grace from it, with no extra Engine call (F10).
func (t *dockerTarget) lastInspect() (container.InspectResponse, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		return container.InspectResponse{}, false
	}
	return *t.last, true
}

// configuredByID reports whether container.name is the pinned container's
// ID rather than a name. Its inspect then carries the container's name, so
// no Name check applies.
func (t *dockerTarget) configuredByID(id string) bool {
	return containerIDRef.MatchString(t.ref()) && strings.HasPrefix(id, t.ref())
}

func (t *dockerTarget) logf(format string, args ...any) {
	if t.log != nil {
		say(t.log, format, args...)
	}
}

func (t *dockerTarget) inspect(ctx context.Context, ref string) (container.InspectResponse, error) {
	r, err := engineCall(ctx, func(ctx context.Context) (client.ContainerInspectResult, error) {
		return t.eng.ContainerInspect(ctx, ref, client.ContainerInspectOptions{})
	})
	return r.Container, err
}

// Inspect inspects the container, bounded by the target's timeout.
func (t *dockerTarget) Inspect(ctx context.Context) (container.InspectResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()
	t.mu.Lock()
	pinned := t.id
	t.mu.Unlock()
	if !t.pin || pinned == "" {
		r, err := t.inspect(ctx, t.ref())
		if err != nil {
			return container.InspectResponse{}, err
		}
		t.record(r, t.pin)
		return r, nil
	}
	r, err := t.inspect(ctx, pinned)
	switch {
	case err != nil && !cerrdefs.IsNotFound(err):
		return container.InspectResponse{}, err
	case err == nil && (t.configuredByID(pinned) || r.Name == "/"+t.ref()):
		t.record(r, false)
		return r, nil
	}
	return container.InspectResponse{}, t.replaced(ctx, pinned)
}

// replaced is the error for a pinned container that is gone (404 by ID) or
// renamed. It inspects the name once, for the new container's ID.
func (t *dockerTarget) replaced(ctx context.Context, old string) error {
	r, err := t.inspect(ctx, t.ref())
	switch {
	case err == nil:
		return replacedError{fmt.Sprintf("container %s was replaced during the operation (%s → %s)", t.ref(),
			shortID(old), shortID(r.ID))}
	case cerrdefs.IsNotFound(err):
		return replacedError{fmt.Sprintf("container %s was removed during the operation (%s)", t.ref(),
			shortID(old))}
	}
	return replacedError{fmt.Sprintf("container %s was removed or replaced during the operation (%s); "+
		"its name could not be inspected: %v", t.ref(), shortID(old), err)}
}

// record keeps r as the last inspect, pins its ID when pin is set, and
// logs it at the pin and whenever its state, Pid or StartedAt changed
// (FR-15), so the polls do not flood the log.
func (t *dockerTarget) record(r container.InspectResponse, pin bool) {
	st := dockerStatus(r)
	var startedAt string
	if r.State != nil {
		startedAt = r.State.StartedAt
	}
	key := fmt.Sprintf("%s|%d|%s", st.Raw, st.MainPID, startedAt)
	t.mu.Lock()
	if pin && t.id == "" {
		t.id = r.ID
	}
	t.last = &r
	changed := key != t.logged
	t.logged = key
	t.mu.Unlock()
	if changed {
		t.logf("docker: inspect %s: %s %s, pid %d, started %s", t.ref(), shortID(r.ID), st.Raw, st.MainPID,
			startedAt)
	}
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// dockerController is the svcctl.Controller of docker mode: the container
// is the service, and the Engine its init system (FR-4).
type dockerController struct {
	t            *dockerTarget
	stateTimeout time.Duration
}

func (dockerController) Init() platform.InitSystem { return dockerInit }

// Status is the container's state through dockerStatus. A 404 by name
// before the pin is a container the Engine does not know (Known false).
func (c dockerController) Status(ctx context.Context, _ string) (svcctl.Status, error) {
	r, err := c.t.Inspect(ctx)
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return svcctl.Status{Known: false, State: svcctl.Unknown, Raw: err.Error()}, nil
		}
		return svcctl.Status{}, err
	}
	return dockerStatus(r), nil
}

// Do starts, stops or restarts the container through the Engine, by the
// pinned ID, bounded by stateTimeout. Stop and restart pass the A-11 grace,
// read from the target's last inspect. Every error is engineErr's: it wraps
// svcctl.ErrNotStarted only when the Engine cannot have acted (F6).
//
// Do(Reload) makes no Engine call. It returns an error that wraps
// svcctl.ErrNotStarted and nothing else: "docker mode does not reload
// through the Engine: the reload is a SIGHUP the helper sends to the
// identified master by pidfd (D-15); nothing was sent". reloadAndVerify's
// docker branch calls dockerEnv.reload instead and never reaches it. The
// refusal is a fail-closed seam, like WI 1.2's.
func (c dockerController) Do(ctx context.Context, a svcctl.Action, _ string) (svcctl.Result, error) {
	if a == svcctl.Reload {
		return svcctl.Result{}, errNoEngineReload
	}
	ref := c.t.callRef()
	var call string
	var run func(context.Context) error
	switch a {
	case svcctl.Start:
		call = "start"
		run = func(ctx context.Context) error {
			_, err := engineCall(ctx, func(ctx context.Context) (client.ContainerStartResult, error) {
				return c.t.eng.ContainerStart(ctx, ref, client.ContainerStartOptions{})
			})
			return err
		}
	case svcctl.Stop, svcctl.Restart:
		var configured *int
		if last, ok := c.t.lastInspect(); ok && last.Config != nil {
			configured = last.Config.StopTimeout
		}
		grace := stopGrace(configured, c.stateTimeout)
		call = fmt.Sprintf("%s (grace %ds; StopTimeout %s, cap %ds)", a, grace, stopTimeoutText(configured),
			stopCap(c.stateTimeout))
		run = func(ctx context.Context) error {
			if a == svcctl.Stop {
				_, err := engineCall(ctx, func(ctx context.Context) (client.ContainerStopResult, error) {
					return c.t.eng.ContainerStop(ctx, ref, client.ContainerStopOptions{Timeout: &grace})
				})
				return err
			}
			_, err := engineCall(ctx, func(ctx context.Context) (client.ContainerRestartResult, error) {
				return c.t.eng.ContainerRestart(ctx, ref, client.ContainerRestartOptions{Timeout: &grace})
			})
			return err
		}
	default:
		return svcctl.Result{}, notSentError(fmt.Sprintf("docker mode has no action %q; nothing was sent", a))
	}
	ctx, cancel := context.WithTimeout(ctx, c.stateTimeout)
	defer cancel()
	err := run(ctx)
	c.t.logf("docker: %s %s (%s): %s", call, c.t.ref(), shortID(ref), callOutcome(err))
	if err != nil {
		return svcctl.Result{}, err
	}
	return svcctl.Result{ExitCode: 0}, nil
}

// callOutcome is a mutating call's outcome for the operation log.
func callOutcome(err error) string {
	switch {
	case err == nil:
		return "done"
	case errors.Is(err, svcctl.ErrNotStarted):
		return "not done, the Engine did not act on it: " + err.Error()
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		return "outcome unknown, no answer in time: " + err.Error()
	}
	return "outcome unknown, the Engine may have acted on it: " + err.Error()
}

func stopTimeoutText(configured *int) string {
	if configured == nil {
		return "unset"
	}
	return strconv.Itoa(*configured) + "s"
}

// stopCap is floor(0.75 × stateTimeout) in whole seconds, never negative.
func stopCap(stateTimeout time.Duration) int {
	return max(0, int(0.75*stateTimeout.Seconds()))
}

// stopGrace is the Timeout (seconds) for ContainerStop and ContainerRestart
// (A-11): the container's own Config.StopTimeout, or Docker's default 10 s
// when it is nil, capped at floor(0.75 × stateTimeout) so the Engine's
// SIGKILL lands inside the bound. A negative configured value (Docker's
// "wait indefinitely") gets the cap. Do reads configured from the target's
// last inspect (the state read that precedes every stop and restart), with
// no extra Engine call; with no last inspect it is nil. The result is never
// negative and always strictly below stateTimeout.
//
//	(nil, 30s) → 10   (60, 30s) → 22   (0, 30s) → 0   (-1, 30s) → 22
//	(nil, 4s) → 3     (nil, 1s) → 0
func stopGrace(configured *int, stateTimeout time.Duration) int {
	limit := stopCap(stateTimeout)
	switch {
	case configured == nil:
		return min(dockerDefaultStopTimeout, limit)
	case *configured < 0:
		return limit
	}
	return min(*configured, limit)
}

// dockerTime parses a Docker time; the zero time 0001-01-01T00:00:00Z, and
// an unparsable one, give nil.
func dockerTime(s string) *time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.IsZero() {
		return nil
	}
	return &t
}

// dockerStatus maps an inspect to a svcctl.Status (FR-4):
//
//	running (not Paused) → running      paused, running+Paused → unknown
//	created → stopped                   exited 0, not OOM-killed → stopped
//	exited otherwise, dead → failed     restarting → starting
//	removing → stopping                 anything else → unknown
//
// MainPID is State.Pid. Since is StartedAt for running and starting, and
// FinishedAt otherwise. Raw is "<status> (exit <code>[, OOM-killed][,
// restarts <n>])".
func dockerStatus(r container.InspectResponse) svcctl.Status {
	s := r.State
	if s == nil {
		return svcctl.Status{Known: true, State: svcctl.Unknown, Raw: "no state"}
	}
	st := svcctl.Unknown
	switch s.Status {
	case "running":
		if !s.Paused {
			st = svcctl.Running
		}
	case "created":
		st = svcctl.Stopped
	case "exited":
		st = svcctl.Failed
		if s.ExitCode == 0 && !s.OOMKilled {
			st = svcctl.Stopped
		}
	case "dead":
		st = svcctl.Failed
	case "restarting":
		st = svcctl.Starting
	case "removing":
		st = svcctl.Stopping
	}
	since := s.FinishedAt
	if st == svcctl.Running || st == svcctl.Starting {
		since = s.StartedAt
	}
	raw := fmt.Sprintf("%s (exit %d", s.Status, s.ExitCode)
	if s.OOMKilled {
		raw += ", OOM-killed"
	}
	if r.RestartCount > 0 {
		raw += fmt.Sprintf(", restarts %d", r.RestartCount)
	}
	return svcctl.Status{Known: true, State: st, Since: dockerTime(since), MainPID: s.Pid, Raw: raw + ")"}
}
