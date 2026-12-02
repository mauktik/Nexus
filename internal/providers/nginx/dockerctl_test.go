// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Tests of planning/nginx-docker-runtime/test-cases.md TC-23 to TC-29,
// TC-107, TC-108 and TC-ERR7 to TC-ERR10 (WI 2.2): the docker service
// controller and the per-operation container identity, against the fake
// Engine of WI 2.1 driven through the real moby client.

package nginx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/mauktik/nexus/internal/svcctl"
)

// boundSlack is the slack of an elapsed-time assertion (test-strategy.md).
const boundSlack = 1500 * time.Millisecond

// d15Text is the D-15 refusal of Do(Reload), typed from TC-25.
const d15Text = "docker mode does not reload through the Engine: the reload is a SIGHUP the helper sends to " +
	"the identified master by pidfd (D-15); nothing was sent"

// testTarget is a target of the fake's container "nginx".
func testTarget(t *testing.T, f *fakeEngine, name string, pin bool, timeout time.Duration,
	log *bytes.Buffer) *dockerTarget {
	t.Helper()
	eng, err := newEngine(f.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	tg := &dockerTarget{eng: eng, name: name, timeout: timeout, pin: pin}
	if log != nil {
		tg.log = log
	}
	return tg
}

func testController(t *testing.T, f *fakeEngine, stateTimeout time.Duration, log *bytes.Buffer) dockerController {
	t.Helper()
	return dockerController{t: testTarget(t, f, "nginx", true, stateTimeout, log), stateTimeout: stateTimeout}
}

// pinned is a controller pinned by a first Status of the running container.
func pinned(t *testing.T, f *fakeEngine, log *bytes.Buffer) dockerController {
	t.Helper()
	c := testController(t, f, 30*time.Second, log)
	st, err := c.Status(context.Background(), "nginx")
	if err != nil || !st.Known {
		t.Fatalf("pinning Status: %+v, %v", st, err)
	}
	return c
}

// synthetic is inspect-running.json with one edit (TC-23's synthetic
// inputs; edited in the test, not stored as fixtures).
func synthetic(t *testing.T, edit func(*container.InspectResponse)) container.InspectResponse {
	t.Helper()
	r := fixtureInspect(t, "inspect-running.json")
	s := *r.State
	r.State = &s
	edit(&r)
	return r
}

type mappingRow struct {
	name string
	in   container.InspectResponse
	want svcctl.State
}

// mappingRows are TC-23's inputs, with the states typed from FR-4.
func mappingRows(t *testing.T) []mappingRow {
	t.Helper()
	fx := func(n string) container.InspectResponse { return fixtureInspect(t, n) }
	return []mappingRow{
		{"running", fx("inspect-running.json"), svcctl.Running},
		{"paused", fx("inspect-paused.json"), svcctl.Unknown},
		{"running+Paused", synthetic(t, func(r *container.InspectResponse) { r.State.Paused = true }), svcctl.Unknown},
		{"frozen", synthetic(t, func(r *container.InspectResponse) { r.State.Status = "frozen" }), svcctl.Unknown},
		{"created", fx("inspect-created.json"), svcctl.Stopped},
		{"exited 0", fx("inspect-exited-0.json"), svcctl.Stopped},
		{"exited 1", fx("inspect-exited-1.json"), svcctl.Failed},
		{"exited 137", synthetic(t, func(r *container.InspectResponse) {
			r.State.Status, r.State.Running, r.State.Pid, r.State.ExitCode = "exited", false, 0, 137
			r.State.FinishedAt = "2026-12-01T15:47:14.798884612Z"
			r.RestartCount = 3
		}), svcctl.Failed},
		{"exited 0+OOMKilled", synthetic(t, func(r *container.InspectResponse) {
			r.State.Status, r.State.Running, r.State.Pid, r.State.OOMKilled = "exited", false, 0, true
			r.State.FinishedAt = "2026-12-01T15:47:14.798884612Z"
		}), svcctl.Failed},
		{"dead", synthetic(t, func(r *container.InspectResponse) {
			r.State.Status, r.State.Running, r.State.Dead, r.State.Pid = "dead", false, true, 0
		}), svcctl.Failed},
		{"restarting", synthetic(t, func(r *container.InspectResponse) {
			r.State.Status, r.State.Restarting, r.State.Pid, r.State.ExitCode = "restarting", true, 0, 1
			r.RestartCount = 2
		}), svcctl.Starting},
		{"removing", synthetic(t, func(r *container.InspectResponse) { r.State.Status = "removing" }), svcctl.Stopping},
	}
}

// nginx-docker-runtime TC-23: dockerStatus maps every Engine state as FR-4 specifies
// Owner WI 2.2. Type: unit. Requirements: FR-4, A-13.
func TestDockerStatusMapping(t *testing.T) {
	for _, r := range mappingRows(t) {
		if got := dockerStatus(r.in).State; got != r.want {
			t.Errorf("%s: dockerStatus = %s; want %s", r.name, got, r.want)
		}
	}
}

// nginx-docker-runtime TC-24: Status carries MainPID, Since, Raw and Known as specified
// Owner WI 2.2. Type: unit. Requirements: FR-4, FR-7.
func TestDockerStatusFields(t *testing.T) {
	for _, r := range mappingRows(t) {
		got := dockerStatus(r.in)
		s := r.in.State
		if !got.Known {
			t.Errorf("%s: Known false", r.name)
		}
		if got.MainPID != s.Pid {
			t.Errorf("%s: MainPID %d; want %d", r.name, got.MainPID, s.Pid)
		}
		raw := s.FinishedAt
		if r.want == svcctl.Running || r.want == svcctl.Starting {
			raw = s.StartedAt
		}
		var want *time.Time
		if raw != zeroTime {
			ts, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				t.Fatalf("%s: %v", r.name, err)
			}
			want = &ts
		}
		switch {
		case want == nil && got.Since != nil:
			t.Errorf("%s: Since %v; want nil for %s", r.name, got.Since, raw)
		case want != nil && (got.Since == nil || !got.Since.Equal(*want)):
			t.Errorf("%s: Since %v; want %v", r.name, got.Since, *want)
		}
		wantRaw := fmt.Sprintf("%s (exit %d", s.Status, s.ExitCode)
		if s.OOMKilled {
			wantRaw += ", OOM-killed"
		}
		if r.in.RestartCount > 0 {
			wantRaw += fmt.Sprintf(", restarts %d", r.in.RestartCount)
		}
		wantRaw += ")"
		if got.Raw != wantRaw {
			t.Errorf("%s: Raw %q; want %q", r.name, got.Raw, wantRaw)
		}
	}
	if got := dockerStatus(mappingRows(t)[7].in).Raw; got != "exited (exit 137, restarts 3)" {
		t.Errorf("the worked example: Raw %q", got)
	}
	if got := (dockerController{}).Init(); got != "docker" {
		t.Errorf("Init() = %q; want docker", got)
	}

	f := newFakeEngine(t)
	f.removeContainer()
	st, err := testController(t, f, 30*time.Second, nil).Status(context.Background(), "nginx")
	if err != nil || st.Known {
		t.Errorf("Status of no container: %+v, %v; want Known false and no error", st, err)
	}
}

