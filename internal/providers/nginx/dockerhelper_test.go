// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Tests of planning/nginx-docker-runtime/test-cases.md TC-47 to TC-57,
// TC-60, TC-110 to TC-112, TC-132, TC-E5, TC-E8, TC-E10 and TC-ERR16 to
// TC-ERR19 (WI 3.2): the helper side of docker mode, its env, the
// lifecycle on the container, the test inside it, the stopped-container
// policy and the phase gates, through runHelper with an env built by
// newDockerEnv on the fake Engine of WI 2.1.
//
// TC-85 and TC-ERR37 (WI 5.3) check the docker shadow tester's selection
// and its stopped-container refusal; the shadow rows of TC-60 were retired
// by WI 5.3, which ships the docker shadow test.

package nginx

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/mauktik/nexus/internal/apitypes"
	"github.com/mauktik/nexus/internal/auth"
	"github.com/mauktik/nexus/internal/config"
	"github.com/mauktik/nexus/internal/problem"
	"github.com/mauktik/nexus/internal/providers/nginx/spec"
	"github.com/mauktik/nexus/internal/svcctl"
	"github.com/mauktik/nexus/internal/systemspec"
)

// timedCall is one Engine call the test wrapper saw: when it was sent and
// answered on the client side, its context's deadline, and, for an
// inspect, the answer.
type timedCall struct {
	name           string
	ref            string
	sent, answered time.Time
	deadline       time.Time
	err            error
	inspect        container.InspectResponse
}

// timedEngine wraps the env's one Engine handle (e.docker.target.eng, F22)
// after newDockerEnv built it, so it sees every Engine call of the
// operation. beforeInspect, when set, runs before the n-th inspect (from 1)
// is forwarded.
type timedEngine struct {
	engineAPI
	mu            sync.Mutex
	calls         []timedCall
	inspects      int
	beforeInspect func(n int)
}

func (e *timedEngine) record(c timedCall) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, c)
}

func (e *timedEngine) Calls() []timedCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.calls)
}

func (e *timedEngine) of(name string) []timedCall {
	var out []timedCall
	for _, c := range e.Calls() {
		if c.name == name {
			out = append(out, c)
		}
	}
	return out
}

func begin(ctx context.Context, name, ref string) timedCall {
	c := timedCall{name: name, ref: ref, sent: time.Now()}
	c.deadline, _ = ctx.Deadline()
	return c
}

func (e *timedEngine) ContainerInspect(ctx context.Context, id string, o client.ContainerInspectOptions) (
	client.ContainerInspectResult, error) {
	e.mu.Lock()
	e.inspects++
	n, hook := e.inspects, e.beforeInspect
	e.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	c := begin(ctx, "inspect", id)
	r, err := e.engineAPI.ContainerInspect(ctx, id, o)
	c.answered, c.err, c.inspect = time.Now(), err, r.Container
	e.record(c)
	return r, err
}

func (e *timedEngine) ContainerStart(ctx context.Context, id string, o client.ContainerStartOptions) (
	client.ContainerStartResult, error) {
	c := begin(ctx, "start", id)
	r, err := e.engineAPI.ContainerStart(ctx, id, o)
	c.answered, c.err = time.Now(), err
	e.record(c)
	return r, err
}

func (e *timedEngine) ContainerRestart(ctx context.Context, id string, o client.ContainerRestartOptions) (
	client.ContainerRestartResult, error) {
	c := begin(ctx, "restart", id)
	r, err := e.engineAPI.ContainerRestart(ctx, id, o)
	c.answered, c.err = time.Now(), err
	e.record(c)
	return r, err
}

func (e *timedEngine) ContainerLogs(ctx context.Context, id string, o client.ContainerLogsOptions) (
	client.ContainerLogsResult, error) {
	c := begin(ctx, "logs", id)
	r, err := e.engineAPI.ContainerLogs(ctx, id, o)
	c.answered, c.err = time.Now(), err
	e.record(c)
	return r, err
}

// running reports whether an inspect the wrapper saw shows the container
// running and not paused.
func (c timedCall) running() bool {
	return c.err == nil && c.inspect.State != nil && c.inspect.State.Status == container.StateRunning &&
		!c.inspect.State.Paused
}

// rawRef is TC-24's formula for Status.Raw, typed independently of
// dockerStatus.
func rawRef(r container.InspectResponse) string {
	s := r.State
	raw := fmt.Sprintf("%s (exit %d", s.Status, s.ExitCode)
	if s.OOMKilled {
		raw += ", OOM-killed"
	}
	if r.RestartCount > 0 {
		raw += fmt.Sprintf(", restarts %d", r.RestartCount)
	}
	return raw + ")"
}

// helperRig is a docker-mode helper over the fake Engine: a host
// includeDir with one enabled site, and fakenginx over it as the
// container's nginx, which the fake's exec hook runs for each exec.
type helperRig struct {
	t     *testing.T
	f     *fakeEngine
	root  string
	inc   string
	bin   string // fakenginx, the container's nginx
	state time.Duration
	test  time.Duration
	// wrap, when set, wraps the env's Engine handle after newDockerEnv.
	wrap func(engineAPI) engineAPI
}

func newHelperRig(t *testing.T) *helperRig {
	t.Helper()
	f := newFakeEngine(t)
	root := t.TempDir()
	r := &helperRig{t: t, f: f, root: root, inc: filepath.Join(root, "conf.d"), bin: filepath.Join(root, "nginx"),
		state: 30 * time.Second, test: 30 * time.Second}
	emptyDir(t, r.inc)
	writeTree(t, r.inc, map[string]string{"a.conf": validSite})
	installFakeNginx(t, r.bin, fakeDirs(t, root, r.inc))
	f.useFakeNginx(r.bin)
	return r
}

// timed makes the rig wrap the env's Engine handle with a timedEngine,
// which it returns.
func (r *helperRig) timed() *timedEngine {
	te := &timedEngine{}
	r.wrap = func(eng engineAPI) engineAPI {
		te.engineAPI = eng
		return te
	}
	return te
}

// input is the input.json prepare writes for docker action.
func (r *helperRig) input(action string) helperInput {
	s := snapshot(effectiveSettings(config.Default().Providers.Nginx.Settings, alpine.OS))
	s.IncludeDir, s.Service, s.StateTimeout, s.TestTimeout = r.inc, "nginx", r.state, r.test
	return helperInput{OperationID: "op-" + action, Action: dockerActionPrefix + action, Settings: s,
		InitSystem: string(dockerInit), Nginx: DefaultNginx, Runtime: RuntimeDocker, DockerSocket: r.f.socket,
		Container: &containerInput{Name: "nginx", IncludeDir: "/etc/nginx/conf.d", Nginx: DefaultNginx}}
}

// helperRun is one runHelper of a docker action.
type helperRun struct {
	res     helperResult
	log     string
	began   time.Time
	ended   time.Time
	ctx     context.Context
	built   env
	stdout  *syncBuffer
	content []byte
}

func (h helperRun) failed(t *testing.T, slug problem.Slug) string {
	t.Helper()
	if h.res.Error == nil || h.res.Error.Slug != slug {
		t.Fatalf("result %s, error %+v; want %s\nlog:\n%s", h.res.Result, h.res.Error, slug, h.log)
	}
	return h.res.Error.Detail
}

func (h helperRun) service(t *testing.T) spec.ServiceResult {
	t.Helper()
	if h.res.Error != nil {
		t.Fatalf("failed %s: %s\nlog:\n%s", h.res.Error.Slug, h.res.Error.Detail, h.log)
	}
	var s spec.ServiceResult
	if err := json.Unmarshal(h.res.Result, &s); err != nil {
		t.Fatalf("result %s: %v", h.res.Result, err)
	}
	return s
}