// stopRef is TC-26's independent reference of the A-11 grace.
func stopRef(c *int, s time.Duration) int {
	capped := int(0.75 * s.Seconds())
	v := 10
	switch {
	case c == nil:
	case *c < 0:
		v = capped
	default:
		v = *c
	}
	return min(v, capped)
}

func intp(v int) *int { return &v }

// nginx-docker-runtime TC-25: Do sends exactly one Engine call per lifecycle action, on the
// pinned ID, 304 is success, and Reload sends none
// Owner WI 2.2. Type: integration. Requirements: FR-4 (as amended), CON-4 (as amended) (D-15).
func TestDockerControllerDo(t *testing.T) {
	ctx := context.Background()
	const S = 30 * time.Second
	if fixtureInspect(t, "inspect-running.json").Config.StopTimeout != nil {
		t.Fatal("inspect-running.json has a StopTimeout: the captured default changed")
	}
	want := func(op string, configured *int) string {
		p := "/containers/" + fakePlaceholderID + "/" + op
		if op != "start" {
			p += "?t=" + strconv.Itoa(stopRef(configured, S))
		}
		return p
	}
	got := func(cs []fakeEngineCall) []string {
		var s []string
		for _, c := range cs {
			p := c.Path
			if q := c.Query.Encode(); q != "" {
				p += "?" + q
			}
			s = append(s, p)
		}
		return s
	}
	run := func(t *testing.T, configured *int) {
		f := newFakeEngine(t)
		f.setStopTimeout(configured)
		f.start()
		c := pinned(t, f, nil)
		for _, a := range []svcctl.Action{svcctl.Stop, svcctl.Start, svcctl.Restart} {
			res, err := c.Do(ctx, a, "nginx")
			if err != nil || res.ExitCode != 0 {
				t.Fatalf("Do(%s) = %+v, %v", a, res, err)
			}
		}
		wantCalls := []string{want("stop", configured), want("start", configured), want("restart", configured)}
		if g := got(f.mutating()); !reflect.DeepEqual(g, wantCalls) {
			t.Errorf("mutating calls %q; want %q", g, wantCalls)
		}

		n := len(f.Calls())
		_, err := c.Do(ctx, svcctl.Reload, "nginx")
		if !errors.Is(err, svcctl.ErrNotStarted) || err.Error() != d15Text {
			t.Errorf("Do(Reload) = %v; want ErrNotStarted with the D-15 text", err)
		}
		if extra := f.Calls()[n:]; len(extra) != 0 {
			t.Errorf("Do(Reload) made Engine calls: %q", got(extra))
		}

		mc := mobyClient(t, f.socket)
		before := inspectOf(t, mc, "nginx")
		if res, err := c.Do(ctx, svcctl.Start, "nginx"); err != nil || res.ExitCode != 0 {
			t.Errorf("Do(Start) when running = %+v, %v; want success", res, err)
		}
		if after := inspectOf(t, mc, "nginx"); after.State.Pid != before.State.Pid ||
			after.State.StartedAt != before.State.StartedAt {
			t.Error("Do(Start) when running changed the container")
		}
		f.mu.Lock()
		f.doStop(f.ctr)
		f.mu.Unlock()
		before = inspectOf(t, mc, "nginx")
		if res, err := c.Do(ctx, svcctl.Stop, "nginx"); err != nil || res.ExitCode != 0 {
			t.Errorf("Do(Stop) when stopped = %+v, %v; want success", res, err)
		}
		if after := inspectOf(t, mc, "nginx"); after.State.FinishedAt != before.State.FinishedAt ||
			after.State.Status != before.State.Status {
			t.Error("Do(Stop) when stopped changed the container")
		}
	}
	t.Run("no StopTimeout", func(t *testing.T) { run(t, nil) })
	t.Run("StopTimeout 60", func(t *testing.T) {
		st := fixtureInspect(t, "inspect-running-stoptimeout.json").Config.StopTimeout
		if st == nil || stopRef(st, S) != 22 {
			t.Fatalf("inspect-running-stoptimeout.json StopTimeout %v; want 60 (grace 22)", st)
		}
		run(t, st)
	})
}

// nginx-docker-runtime TC-26: The stop grace is the container's StopTimeout (10 s when unset),
// capped at three quarters of stateTimeout, always below the bound
// Owner WI 2.2. Type: unit. Requirements: FR-4, A-11 (changed at the Step 5.5 checkpoint).
func TestStopGrace(t *testing.T) {
	configured := []*int{nil, intp(-1), intp(0), intp(5), intp(10), intp(60), intp(3600)}
	states := []time.Duration{1500 * time.Millisecond, 999 * time.Millisecond}
	for s := time.Second; s <= 600*time.Second; s += time.Second {
		states = append(states, s)
	}
	show := func(c *int) string {
		if c == nil {
			return "nil"
		}
		return strconv.Itoa(*c)
	}
	for _, s := range states {
		for _, c := range configured {
			g := stopGrace(c, s)
			if want := stopRef(c, s); g != want {
				t.Errorf("stopGrace(%s, %s) = %d; want %d", show(c), s, g, want)
			}
			if g < 0 || g > int(0.75*s.Seconds()) || float64(g) >= s.Seconds() {
				t.Errorf("stopGrace(%s, %s) = %d: outside [0, cap] or not below the bound", show(c), s, g)
			}
			if s < time.Second && g != 0 {
				t.Errorf("stopGrace(%s, %s) = %d; want 0", show(c), s, g)
			}
		}
	}
	for _, ex := range []struct {
		c    *int
		s    time.Duration
		want int
	}{
		{nil, 30 * time.Second, 10}, {intp(60), 30 * time.Second, 22}, {intp(0), 30 * time.Second, 0},
		{intp(-1), 30 * time.Second, 22}, {nil, 4 * time.Second, 3}, {nil, time.Second, 0},
	} {
		if g := stopGrace(ex.c, ex.s); g != ex.want {
			t.Errorf("worked example stopGrace(%s, %s) = %d; want %d", show(ex.c), ex.s, g, ex.want)
		}
	}
	if dockerDefaultStopTimeout != 10 {
		t.Errorf("dockerDefaultStopTimeout = %d; want 10 (A-11)", dockerDefaultStopTimeout)
	}
}