// run runs docker action through runHelper, with in edited by edit and,
// when content is set, a write's content in the operation's directory.
func (r *helperRig) run(action string, edit func(*helperInput), content []byte) helperRun {
	t := r.t
	t.Helper()
	in := r.input(action)
	if edit != nil {
		edit(&in)
	}
	dir := t.TempDir()
	if err := writeJSONAtomic(dir, inputFile, in); err != nil {
		t.Fatal(err)
	}
	if content != nil {
		if err := os.WriteFile(filepath.Join(dir, contentFile), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h := helperRun{stdout: &syncBuffer{}, ctx: context.Background(), content: content}
	build := func(in helperInput, out io.Writer) (env, error) {
		e, err := newEnv(in, out)
		if err != nil {
			return e, err
		}
		if e.docker == nil {
			t.Fatal("newEnv on docker input built no docker env")
		}
		if r.wrap != nil {
			e.docker.target.eng = r.wrap(e.docker.target.eng)
		}
		h.built = e
		return e, nil
	}
	h.began = time.Now()
	if code := runHelper(h.ctx, dir, h.stdout, io.Discard, build); code != 0 {
		t.Fatalf("runHelper exited %d\n%s", code, h.stdout.String())
	}
	h.ended = time.Now()
	h.log = h.stdout.String()
	if ok, err := readJSON(dir, resultFile, &h.res); err != nil || !ok {
		t.Fatalf("result.json: %v, %v", ok, err)
	}
	return h
}

// posts are the fake's POST calls whose path ends in suffix.
func posts(f *fakeEngine, suffix string) []fakeEngineCall {
	var out []fakeEngineCall
	for _, c := range f.mutating() {
		if strings.HasSuffix(c.Path, suffix) {
			out = append(out, c)
		}
	}
	return out
}

// lifecyclePosts are the fake's start, stop, restart and kill calls.
func lifecyclePosts(f *fakeEngine) []string {
	var out []string
	for _, c := range f.mutating() {
		for _, s := range []string{"/start", "/stop", "/restart", "/kill"} {
			if strings.HasPrefix(c.Path, "/containers/") && strings.HasSuffix(c.Path, s) {
				out = append(out, callLine(c))
			}
		}
	}
	return out
}

// skipLine is the pretest-skipped reason in the operation log (OQ-1).
const skipLine = "with runtime: docker nginx -t runs inside the running container"

// fakeState is the fake container's status, Pid and StartedAt now.
func fakeState(f *fakeEngine) (status string, pid int, started time.Time) {
	defer f.lock()()
	f.settle()
	return f.ctr.status, f.ctr.pid, f.ctr.startedAt
}

// stableCheck checks the A-33 window over the wrapper's inspects: at least
// two running inspects with the anchor's StartedAt and RestartCount, the
// last sent at least dockerStableWindow after the anchor's answer, and the
// result returned within statePoll plus boundSlack after the window
// closed. It returns the anchor's answer time.
func stableCheck(t *testing.T, te *timedEngine, ended time.Time) time.Time {
	t.Helper()
	var run []timedCall
	for _, c := range te.of("inspect") {
		if !c.running() {
			run = nil
			continue
		}
		if len(run) > 0 && (c.inspect.State.StartedAt != run[0].inspect.State.StartedAt ||
			c.inspect.RestartCount != run[0].inspect.RestartCount) {
			run = nil
		}
		run = append(run, c)
	}
	if len(run) < 2 {
		t.Fatalf("%d running inspects with one StartedAt and RestartCount at the end; want at least 2", len(run))
	}
	anchor, last := run[0], run[len(run)-1]
	if gap := last.sent.Sub(anchor.answered); gap < dockerStableWindow {
		t.Errorf("success after running inspects %s apart (anchor answer to last send); want at least %s", gap,
			dockerStableWindow)
	}
	if lo := anchor.answered.Add(dockerStableWindow); ended.Before(lo) {
		t.Errorf("the result returned %s after the anchor's answer; want no sooner than %s",
			ended.Sub(anchor.answered), dockerStableWindow)
	}
	if hi := anchor.answered.Add(dockerStableWindow + statePoll + boundSlack); ended.After(hi) {
		t.Errorf("the result returned %s after the anchor's answer; want at most %s", ended.Sub(anchor.answered),
			dockerStableWindow+statePoll+boundSlack)
	}
	return anchor.answered
}

// nginx-docker-runtime TC-47: Start of a stopped container skips the pretest and converges
// Owner WI 3.2. Type: integration. Requirements: FR-8, OQ-1, FR-15.
func TestDockerStartFromStopped(t *testing.T) {
	r := newHelperRig(t)
	r.f.start()
	r.f.stopFake() // exited 0, healthy
	r.state = 3 * time.Second
	te := r.timed()
	_, oldPid, _ := fakeState(r.f)

	h := r.run(actionStart, nil, nil)
	res := h.service(t)
	_, pid, _ := fakeState(r.f)
	if !res.Changed || res.State != string(svcctl.Running) || res.MainPID == nil || *res.MainPID != pid ||
		pid == oldPid || res.TestOutput != "" {
		t.Errorf("result %+v (fake pid %d, was %d); want changed, running, the new pid and no test output", res,
			pid, oldPid)
	}
	if n := len(execCreates(t, r.f)); n != 0 {
		t.Errorf("%d exec creates; want none: a stopped container is not tested", n)
	}
	if !strings.Contains(h.log, skipLine) {
		t.Errorf("the log has no pretest-skipped reason %q:\n%s", skipLine, h.log)
	}
	id := r.f.ctr.id
	if got, want := lifecyclePosts(r.f), []string{"POST /containers/" + id + "/start"}; !slices.Equal(got, want) {
		t.Errorf("mutating calls %q; want %q", got, want)
	}
	stableCheck(t, te, h.ended)
}

// nginx-docker-runtime TC-48: Start of a running container is a no-op
// Owner WI 3.2. Type: integration. Requirements: FR-8.
func TestDockerStartIdempotent(t *testing.T) {
	r := newHelperRig(t)
	r.f.start()
	res := r.run(actionStart, nil, nil).service(t)
	if res.Changed || res.State != string(svcctl.Running) {
		t.Errorf("result %+v; want unchanged and running", res)
	}
	if m := r.f.mutating(); len(m) != 0 {
		t.Errorf("mutating calls %v; want none", m)
	}
}

// emergLines is TC-49's log: logs-emerg.bin's 50 captured lines after 10
// earlier lines, so a tail of 50 drops the first 10.
func emergLines(t *testing.T) []fakeLogLine {
	t.Helper()
	var lines []fakeLogLine
	for i := range 10 {
		lines = append(lines, fakeLogLine{stream: 2, text: fmt.Sprintf("2026/12/01 15:47:%02d [notice] 1#1: "+
			"an earlier line %d\n", i, i)})
	}
	for _, fr := range demux(t, fixtureBytes(t, "logs-emerg.bin")) {
		lines = append(lines, fakeLogLine{stream: fr.Stream, text: fr.Text})
	}
	if len(lines) != 60 {
		t.Fatalf("%d log lines; want 60", len(lines))
	}
	return lines
}

// nginx-docker-runtime TC-49: A start that ends exited reports failure with the container's last
// log lines
// Owner WI 3.2. Type: integration. Requirements: FR-8, A-12.
func TestDockerStartFailsWithLogs(t *testing.T) {
	r := newHelperRig(t)
	lines := emergLines(t)
	r.f.setLogs(lines)
	r.f.setModel(fakeExitsOnStart(1, 50*time.Millisecond, ""))
	te := r.timed()
	base := runtime.NumGoroutine()

	h := r.run(actionStart, nil, nil)
	detail := h.failed(t, problem.DependencyUnavailable)
	const lead = "nginx is failed after start, not running (docker: exited (exit 1)); its last log lines:"
	emerg := strings.TrimSuffix(lines[len(lines)-1].text, "\n")
	if !strings.HasPrefix(detail, lead) || !strings.Contains(detail, emerg) || len(detail) > initOutputCap {
		t.Errorf("detail (%d bytes) %q; want it to start %q, hold %q and be at most %d bytes", len(detail), detail,
			lead, emerg, initOutputCap)
	}
	var last50 strings.Builder
	for _, l := range lines[10:] {
		last50.WriteString(l.text)
	}
	if last50.Len() <= initOutputCap {
		t.Fatalf("the last 50 lines are %d bytes; the cap case needs more than %d", last50.Len(), initOutputCap)
	}
	if strings.Contains(detail, lines[10].text) {
		t.Errorf("the detail holds the first of the 50 lines, so it was not cut")
	}
	if !strings.Contains(h.log, last50.String()) || strings.Contains(h.log, "an earlier line") {
		t.Errorf("the operation log does not hold exactly the last 50 lines:\n%s", h.log)
	}
	logs := r.f.Calls()
	var q []string
	for _, c := range logs {
		if strings.HasSuffix(c.Path, "/logs") {
			q = append(q, c.Query.Encode())
		}
	}
	if !slices.Equal(q, []string{"stderr=1&stdout=1&tail=50"}) {
		t.Errorf("logs requests %q; want one with tail=50 and both streams", q)
	}
	if lc := te.of("logs"); len(lc) != 1 || h.ended.Sub(lc[0].sent) > dockerTailTimeout {
		t.Errorf("logs calls %+v; want one, done within %s", lc, dockerTailTimeout)
	}
	deadline := time.Now().Add(time.Second)
	for {
		if _, l := r.f.OpenStreams(); l == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the log stream is still open 1s after the start returned")
		}
		time.Sleep(10 * time.Millisecond)
	}
	drainGoroutines(t, base)
}

// capturedCrashLoop is the crash loop's run length and first backoff from
// inspect-crashloop.jsonl, as TC-E1 derives them.
func capturedCrashLoop(t *testing.T) (runFor, backoff time.Duration) {
	t.Helper()
	parse := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	var starts, ends []time.Time
	for line := range strings.Lines(string(fixtureBytes(t, "inspect-crashloop.jsonl"))) {
		var s crashSample
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			t.Fatal(err)
		}
		if st := parse(s.State.StartedAt); len(starts) == 0 || !st.Equal(starts[len(starts)-1]) {
			starts = append(starts, st)
		}
		if s.State.FinishedAt != zeroTime {
			if e := parse(s.State.FinishedAt); len(ends) == 0 || !e.Equal(ends[len(ends)-1]) {
				ends = append(ends, e)
			}
		}
	}
	var runs, bases []time.Duration
	for k := range min(len(starts), len(ends)) {
		runs = append(runs, ends[k].Sub(starts[k]))
		if k+1 < len(starts) {
			bases = append(bases, starts[k+1].Sub(ends[k])/time.Duration(1<<k))
		}
	}
	if len(runs) < 4 || len(bases) < 4 {
		t.Fatalf("runs %v, bases %v: the capture is too short", runs, bases)
	}
	return median(runs), median(bases)
}