// inspectPaths are the paths of the fake's inspect calls.
func inspectPaths(cs []fakeEngineCall) []string {
	var p []string
	for _, c := range cs {
		if c.Method == http.MethodGet && strings.HasSuffix(c.Path, "/json") && strings.HasPrefix(c.Path, "/containers/") {
			p = append(p, c.Path)
		}
	}
	return p
}

// nginx-docker-runtime TC-27: A pinning target follows the ID after the first inspect; a non-
// pinning target always resolves the name
// Owner WI 2.2. Type: integration. Requirements: FR-5.
func TestDockerTargetPinning(t *testing.T) {
	byName, byID := "/containers/nginx/json", "/containers/"+fakePlaceholderID+"/json"
	for _, row := range []struct {
		name, ref string
		pin       bool
		want      []string
	}{
		{"pin", "nginx", true, []string{byName, byID, byID}},
		{"no pin", "nginx", false, []string{byName, byName, byName}},
		{"pin by ID", fakePlaceholderID, true, []string{byID, byID, byID}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newFakeEngine(t)
			f.start()
			tg := testTarget(t, f, row.ref, row.pin, 2*time.Second, nil)
			for range 3 {
				if _, err := tg.Inspect(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			if got := inspectPaths(f.Calls()); !reflect.DeepEqual(got, row.want) {
				t.Errorf("inspect paths %q; want %q", got, row.want)
			}
		})
	}
}

// nginx-docker-runtime TC-28: Removal or replacement after the pin is errContainerReplaced naming
// both IDs
// Owner WI 2.2. Type: integration. Requirements: FR-5, ASM-5, A-15.
func TestDockerTargetReplaced(t *testing.T) {
	ctx := context.Background()
	old := fakePlaceholderID[:12]
	for _, row := range []struct {
		name, ref string
		act       func(*fakeEngine)
		replaced  bool
	}{
		{"replaced", "nginx", (*fakeEngine).replace, true},
		{"removed", "nginx", (*fakeEngine).removeContainer, false},
		{"removed, ID configured", fakePlaceholderID, (*fakeEngine).removeContainer, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newFakeEngine(t)
			f.start()
			tg := testTarget(t, f, row.ref, true, 2*time.Second, nil)
			if _, err := tg.Inspect(ctx); err != nil {
				t.Fatal(err)
			}
			row.act(f)
			n := len(f.Calls())
			_, err := tg.Inspect(ctx)
			if !errors.Is(err, errContainerReplaced) {
				t.Fatalf("Inspect after %s = %v; want errContainerReplaced", row.name, err)
			}
			want := fmt.Sprintf("container nginx was removed during the operation (%s)", old)
			if row.replaced {
				f.mu.Lock()
				nu := f.ctr.id[:12]
				f.mu.Unlock()
				want = fmt.Sprintf("container nginx was replaced during the operation (%s → %s)", old, nu)
			}
			if row.ref != "nginx" {
				want = strings.Replace(want, "container nginx", "container "+row.ref, 1)
			}
			if err.Error() != want {
				t.Errorf("error %q; want %q", err, want)
			}
			paths := inspectPaths(f.Calls()[n:])
			wantPaths := []string{"/containers/" + fakePlaceholderID + "/json", "/containers/" + row.ref + "/json"}
			if !reflect.DeepEqual(paths, wantPaths) {
				t.Errorf("inspects %q; want the pinned ID, then exactly one by the configured name: %q", paths,
					wantPaths)
			}
		})
	}
}

// linesWith returns the log lines that contain s.
func linesWith(log, s string) []string {
	var out []string
	for l := range strings.Lines(log) {
		if strings.Contains(l, s) {
			out = append(out, strings.TrimSpace(l))
		}
	}
	return out
}

// nginx-docker-runtime TC-29: The operation log shows every mutating Engine call, and inspects
// only when something changed
// Owner WI 2.2. Type: integration. Requirements: FR-15.
func TestDockerControllerLogging(t *testing.T) {
	ctx := context.Background()
	f := newFakeEngine(t)
	f.start()
	var log bytes.Buffer
	c := testController(t, f, 30*time.Second, &log)
	for range 20 {
		if _, err := c.t.Inspect(ctx); err != nil {
			t.Fatal(err)
		}
	}
	pin := linesWith(log.String(), "docker: inspect")
	if len(pin) != 1 || len(strings.Split(strings.TrimSpace(log.String()), "\n")) != 1 {
		t.Fatalf("20 unchanged inspects logged %q; want exactly the pin's line", log.String())
	}
	pid := strconv.Itoa(inspectOf(t, mobyClient(t, f.socket), "nginx").State.Pid)
	for _, s := range []string{fakePlaceholderID[:12], "running", pid} {
		if !strings.Contains(pin[0], s) {
			t.Errorf("pin line %q does not name %s", pin[0], s)
		}
	}

	log.Reset()
	if _, err := c.Do(ctx, svcctl.Stop, "nginx"); err != nil {
		t.Fatal(err)
	}
	for stopBy := time.Now().Add(10 * time.Second); ; {
		st, err := c.Status(ctx, "nginx")
		if err != nil {
			t.Fatal(err)
		}
		if st.State == svcctl.Stopped {
			break
		}
		if time.Now().After(stopBy) {
			t.Fatalf("the container is still %s 10s after the stop", st.State)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for range 5 {
		if _, err := c.Status(ctx, "nginx"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.Do(ctx, svcctl.Start, "nginx"); err != nil {
		t.Fatal(err)
	}
	out := log.String()
	wantStop := fmt.Sprintf("stop (grace %ds; StopTimeout unset, cap %ds)", stopRef(nil, 30*time.Second),
		int(0.75*(30*time.Second).Seconds()))
	if l := linesWith(out, wantStop); len(l) != 1 || !strings.Contains(l[0], "done") {
		t.Errorf("stop lines %q; want one naming %q and its outcome", l, wantStop)
	}
	starts := linesWith(out, "docker: start")
	if len(starts) != 1 || strings.Contains(starts[0], "grace") || !strings.Contains(starts[0], "done") {
		t.Errorf("start lines %q; want one, with its outcome and no grace", starts)
	}
	if l := linesWith(out, "docker: inspect"); len(l) != 1 || !strings.Contains(l[0], "exited") {
		t.Errorf("inspect lines %q; want one, for the change to exited", l)
	}
	if n := len(strings.Split(strings.TrimSpace(out), "\n")); n != 3 {
		t.Errorf("log %q has %d lines; want 3 (stop, the change, start)", out, n)
	}
	if strings.Contains(strings.ToLower(out), "reload") || strings.Contains(out, "kill") {
		t.Errorf("the controller logged a reload or kill line: %q", out)
	}
}

// nginx-docker-runtime TC-ERR7: The controller never reloads through the Engine
// Owner WI 2.2. Type: integration. Requirements: FR-4 (as amended), CON-4 (as amended), NFR-4
// (D-15).
func TestDockerControllerNeverReloads(t *testing.T) {
	ctx := context.Background()
	type stateKey struct {
		status       container.ContainerState
		pid, restart int
	}
	for _, name := range []string{"running", "paused", "restarting", "stopped", "replaced"} {
		t.Run(name, func(t *testing.T) {
			f := newFakeEngine(t)
			t0 := time.Now()
			now := t0
			f.setClock(func() time.Time { return now })
			if name == "restarting" {
				f.setModel(fakeCrashLoop(100*time.Millisecond, 10*time.Second))
			}
			f.start()
			c := pinned(t, f, nil)
			huped := 0
			switch name {
			case "paused":
				f.setOnHUP(func() { huped++ })
				f.pause()
			case "restarting":
				f.mu.Lock()
				now = t0.Add(200 * time.Millisecond)
				f.mu.Unlock()
			case "stopped":
				f.mu.Lock()
				f.doStop(f.ctr)
				f.mu.Unlock()
			case "replaced":
				f.replace()
			}
			mc := mobyClient(t, f.socket)
			before := inspectOf(t, mc, "nginx")
			if name == "restarting" && before.State.Status != "restarting" {
				t.Fatalf("the crash loop reads %s, not restarting", before.State.Status)
			}
			n := len(f.Calls())
			_, err := c.Do(ctx, svcctl.Reload, "nginx")
			if extra := f.Calls()[n:]; len(extra) != 0 {
				t.Errorf("Do(Reload) made Engine calls: %+v", extra)
			}
			if !errors.Is(err, svcctl.ErrNotStarted) || errors.Is(err, context.DeadlineExceeded) ||
				errors.Is(err, context.Canceled) || errors.Is(err, errContainerReplaced) {
				t.Errorf("Do(Reload) = %v; want only ErrNotStarted", err)
			}
			if err != nil && err.Error() != d15Text {
				t.Errorf("Do(Reload) text %q; want the D-15 text", err)
			}
			if name == "paused" {
				f.unpause()
				if huped != 0 {
					t.Errorf("onHUP ran %d times after the unpause; want 0", huped)
				}
				return
			}
			after := inspectOf(t, mc, "nginx")
			k := func(r container.InspectResponse) stateKey {
				return stateKey{r.State.Status, r.State.Pid, r.RestartCount}
			}
			if name != "restarting" && k(after) != k(before) {
				t.Errorf("the container changed: %+v -> %+v", k(before), k(after))
			}
		})
	}
	if _, ok := reflect.TypeFor[engineAPI]().MethodByName("ContainerKill"); ok {
		t.Error("engineAPI has ContainerKill: production code could send an Engine kill (D-15)")
	}
}

// nginx-docker-runtime TC-ERR8: A hung Engine call is bounded by stateTimeout and passes the
// deadline through
// Owner WI 2.2. Type: integration. Requirements: NFR-2, FR-4.
func TestDockerControllerHungBounded(t *testing.T) {
	const S = 300 * time.Millisecond
	check := func(t *testing.T, what string, start time.Time, err error) {
		t.Helper()
		if el := time.Since(start); el > S+boundSlack {
			t.Errorf("%s took %s; want at most %s", what, el, S+boundSlack)
		}
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, svcctl.ErrNotStarted) {
			t.Errorf("%s = %v; want a deadline, not ErrNotStarted", what, err)
		}
	}
	t.Run("inspect", func(t *testing.T) {
		f := newFakeEngine(t)
		f.start()
		f.hangPath("/json")
		start := time.Now()
		_, err := testController(t, f, S, nil).Status(context.Background(), "nginx")
		check(t, "Status", start, err)
	})
	t.Run("restart", func(t *testing.T) {
		f := newFakeEngine(t)
		f.start()
		c := testController(t, f, S, nil)
		if _, err := c.Status(context.Background(), "nginx"); err != nil {
			t.Fatal(err)
		}
		f.hangPath("/restart")
		start := time.Now()
		_, err := c.Do(context.Background(), svcctl.Restart, "nginx")
		check(t, "Do(Restart)", start, err)
	})
}

// nginx-docker-runtime TC-ERR9: A 5xx after the request was sent is left unwrapped as possibly
// delivered
// Owner WI 2.2. Type: integration. Requirements: FR-4.
func TestDockerController5xx(t *testing.T) {
	f := newFakeEngine(t)
	f.start()
	c := pinned(t, f, nil)
	mc := mobyClient(t, f.socket)
	before := inspectOf(t, mc, "nginx")
	f.failWith5xx("/restart", true)
	_, err := c.Do(context.Background(), svcctl.Restart, "nginx")
	if err == nil || errors.Is(err, svcctl.ErrNotStarted) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled) {
		t.Errorf("Do(Restart) on a 5xx = %v; want neither ErrNotStarted nor a context error", err)
	}
	if after := inspectOf(t, mc, "nginx"); after.State.Pid == 0 || after.State.Pid == before.State.Pid {
		t.Errorf("Pid %d -> %d: the restart's effect is not shown", before.State.Pid, after.State.Pid)
	}
}

// nginx-docker-runtime TC-ERR10: An absent or refused socket is not started
// Owner WI 2.2. Type: integration. Requirements: FR-4.
func TestDockerControllerNoSocket(t *testing.T) {
	for _, row := range []struct{ name, socket string }{
		{"absent", absentSocket(t)},
		{"refused", refusedSocket(t)},
	} {
		t.Run(row.name, func(t *testing.T) {
			eng, err := newEngine(row.socket)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = eng.Close() })
			c := dockerController{t: &dockerTarget{eng: eng, name: "nginx", timeout: 2 * time.Second, pin: true},
				stateTimeout: 2 * time.Second}
			_, serr := c.Status(context.Background(), "nginx")
			_, derr := c.Do(context.Background(), svcctl.Start, "nginx")
			for what, err := range map[string]error{"Status": serr, "Do(Start)": derr} {
				if !errors.Is(err, svcctl.ErrNotStarted) {
					t.Errorf("%s = %v; want ErrNotStarted", what, err)
				}
				if err != nil && !strings.Contains(err.Error(), row.socket) {
					t.Errorf("%s: %q does not name the socket %s", what, err, row.socket)
				}
			}
		})
	}
}