// nginx-docker-runtime TC-50: A crash-looping container never reports a successful start
// Owner WI 3.2. Type: integration. Requirements: FR-8, ASM-7, A-33 (D-9).
func TestDockerStartCrashLoop(t *testing.T) {
	r := newHelperRig(t)
	r.f.setLogs(emergLines(t))
	r.f.setModel(fakeCrashLoop(capturedCrashLoop(t)))
	r.state = 3 * time.Second
	te := r.timed()

	h := r.run(actionStart, nil, nil)
	detail := h.failed(t, problem.OutcomeUnknown)
	ins := te.of("inspect")
	lastIns := ins[len(ins)-1]
	if lastIns.err != nil {
		t.Fatalf("the last inspect failed: %v", lastIns.err)
	}
	want := fmt.Sprintf("did not become running within 3s after start: it is starting (docker: %s)",
		rawRef(lastIns.inspect))
	if lastIns.inspect.State.Status != container.StateRestarting || !strings.Contains(detail, want) {
		t.Errorf("detail %q; want it to contain %q from the last inspect", detail, want)
	}
	if !strings.Contains(detail, "its last log lines:") || !strings.Contains(detail, "[emerg]") {
		t.Errorf("detail %q has no last log lines", detail)
	}
	sawRunning := false
	for _, c := range ins[1:] { // after the state read that preceded the start
		sawRunning = sawRunning || c.running()
	}
	if !sawRunning {
		t.Error("the fake was never seen running during the wait: the transient running was not exercised")
	}
}

// nginx-docker-runtime TC-51: Restart of a running container pretests by exec, then restarts
// Owner WI 3.2. Type: integration. Requirements: FR-8, FR-6.
func TestDockerRestartRunning(t *testing.T) {
	r := newHelperRig(t)
	r.f.start()
	_, oldPid, _ := fakeState(r.f)
	h := r.run(actionRestart, nil, nil)
	res := h.service(t)
	if !res.Changed || res.State != string(svcctl.Running) || res.MainPID == nil || *res.MainPID == oldPid {
		t.Errorf("result %+v (pid was %d); want changed, running, a new pid", res, oldPid)
	}
	if !strings.Contains(res.TestOutput, "test is successful") {
		t.Errorf("testOutput %q; want the exec's output", res.TestOutput)
	}
	g := stopRef(nil, r.state)
	var seq []string
	for _, c := range r.f.Calls() {
		switch {
		case c.Method == http.MethodGet && strings.HasPrefix(c.Path, "/containers/") && strings.HasSuffix(c.Path, "/json"):
			if len(seq) == 0 || seq[len(seq)-1] != "inspect" {
				seq = append(seq, "inspect")
			}
		case strings.HasSuffix(c.Path, "/exec"):
			seq = append(seq, "exec create")
		case strings.HasPrefix(c.Path, "/exec/") && strings.HasSuffix(c.Path, "/json"):
			if seq[len(seq)-1] != "exec inspect" {
				seq = append(seq, "exec inspect")
			}
		case strings.HasSuffix(c.Path, "/restart"):
			seq = append(seq, fmt.Sprintf("restart?t=%s", c.Query.Get("t")))
		case strings.HasPrefix(c.Path, "/exec/") && strings.HasSuffix(c.Path, "/start"):
		default:
			seq = append(seq, callLine(c))
		}
	}
	want := []string{"inspect", "exec create", "exec inspect", fmt.Sprintf("restart?t=%d", g), "inspect"}
	if !slices.Equal(seq, want) {
		t.Errorf("call order %q; want %q", seq, want)
	}
}

// nginx-docker-runtime TC-52: Restart of a stopped container behaves like start
// Owner WI 3.2. Type: integration. Requirements: FR-8, OQ-1.
func TestDockerRestartStopped(t *testing.T) {
	r := newHelperRig(t)
	r.f.start()
	r.f.stopFake()
	h := r.run(actionRestart, nil, nil)
	res := h.service(t)
	if res.TestOutput != "" || !res.Changed || res.State != string(svcctl.Running) {
		t.Errorf("result %+v; want changed, running and no test output", res)
	}
	if n := len(execCreates(t, r.f)); n != 0 {
		t.Errorf("%d exec creates; want none", n)
	}
	if !strings.Contains(h.log, skipLine) {
		t.Errorf("no pretest-skipped line in the log:\n%s", h.log)
	}
	if got, want := lifecyclePosts(r.f), []string{"POST /containers/" + r.f.ctr.id + "/start"}; !slices.Equal(got,
		want) {
		t.Errorf("mutating calls %q; want %q (start, not restart)", got, want)
	}
}