// nginx-docker-runtime TC-107: A connection dropped after the effect is possibly delivered for
// Start, Stop and Restart
// Owner WI 2.2. Type: integration. Requirements: FR-4, NFR-4 (F6, A-39).
func TestDockerControllerDroppedAfterEffect(t *testing.T) {
	for _, row := range []struct {
		action  svcctl.Action
		path    string
		running bool
	}{
		{svcctl.Start, "/start", false},
		{svcctl.Stop, "/stop", true},
		{svcctl.Restart, "/restart", true},
	} {
		t.Run(string(row.action), func(t *testing.T) {
			f := newFakeEngine(t)
			f.start()
			var log bytes.Buffer
			c := pinned(t, f, &log)
			if !row.running {
				f.mu.Lock()
				f.doStop(f.ctr)
				f.mu.Unlock()
			}
			mc := mobyClient(t, f.socket)
			before := inspectOf(t, mc, "nginx")
			f.dropAfterEffect(row.path)
			log.Reset()
			_, err := c.Do(context.Background(), row.action, "nginx")
			if err == nil || errors.Is(err, svcctl.ErrNotStarted) || errors.Is(err, context.DeadlineExceeded) ||
				errors.Is(err, context.Canceled) {
				t.Errorf("Do(%s) = %v; want neither ErrNotStarted nor a context error", row.action, err)
			}
			after := inspectOf(t, mc, "nginx")
			switch row.action {
			case svcctl.Start:
				if after.State.Status != "running" {
					t.Errorf("after Start: %s", after.State.Status)
				}
			case svcctl.Stop:
				if after.State.Status != "exited" {
					t.Errorf("after Stop: %s", after.State.Status)
				}
			case svcctl.Restart:
				if after.State.Pid == 0 || after.State.Pid == before.State.Pid {
					t.Errorf("after Restart: Pid %d -> %d", before.State.Pid, after.State.Pid)
				}
			}
			l := linesWith(log.String(), "docker: "+string(row.action))
			if len(l) != 1 || !strings.Contains(l[0], "outcome unknown") || strings.Contains(l[0], "not sent") {
				t.Errorf("log %q; want one line saying the outcome is unknown", l)
			}
		})
	}
}