// nginx-docker-runtime TC-53: Stop converges to stopped; an already stopped container is unchanged
// Owner WI 3.2. Type: integration. Requirements: FR-8.
func TestDockerStop(t *testing.T) {
	t.Run("running", func(t *testing.T) {
		r := newHelperRig(t)
		r.f.start()
		res := r.run(actionStop, nil, nil).service(t)
		if !res.Changed || res.State != string(svcctl.Stopped) || res.MainPID != nil {
			t.Errorf("result %+v; want changed, stopped, no pid", res)
		}
		st := posts(r.f, "/stop")
		if len(st) != 1 || st[0].Query.Get("t") != fmt.Sprint(stopRef(nil, r.state)) {
			t.Errorf("stop calls %+v; want one with t=%d", st, stopRef(nil, r.state))
		}
	})
	t.Run("exited 0", func(t *testing.T) {
		r := newHelperRig(t)
		r.f.start()
		r.f.stopFake()
		res := r.run(actionStop, nil, nil).service(t)
		if res.Changed || res.State != string(svcctl.Stopped) || res.MainPID != nil {
			t.Errorf("result %+v; want unchanged and stopped", res)
		}
		if m := r.f.mutating(); len(m) != 0 {
			t.Errorf("mutating calls %v; want none", m)
		}
	})
	t.Run("exited 1", func(t *testing.T) {
		r := newHelperRig(t)
		r.f.setModel(fakeExitsOnStart(1, time.Millisecond, ""))
		r.f.start()
		time.Sleep(5 * time.Millisecond)
		res := r.run(actionStop, nil, nil).service(t)
		if res.Changed || res.State != string(svcctl.Failed) || res.MainPID != nil {
			t.Errorf("result %+v; want unchanged and failed", res)
		}
		// TC-53: an exited container is not stopped again, so no Engine call
		// mutates anything.
		if m := r.f.mutating(); len(m) != 0 {
			t.Errorf("mutating calls %v; want none", m)
		}
		if st, _, _ := fakeState(r.f); st != "exited" {
			t.Errorf("the container is %s; want still exited", st)
		}
	})
}

// nginx-docker-runtime TC-54: The test operation runs nginx -t inside a running container
// Owner WI 3.2. Type: integration. Requirements: FR-6, OQ-1.
func TestDockerTestOp(t *testing.T) {
	r := newHelperRig(t)
	r.f.start()
	for _, tc := range []struct {
		name  string
		site  string
		valid bool
	}{{"valid", validSite, true}, {"invalid", invalidSite, false}} {
		writeTree(t, r.inc, map[string]string{"a.conf": tc.site})
		h := r.run(actionTest, nil, nil)
		if h.res.Error != nil {
			t.Fatalf("%s: failed %s: %s", tc.name, h.res.Error.Slug, h.res.Error.Detail)
		}
		var res spec.TestResult
		if err := json.Unmarshal(h.res.Result, &res); err != nil {
			t.Fatal(err)
		}
		if res.Valid != tc.valid || res.Output == "" {
			t.Errorf("%s: result %+v; want valid %v with the output", tc.name, res, tc.valid)
		}
		if !tc.valid && !strings.Contains(res.Output, `unknown directive "INVALID"`) {
			t.Errorf("%s: output %q lacks nginx's error", tc.name, res.Output)
		}
		// The test ran by Engine exec, never through the host nginx binary,
		// so the host's pid-directory preparation (piddir.go) was not reached.
		if _, ok := h.built.nginx.(execTester); !ok {
			t.Errorf("%s: the env's tester is %T; want the exec tester", tc.name, h.built.nginx)
		}
	}
	if n := len(execCreates(t, r.f)); n != 2 {
		t.Errorf("%d exec creates; want 2", n)
	}
}

// nginx-docker-runtime TC-55: A healthy start is reported after two stable observations, and no
// sooner
// Owner WI 3.2. Type: integration. Requirements: FR-8, A-33.
func TestDockerConvergenceDebounce(t *testing.T) {
	r := newHelperRig(t)
	r.f.start()
	r.f.stopFake()
	r.state = 3 * time.Second
	te := r.timed()
	h := r.run(actionStart, nil, nil)
	h.service(t)
	stableCheck(t, te, h.ended)
	if took := h.ended.Sub(h.began); took >= r.state {
		t.Errorf("the start took %s; want below stateTimeout %s", took, r.state)
	}
}

// nginx-docker-runtime TC-56: The operation log records Engine calls and the exec argv, never site
// content
// Owner WI 3.2. Type: integration. Requirements: FR-15.
func TestDockerOperationLog(t *testing.T) {
	r := newHelperRig(t)
	marker := "nexus-secret-" + rand.Text()
	writeTree(t, r.inc, map[string]string{"a.conf": "server {\n    listen 8181;\n    # " + marker + "\n}\n"})
	r.f.start()
	restart := r.run(actionRestart, nil, nil)
	restart.service(t)
	test := r.run(actionTest, nil, nil)
	if test.res.Error != nil {
		t.Fatalf("test: %+v", test.res.Error)
	}
	g := stopRef(nil, r.state)
	for _, want := range []string{
		"docker: inspect nginx: " + shortID(r.f.ctr.id),
		"docker: exec create [" + DefaultNginx + " -t] user 0",
		"nginx -t exited 0",
		fmt.Sprintf("docker: restart (grace %ds; StopTimeout unset, cap %ds) nginx", g, int(0.75*r.state.Seconds())),
		": done",
	} {
		if !strings.Contains(restart.log, want) {
			t.Errorf("the restart's log lacks %q:\n%s", want, restart.log)
		}
	}
	if !strings.Contains(test.log, "docker: exec create ["+DefaultNginx+" -t] user 0") {
		t.Errorf("the test's log lacks the exec argv:\n%s", test.log)
	}
	for name, s := range map[string]string{"restart log": restart.log, "test log": test.log} {
		if strings.Contains(s, marker) {
			t.Errorf("the %s holds the site's content", name)
		}
	}
	in, err := json.Marshal(r.input(actionRestart))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(in, []byte(marker)) {
		t.Error("input.json holds the site's content")
	}
	for _, c := range r.f.Calls() {
		if bytes.Contains(c.Body, []byte(marker)) || strings.Contains(c.Query.Encode(), marker) {
			t.Errorf("the Engine call %s carries the site's content", callLine(c))
		}
	}

	// The audit records of the same two operations through a real ops server.
	df, _, _, _, tune := dockerOpsFixture(t, "server {\n    listen 8181;\n    # "+marker+"\n}\n")
	s := startOps(t, df, tune)
	tok, _, err := auth.Create(filepath.Dir(s.opsDir), auth.CreateRequest{Name: "writer",
		Scopes: []string{spec.ReadScope, spec.WriteScope}})
	if err != nil {
		t.Fatal(err)
	}
	s.token = tok
	testOp := s.wait(s.startTest().ID, 30*time.Second)
	code, b := s.do(http.MethodPost, "/providers/nginx/actions/restart", strings.NewReader("{}"))
	if code != http.StatusAccepted {
		t.Fatalf("POST actions/restart = %d %s, want 202", code, b)
	}
	var rop apitypes.Operation
	if err := json.Unmarshal(b, &rop); err != nil {
		t.Fatal(err)
	}
	restartOp := s.wait(rop.ID, 60*time.Second)
	if testOp.Status != apitypes.StatusSucceeded || restartOp.Status != apitypes.StatusSucceeded {
		t.Fatalf("test %s, restart %s; want both succeeded", testOp.Status, restartOp.Status)
	}
	n := 0
	for _, action := range []string{spec.Test.Op().ID, spec.Restart.Op().ID} {
		for _, rec := range s.auditRecords(action) {
			n++
			if j, err := json.Marshal(rec); err != nil || strings.Contains(string(j), marker) {
				t.Errorf("audit record %s (%v) holds the site's content", j, err)
			}
		}
	}
	if n == 0 {
		t.Error("no audit records were read")
	}
}

// auditShape is an audit record without what differs between two runs of
// the same request: its ID, time, token, peer, target and operation.
func auditShape(t *testing.T, r systemspec.AuditRecord) string {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"id", "time", "tokenId", "source", "operationId", "requestId"} {
		if _, ok := m[k]; ok {
			m[k] = "<" + k + ">"
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// laneRun submits test, then restart, through a real ops server over f,
// with the first test's nginx -t blocked on fifo, and returns each
// operation's audit records once both ended, and the ended restart.
func laneRun(t *testing.T, f *fixture, tune func(*config.NginxConfig), fifo string, blocked func() bool,
	restarts func() int) (testRecs, restartRecs []systemspec.AuditRecord, restartOp apitypes.Operation) {
	t.Helper()
	s := startOps(t, f, tune)
	tok, _, err := auth.Create(filepath.Dir(s.opsDir), auth.CreateRequest{Name: "writer",
		Scopes: []string{spec.ReadScope, spec.WriteScope}})
	if err != nil {
		t.Fatal(err)
	}
	s.token = tok
	first := s.startTest()
	s.waitStatus(first.ID, apitypes.StatusRunning, 30*time.Second)
	deadline := time.Now().Add(30 * time.Second)
	for !blocked() {
		if time.Now().After(deadline) {
			t.Fatal("the first nginx -t never blocked")
		}
		time.Sleep(20 * time.Millisecond)
	}
	code, b := s.do(http.MethodPost, "/providers/nginx/actions/restart", strings.NewReader("{}"))
	if code != http.StatusAccepted {
		t.Fatalf("POST actions/restart = %d %s, want 202", code, b)
	}
	var second apitypes.Operation
	if err := json.Unmarshal(b, &second); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // Room for a lane that wrongly let it run
	if st := s.get(second.ID).Status; st != apitypes.StatusQueued {
		t.Errorf("restart is %s while the test runs; want Queued", st)
	}
	if n := restarts(); n != 0 {
		t.Errorf("%d restarts before the first test ended; want none", n)
	}
	releaseFifo(t, fifo)
	if r := testResultOf(t, s.wait(first.ID, 30*time.Second)); !r.Valid {
		t.Errorf("the test: %+v; want valid", r)
	}
	restartOp = s.wait(second.ID, 60*time.Second)
	return s.auditRecords(spec.Test.Op().ID), s.auditRecords(spec.Restart.Op().ID), restartOp
}

// dockerOpsFixture is a docker-mode provider over a fake Engine whose exec
// hook runs fakenginx, with one site holding site. tune puts a config in
// docker mode, for startOps.
func dockerOpsFixture(t *testing.T, site string) (df *fixture, fe *fakeEngine, bin string, c fakeConfig,
	tune func(*config.NginxConfig)) {
	t.Helper()
	fe = newFakeEngine(t)
	root := t.TempDir()
	inc := filepath.Join(root, "conf.d")
	emptyDir(t, inc)
	writeTree(t, inc, map[string]string{"a.conf": site})
	bin = filepath.Join(root, "nginx")
	c = fakeDirs(t, root, inc)
	installFakeNginx(t, bin, c)
	fe.useFakeNginx(bin)
	fe.start()
	plat := ubuntu
	df = &fixture{dir: inc, nginx: bin}
	df.p = New(Options{Host: "h1", Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Platform: &plat,
		Detach: detachAvailable, Nginx: bin, Preflight: enabledStatus, DockerSocket: func() string { return fe.socket }})
	tune = func(c *config.NginxConfig) {
		c.Runtime = config.NginxRuntimeDocker
		c.Container = config.NginxContainerConfig{Name: "nginx", IncludeDir: "/etc/nginx/conf.d", Nginx: DefaultNginx}
	}
	if err := df.p.Configure(func(into any) error {
		if err := df.decode(into); err != nil {
			return err
		}
		tune(into.(*config.NginxConfig))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return df, fe, bin, c, tune
}

// nginx-docker-runtime TC-57: Docker operations share the nginx lane and are audited as host
// operations are
// Owner WI 3.2. Type: integration. Requirements: FR-15.
func TestDockerOneLaneAndAudit(t *testing.T) {
	block := func(t *testing.T, bin string, c fakeConfig) string {
		fifo := filepath.Join(t.TempDir(), "block.fifo")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
		c.Controls = map[string]any{"blockFifo": fifo, "blockCount": 1}
		writeSidecar(t, bin, c)
		return fifo
	}
	blockedOn := func(bin string) func() bool {
		return func() bool { _, err := os.Stat(bin + ".json.blockcount"); return err == nil }
	}

	// Docker mode: the container's nginx is fakenginx, run by the fake's
	// exec hook, and the helper is the real nexusd nginx-op.
	df, fe, bin, c, tune := dockerOpsFixture(t, "server {}\n")
	fifo := block(t, bin, c)
	restarts := func() int { return len(posts(fe, "/restart")) }
	dTest, dRestart, op := laneRun(t, df, tune, fifo, blockedOn(bin), restarts)
	if op.Status != apitypes.StatusSucceeded {
		t.Errorf("the docker restart: %s %+v", op.Status, op.Error)
	}
	if n := len(execCreates(t, fe)); n != 2 {
		t.Errorf("%d exec creates; want 2: the test's and the restart's pretest", n)
	}
	if n := restarts(); n != 1 {
		t.Errorf("%d restarts; want 1", n)
	}

	// Host mode, the same requests: the shape every docker record must have.
	// The host helper runs the real init system's tool, which this machine
	// may not have, so the restart's last record (its outcome) is compared
	// for its fields only.
	hf, hc := helperFixture(t, false)
	writeTree(t, hf.dir, map[string]string{"a.conf": "server {}\n"})
	hfifo := block(t, hf.nginx, hc)
	hTest, hRestart, _ := laneRun(t, hf, nil, hfifo, blockedOn(hf.nginx), func() int { return 0 })
	if n := len(dRestart); n > 0 && n == len(hRestart) {
		dRestart[n-1].Outcome, dRestart[n-1].Problem = "<terminal>", ""
		hRestart[n-1].Outcome, hRestart[n-1].Problem = "<terminal>", ""
	}

	for _, tc := range []struct {
		name         string
		docker, host []systemspec.AuditRecord
	}{{"test", dTest, hTest}, {"restart", dRestart, hRestart}} {
		if len(tc.docker) == 0 || len(tc.docker) != len(tc.host) {
			t.Errorf("%s: %d docker audit records, %d host; want the same, at least one", tc.name, len(tc.docker),
				len(tc.host))
			continue
		}
		for i := range tc.docker {
			d, h := auditShape(t, tc.docker[i]), auditShape(t, tc.host[i])
			if d != h {
				t.Errorf("%s record %d:\n docker %s\n host   %s", tc.name, i, d, h)
			}
			if strings.Contains(d, dockerActionPrefix) {
				t.Errorf("%s record %d carries %q: %s", tc.name, i, dockerActionPrefix, d)
			}
		}
	}
}

// nginx-docker-runtime TC-60: Phase gates refuse unshipped docker features with nothing changed
// Owner WI 3.2. Type: integration. Requirements: FR-12. The reload rows
// (steps 1 to 3) were retired by WI 4.2, which ships reload, the toggles and
// enabled-site writes in docker mode, and the shadow rows (step 4) by WI
// 5.3, which ships the docker shadow test: no gate refuses any more. Step 5,
// the idempotent control, stays.
func TestDockerPhaseGates(t *testing.T) {
	r := newHelperRig(t)
	setIncludeDirUID(t, uint32(os.Getuid()))
	setManagedUID(t, uint32(os.Getuid()))
	r.f.start()
	before := treeHashes(t, r.inc)
	for _, feature := range []string{"reload", "shadow"} {
		if msg := dockerUnsupported(feature); msg != "" {
			t.Errorf("the %s gate still refuses: %q", feature, msg)
		}
	}
	t.Run("5 enable enabled", func(t *testing.T) {
		h := r.run(actionEnable, func(in *helperInput) { in.Name = "a" }, nil)
		if h.res.Error != nil {
			t.Fatalf("failed %+v", h.res.Error)
		}
		var res spec.SiteToggleResult
		if err := json.Unmarshal(h.res.Result, &res); err != nil {
			t.Fatal(err)
		}
		if res.Changed {
			t.Errorf("result %+v; want unchanged", res)
		}
		if after := treeHashes(t, r.inc); !maps.Equal(after, before) {
			t.Errorf("includeDir changed: %v, was %v", after, before)
		}
	})
}

// nginx-docker-runtime TC-E5: Restart of a crash-looping container never takes the success path
// Owner WI 3.2. Type: integration. Requirements: FR-8, OQ-1, A-33.
func TestDockerRestartCrashLoop(t *testing.T) {
	runFor, backoff := capturedCrashLoop(t)
	// The fake's clock is held still, so the state the restart reads is
	// the one the test chose: restarting (step 1) or running (step 2).
	for _, tc := range []struct {
		name string
		at   time.Duration
	}{{"restarting", runFor + backoff/2}, {"running", runFor / 2}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newHelperRig(t)
			writeTree(t, r.inc, map[string]string{"a.conf": invalidSite})
			r.f.setLogs(emergLines(t))
			t0 := time.Now()
			var mu sync.Mutex
			now := t0
			r.f.setClock(func() time.Time { mu.Lock(); defer mu.Unlock(); return now })
			r.f.setModel(fakeCrashLoop(runFor, backoff))
			r.f.start()
			mu.Lock()
			now = t0.Add(tc.at)
			mu.Unlock()
			r.state = time.Second
			h := r.run(actionRestart, nil, nil)
			if h.res.Error == nil {
				t.Fatalf("restart succeeded: %s", h.res.Result)
			}
			switch tc.name {
			case "restarting":
				// The start path: no pretest, the start answered as the capture
				// does (304), and the wait never sees a stable running.
				if n := len(execCreates(t, r.f)); n != 0 {
					t.Errorf("%d exec creates; want none", n)
				}
				if p := lifecyclePosts(r.f); len(p) != 1 || !strings.HasSuffix(p[0], "/start") {
					t.Errorf("mutating calls %q; want one start", p)
				}
				d := h.failed(t, problem.OutcomeUnknown)
				if !strings.Contains(d, "it is starting (docker: restarting") || !strings.Contains(d,
					"its last log lines:") {
					t.Errorf("detail %q; want the restarting state and the log lines", d)
				}
			case "running":
				if n := len(execCreates(t, r.f)); n != 1 {
					t.Errorf("%d exec creates; want the pretest's one", n)
				}
				if p := lifecyclePosts(r.f); len(p) != 0 {
					t.Errorf("mutating calls %q; want no restart", p)
				}
				if s := h.res.Error.Slug; s != problem.NginxConfigInvalid && s != problem.DependencyUnavailable {
					t.Errorf("failed %s: %s; want nginx-config-invalid, or a pretest that could not run", s,
						h.res.Error.Detail)
				}
			}
		})
	}
}

// nginx-docker-runtime TC-E8: Every non-running state is not running for the test operation
// Owner WI 3.2. Type: integration. Requirements: OQ-1, FR-6.
func TestDockerTestOpNotRunningStates(t *testing.T) {
	for _, tc := range []struct {
		name  string
		set   func(f *fakeEngine)
		state svcctl.State
	}{
		{"created", func(*fakeEngine) {}, svcctl.Stopped},
		{"exited 1", func(f *fakeEngine) {
			f.start()
			f.fakeEdit(func(c *fakeCtr) { c.status, c.exitCode, c.pid = "exited", 1, 0 })
		}, svcctl.Failed},
		{"restarting", func(f *fakeEngine) { f.start(); f.setStatus("restarting") }, svcctl.Starting},
		{"paused", func(f *fakeEngine) { f.start(); f.pause() }, svcctl.Unknown},
		{"removing", func(f *fakeEngine) { f.start(); f.setStatus("removing") }, svcctl.Stopping},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newHelperRig(t)
			tc.set(r.f)
			h := r.run(actionTest, nil, nil)
			d := h.failed(t, problem.NginxNotRunning)
			var st string
			if err := json.Unmarshal(h.res.Error.Ext["state"], &st); err != nil || st != string(tc.state) {
				t.Errorf("state %s (%v); want %s", h.res.Error.Ext["state"], err, tc.state)
			}
			if want := fmt.Sprintf("nginx's container nginx is %s: ", tc.state); !strings.HasPrefix(d, want) {
				t.Errorf("detail %q; want it to start %q", d, want)
			}
			if n := len(execCreates(t, r.f)); n != 0 {
				t.Errorf("%d exec creates; want none", n)
			}
		})
	}
}