// nginx-docker-runtime TC-108: A start of a dead container is refused by the Engine and not
// delivered
// Owner WI 2.2. Type: integration. Requirements: FR-4, NFR-4 (F3, A-38).
func TestDockerStartDeadConflict(t *testing.T) {
	var fx struct{ Message string }
	if err := json.Unmarshal(fixtureBytes(t, "start-dead.json"), &fx); err != nil || fx.Message == "" {
		t.Fatalf("start-dead.json: %+v, %v", fx, err)
	}
	f := newFakeEngine(t)
	f.start()
	f.setStatus("dead")
	c := testController(t, f, 30*time.Second, nil)
	st, err := c.Status(context.Background(), "nginx")
	if err != nil || st.State != svcctl.Failed {
		t.Fatalf("Status of dead = %+v, %v; want failed", st, err)
	}
	_, err = c.Do(context.Background(), svcctl.Start, "nginx")
	if !errors.Is(err, svcctl.ErrNotStarted) || !strings.Contains(fmt.Sprint(err), fx.Message) {
		t.Errorf("Do(Start) of dead = %v; want ErrNotStarted quoting %q", err, fx.Message)
	}
	if s := inspectOf(t, mobyClient(t, f.socket), "nginx").State.Status; s != "dead" {
		t.Errorf("state after the refused start: %s; want dead", s)
	}
}