// nginx-docker-runtime TC-E10: Logs of a TTY container are not demuxed
// Owner WI 3.2. Type: integration. Requirements: FR-8, A-12.
func TestDockerStartFailureLogsTTY(t *testing.T) {
	r := newHelperRig(t)
	lines := []fakeLogLine{{1, "2026/12/01 15:47:14 [notice] 1#1: a tty line\n"},
		{1, "nginx: [emerg] unknown directive \"INVALID\" in /etc/nginx/conf.d/x.conf:1\n"}}
	r.f.setLogs(lines)
	r.f.fakeEdit(func(c *fakeCtr) { c.tty = true })
	r.f.setModel(fakeExitsOnStart(1, 50*time.Millisecond, ""))
	h := r.run(actionStart, nil, nil)
	d := h.failed(t, problem.DependencyUnavailable)
	raw := lines[0].text + strings.TrimSuffix(lines[1].text, "\n")
	if !strings.HasSuffix(d, "; its last log lines:\n"+raw) {
		t.Errorf("detail %q; want it to end with the raw lines %q", d, raw)
	}
	for _, hdr := range []string{"\x01\x00\x00\x00", "\x02\x00\x00\x00"} {
		if strings.Contains(d, hdr) || strings.Contains(h.log, hdr) {
			t.Errorf("a stdcopy header %q is in the detail or the log", hdr)
		}
	}
}

// nginx-docker-runtime TC-ERR16: Restart of a running container with an invalid configuration
// changes nothing
// Owner WI 3.2. Type: integration. Requirements: FR-8, FR-6.
func TestDockerRestartInvalidRefused(t *testing.T) {
	r := newHelperRig(t)
	writeTree(t, r.inc, map[string]string{"a.conf": invalidSite})
	r.f.start()
	_, pid, started := fakeState(r.f)
	h := r.run(actionRestart, nil, nil)
	h.failed(t, problem.NginxConfigInvalid)
	var out string
	if err := json.Unmarshal(h.res.Error.Ext["testOutput"], &out); err != nil ||
		!strings.Contains(out, `unknown directive "INVALID"`) {
		t.Errorf("testOutput %q (%v); want the exec's output", out, err)
	}
	if p := lifecyclePosts(r.f); len(p) != 0 {
		t.Errorf("mutating calls %q; want none", p)
	}
	if _, p2, s2 := fakeState(r.f); p2 != pid || !s2.Equal(started) {
		t.Errorf("pid %d started %v; want unchanged %d %v", p2, s2, pid, started)
	}
}

// nginx-docker-runtime TC-ERR17: The test operation on a stopped container is nginx-not-running
// Owner WI 3.2. Type: integration. Requirements: OQ-1, A-20.
func TestDockerTestOpStopped(t *testing.T) {
	r := newHelperRig(t)
	r.f.start()
	r.f.stopFake()
	before := treeHashes(t, r.inc)
	h := r.run(actionTest, nil, nil)
	d := h.failed(t, problem.NginxNotRunning)
	const want = "nginx's container nginx is stopped: with runtime: docker nginx -t runs inside the running " +
		"container; start nginx first; nothing was tested"
	if d != want {
		t.Errorf("detail %q; want %q", d, want)
	}
	var st string
	if err := json.Unmarshal(h.res.Error.Ext["state"], &st); err != nil || st != "stopped" {
		t.Errorf("state %s; want stopped", h.res.Error.Ext["state"])
	}
	if n := len(execCreates(t, r.f)); n != 0 {
		t.Errorf("%d exec creates; want none", n)
	}
	if after := treeHashes(t, r.inc); !maps.Equal(after, before) {
		t.Errorf("includeDir changed")
	}
}

// nginx-docker-runtime TC-ERR18: A container replaced during convergence ends outcome-unknown at
// once, naming both IDs
// Owner WI 3.2. Type: integration. Requirements: FR-5, ASM-5.
func TestDockerReplacedMidConvergence(t *testing.T) {
	r := newHelperRig(t)
	r.f.start()
	r.f.stopFake()
	r.state = 5 * time.Second
	old := r.f.ctr.id
	te := r.timed()
	var replacedAt time.Time
	// Inspect 1 is the state read before the start; the second inspect
	// after the start is inspect 3.
	te.beforeInspect = func(n int) {
		if n == 3 {
			r.f.replace()
			replacedAt = time.Now()
		}
	}
	h := r.run(actionStart, nil, nil)
	d := h.failed(t, problem.OutcomeUnknown)
	nu := r.f.ctr.id
	if !strings.Contains(d, shortID(old)) || !strings.Contains(d, shortID(nu)) || old == nu {
		t.Errorf("detail %q; want both %s and %s", d, shortID(old), shortID(nu))
	}
	if replacedAt.IsZero() || h.ended.Sub(replacedAt) > time.Second {
		t.Errorf("ended %s after the replacement; want within 1s", h.ended.Sub(replacedAt))
	}
	byName := 0
	for _, c := range r.f.Calls() {
		switch {
		case strings.Contains(c.Path, nu):
			t.Errorf("a call on the new container's ID: %s", callLine(c))
		case c.Path == "/containers/nginx/json":
			byName++
		}
	}
	// The pin read and the one follow-up by name.
	if byName != 2 {
		t.Errorf("%d inspects by name; want the pin's and the one follow-up", byName)
	}
}

// nginx-docker-runtime TC-ERR19: A hung Engine in a helper operation is bounded and reported as
// did-not-complete
// Owner WI 3.2. Type: integration. Requirements: NFR-2, A-26.
func TestDockerHelperHungEngine(t *testing.T) {
	t.Run("A inspect", func(t *testing.T) {
		r := newHelperRig(t)
		r.f.start()
		r.f.stopFake()
		r.f.hangPath("/json")
		r.state = 500 * time.Millisecond
		before := treeHashes(t, r.inc)
		h := r.run(actionStart, nil, nil)
		d := h.failed(t, problem.DependencyUnavailable)
		for _, want := range []string{"did not complete", "nothing was changed"} {
			if !strings.Contains(d, want) {
				t.Errorf("detail %q; want %q", d, want)
			}
		}
		if took := h.ended.Sub(h.began); took > r.state+boundSlack {
			t.Errorf("took %s; want at most %s", took, r.state+boundSlack)
		}
		if p := lifecyclePosts(r.f); len(p) != 0 {
			t.Errorf("mutating calls %q; want none", p)
		}
		if after := treeHashes(t, r.inc); !maps.Equal(after, before) {
			t.Error("includeDir changed")
		}
	})
	t.Run("B exec start", func(t *testing.T) {
		r := newHelperRig(t)
		r.f.start()
		r.f.hangPath("/start")
		r.test = 500 * time.Millisecond
		h := r.run(actionTest, nil, nil)
		d := h.failed(t, problem.DependencyUnavailable)
		if !strings.Contains(d, "nginx -t did not finish within 500ms") {
			t.Errorf("detail %q; want could not run within the bound", d)
		}
		if took := h.ended.Sub(h.began); took > r.test+execPIDTimeout+boundSlack {
			t.Errorf("took %s; want at most %s", took, r.test+execPIDTimeout+boundSlack)
		}
	})
}

// nginx-docker-runtime TC-110: A start whose connection drops after the effect waits for the state,
// as a tool that died after it started
// Owner WI 3.2. Type: integration. Requirements: FR-4, FR-8 (F6, A-39).
func TestDockerStartDroppedAfterEffect(t *testing.T) {
	for _, tc := range []struct{ action, path string }{{actionStart, "/start"}, {actionRestart, "/restart"}} {
		t.Run(tc.action, func(t *testing.T) {
			r := newHelperRig(t)
			r.f.start()
			if tc.action == actionStart {
				r.f.stopFake()
			}
			r.f.dropAfterEffect(tc.path)
			h := r.run(tc.action, nil, nil)
			res := h.service(t)
			if !res.Changed || res.State != string(svcctl.Running) {
				t.Errorf("result %+v; want changed and running", res)
			}
			for _, s := range []string{"did not complete", "nothing was changed"} {
				if strings.Contains(string(h.res.Result), s) {
					t.Errorf("result says %q", s)
				}
			}
			if !strings.Contains(h.log, "failed after it started: ") || !strings.Contains(h.log,
				"; waiting for the state") {
				t.Errorf("the log lacks converge's failed-after-it-started line:\n%s", h.log)
			}
			if !strings.Contains(h.log, "docker "+tc.action+" ended without an exit status") {
				t.Errorf("the log lacks the recorded exit status -1 (noExitStatus):\n%s", h.log)
			}
			if p := lifecyclePosts(r.f); len(p) != 1 || !strings.HasSuffix(p[0], tc.path) {
				t.Errorf("mutating calls %q; want exactly one %s", p, tc.path)
			}
		})
	}
}

// nginx-docker-runtime TC-111: Each inspect in the docker convergence wait ends by the wait's own
// deadline
// Owner WI 3.2. Type: integration. Requirements: NFR-2, A-26 (F10).
func TestDockerAwaitStateBoundedBySlowInspect(t *testing.T) {
	r := newHelperRig(t)
	runFor, backoff := capturedCrashLoop(t)
	r.f.setModel(fakeCrashLoop(runFor, backoff))
	r.state = 2 * time.Second
	r.f.delay("/json", time.Duration(0.9*float64(r.state)))
	te := r.timed()
	h := r.run(actionStart, nil, nil)
	d := h.failed(t, problem.OutcomeUnknown)
	if !strings.Contains(d, "did not become running within 2s after start: ") {
		t.Errorf("detail %q; want the bound's outcome-unknown", d)
	}
	starts := te.of("start")
	if len(starts) != 1 {
		t.Fatalf("%d starts; want 1", len(starts))
	}
	if took := h.ended.Sub(starts[0].sent); took > r.state+statePoll+boundSlack {
		t.Errorf("%s from the start to the result; want at most %s", took, r.state+statePoll+boundSlack)
	}
	for _, c := range te.of("inspect") {
		if c.sent.Before(starts[0].answered) {
			continue
		}
		if c.deadline.IsZero() || !c.sent.Before(c.deadline) || c.answered.After(c.deadline.Add(500*time.Millisecond)) {
			t.Errorf("an inspect in the wait sent %v, answered %v, deadline %v: not bounded by the wait",
				c.sent, c.answered, c.deadline)
		}
		if c.deadline.After(starts[0].answered.Add(r.state + 500*time.Millisecond)) {
			t.Errorf("an inspect's deadline %s after the start; want the wait's, at most %s",
				c.deadline.Sub(starts[0].answered), r.state)
		}
	}
	if err := h.ctx.Err(); err != nil || strings.Contains(d, "the helper was stopped") {
		t.Errorf("the operation's context ended (%v) or the stopped branch was taken: %q", err, d)
	}
}

// nginx-docker-runtime TC-112: A start of a dead container fails with the Engine's words and
// nothing changed
// Owner WI 3.2. Type: integration. Requirements: FR-8, FR-4 (F3, A-38).
func TestDockerStartDeadRefused(t *testing.T) {
	r := newHelperRig(t)
	r.f.start()
	r.f.setStatus("dead")
	h := r.run(actionStart, nil, nil)
	d := h.failed(t, problem.DependencyUnavailable)
	if p := posts(r.f, "/start"); len(p) != 1 {
		t.Errorf("%d starts; want 1", len(p))
	}
	// The detail is the existing converge format for the Engine's error,
	// which a reference call of the same start gives.
	_, err := mobyClient(t, r.f.socket).ContainerStart(context.Background(), r.f.ctr.id, client.ContainerStartOptions{})
	want := fmt.Sprintf("%s of %s through %s did not complete: %v", svcctl.Start, "nginx", dockerInit, err)
	if d != want || !strings.Contains(d, fixtureMessage(t, "start-dead.json")) {
		t.Errorf("detail %q; want %q, holding start-dead.json's message", d, want)
	}
	if n := len(execCreates(t, r.f)); n != 0 {
		t.Errorf("%d exec creates; want none", n)
	}
	if st, _, _ := fakeState(r.f); st != "dead" {
		t.Errorf("the container is %s; want still dead", st)
	}
}

// nginx-docker-runtime TC-132: A healthy start with stateTimeout 500 ms ends outcome-unknown,
// running but not yet stable
// Owner WI 3.2. Type: integration. Requirements: FR-8, A-33, NFR-2.
func TestDockerStartShortTimeoutNotYetStable(t *testing.T) {
	r := newHelperRig(t)
	r.state = 500 * time.Millisecond
	te := r.timed()
	h := r.run(actionStart, nil, nil)
	d := h.failed(t, problem.OutcomeUnknown)
	ins := te.of("inspect")
	last := ins[len(ins)-1]
	if !last.running() {
		t.Fatalf("the last inspect is not running: %+v", last.inspect.State)
	}
	want := fmt.Sprintf("it is running but not yet stable for 1s (docker: %s)", rawRef(last.inspect))
	if !strings.Contains(d, want) {
		t.Errorf("detail %q; want %q", d, want)
	}
	if p := lifecyclePosts(r.f); len(p) != 1 || !strings.HasSuffix(p[0], "/start") {
		t.Errorf("mutating calls %q; want one start", p)
	}
	if st, _, _ := fakeState(r.f); st != "running" {
		t.Errorf("the container is %s; want still running", st)
	}
	starts := te.of("start")
	if took := h.ended.Sub(starts[0].sent); took > r.state+statePoll+boundSlack {
		t.Errorf("%s from the start to the result; want at most %s", took, r.state+statePoll+boundSlack)
	}
}

// nginx-docker-runtime TC-85: Shadow-tester selection: docker on Linux, refusal elsewhere, the host
// path unchanged
// Owner WI 5.3. Type: unit. Requirements: FR-11, FR-12, NFR-1.
//
// Step 3's docker whatIf reaches the tester runAction chose: on Linux the
// docker shadow, whose sandwich opens the namespaces of the PID the fake
// Engine reports (a sleep child of the test) and starts the default
// shadowExe, /proc/self/exe, which is the test binary's stand-in (TestMain):
// its could-not-run "captured" is the docker child's status. Elsewhere the
// refusal "shadow tests need Linux".
func TestDockerShadowSelection(t *testing.T) {
	// Step 4.
	var _ func(string, helperInput, io.Writer) ShadowTester = newShadowTester

	r := newHelperRig(t)
	setIncludeDirUID(t, uint32(os.Getuid()))
	setManagedUID(t, uint32(os.Getuid()))
	r.f.start()
	sleep := exec.Command("sleep", "30")
	if err := sleep.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sleep.Process.Kill() // ended here
		_ = sleep.Wait()
	})
	r.f.setInspectEdit(func(m map[string]any) {
		editInspectState(m, func(st *container.State) { st.Pid = sleep.Process.Pid })
		m["AppArmorProfile"], m["ProcessLabel"] = "", ""
	})
	in := r.input(actionAdd)
	e, err := newDockerEnv(in, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer e.docker.close()
	hostIn := in
	hostIn.Runtime, hostIn.Container, hostIn.DockerSocket = "", nil, ""

	// Steps 1 and 2.
	docker := fmt.Sprintf("%T", newDockerShadowTester(t.TempDir(), in, io.Discard, e.docker))
	host := fmt.Sprintf("%T", newShadowTester(t.TempDir(), hostIn, io.Discard))
	wantDocker, wantHost := "nginx.noShadow", "nginx.noShadow"
	if runtime.GOOS == "linux" {
		wantDocker, wantHost = "nginx.dockerShadow", "nginx.shadowBin"
	}
	if docker != wantDocker || host != wantHost {
		t.Errorf("newDockerShadowTester gave %s, newShadowTester %s; want %s and %s", docker, host, wantDocker, wantHost)
	}

	// Step 3.
	before := treeHashes(t, r.inc)
	enabled := true
	h := r.run(actionAdd, func(in *helperInput) { in.Name, in.Create, in.Enabled, in.WhatIf = "c", true, &enabled, true },
		[]byte(validSite))
	want := "the shadow test could not run: captured; nothing was changed"
	if runtime.GOOS != "linux" {
		want = "shadow tests need Linux: they run nginx -t in a private mount namespace; nothing was changed"
	}
	if d := h.failed(t, problem.DependencyUnavailable); d != want {
		t.Errorf("the docker whatIf: %q; want %q", d, want)
	}
	if after := treeHashes(t, r.inc); !maps.Equal(after, before) {
		t.Errorf("includeDir changed: %v, was %v", after, before)
	}

	// The host line of runAction is the base's, unchanged.
	const hostLine = "e.shadow = newShadowTester(dir, in, stdout)"
	src, err := os.ReadFile("helper.go")
	if err != nil {
		logUnlessRequired(t, requireSourcesEnv, "the package source is not beside the test binary, so the host "+
			"line of runAction is not checked: %v", err)
		return
	}
	if !strings.Contains(string(src), "\t\t\t"+hostLine+"\n") {
		t.Errorf("helper.go has no line %q", hostLine)
	}
	base, err := exec.Command("git", "show", "7484c04a14c857115a306e81d3ba3e1fd8ef489d:internal/providers/nginx/helper.go").Output()
	if err != nil {
		logUnlessRequired(t, requireGitBaseEnv, "the base helper.go is unavailable (%v): the base comparison is not made", err)
	} else if !strings.Contains(string(base), hostLine+"\n") {
		t.Errorf("the base helper.go has no line %q", hostLine)
	}
}

// nginx-docker-runtime TC-ERR37: With the container stopped, whatIf is nginx-not-running and
// disabled-site writes refuse
// Owner WI 5.3. Type: integration. Requirements: OQ-1, FR-11, A-20.
//
// "No shadow child is started": shadowTest logs its start before it calls
// the tester, and the log has no such line.
func TestDockerShadowRefusedWhileStopped(t *testing.T) {
	r := newHelperRig(t)
	setIncludeDirUID(t, uint32(os.Getuid()))
	setManagedUID(t, uint32(os.Getuid()))
	writeTree(t, r.inc, map[string]string{"b.conf.disabled": validSite})
	r.f.start()
	r.f.stopFake()
	if st, _, _ := fakeState(r.f); st != "exited" {
		t.Fatalf("the fake is %s; want exited", st)
	}
	before := treeHashes(t, r.inc)
	enabled := true
	sum := sha256.Sum256([]byte(validSite))

	h := r.run(actionAdd, func(in *helperInput) { in.Name, in.Create, in.Enabled, in.WhatIf = "c", true, &enabled, true },
		[]byte(validSite))
	h.failed(t, problem.NginxNotRunning)
	if st := string(h.res.Error.Ext["state"]); st != `"stopped"` {
		t.Errorf("whatIf: state %s; want stopped", st)
	}
	u := r.run(actionUpdate, func(in *helperInput) { in.Name, in.IfMatch = "b", hex.EncodeToString(sum[:]) },
		[]byte(validSite+"# b\n"))
	const oq1 = "nginx's container nginx is stopped: with runtime: docker a change is tested inside the running " +
		"container, so it is not made while the container is stopped; start nginx first; nothing was changed"
	if d := u.failed(t, problem.DependencyUnavailable); d != oq1 {
		t.Errorf("update of the disabled site: %q; want %q", d, oq1)
	}
	for _, run := range []helperRun{h, u} {
		if strings.Contains(run.log, "shadow test with the candidate") {
			t.Errorf("a shadow test was started:\n%s", run.log)
		}
	}
	if after := treeHashes(t, r.inc); !maps.Equal(after, before) {
		t.Errorf("includeDir changed: %v, was %v", after, before)
	}
	if m := lifecyclePosts(r.f); len(m) != 0 {
		t.Errorf("mutating calls %q; want none", m)
	}
}
