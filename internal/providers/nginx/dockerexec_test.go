// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Tests of planning/nginx-docker-runtime/test-cases.md TC-30 to TC-36,
// TC-109, TC-E3, TC-E4 and TC-ERR11 to TC-ERR13 (WI 2.3): nginx -t and
// nginx -v by Engine exec, against the fake Engine of WI 2.1 driven through
// the real moby client, and the Linux pidfd kill against real processes.
// TC-119's source parse helpers are here too; its test is in
// dockerspike_test.go.

package nginx

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/mauktik/nexus/internal/svcctl"
)

// recEngine is the runtime's engineAPI with its exec calls recorded on the
// client side (when the stream was closed, when each ExecInspect was sent),
// and with the exec answers the fake has no hook for injected at this seam:
// an exec start that is not upgraded, an ExecInspect error, and a stream
// that ends mid-frame. Every other call reaches the fake unchanged.
type recEngine struct {
	engineAPI

	mu       sync.Mutex
	events   []recEvent
	inspects int

	attachErr  error             // ExecAttach fails with this, starting nothing
	inspectErr func(n int) error // the n-th ExecInspect (from 1) is sent, then fails with this when non-nil
	cutFrame   bool              // the stream's reader ends after 12 bytes: a header and part of a frame
}

type recEvent struct {
	what string // "attach", "close" or "inspect"
	at   time.Time
}

func (r *recEngine) note(what string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, recEvent{what, time.Now()})
}

func (r *recEngine) Events() []recEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

func (r *recEngine) at(what string) []time.Time {
	var ts []time.Time
	for _, e := range r.Events() {
		if e.what == what {
			ts = append(ts, e.at)
		}
	}
	return ts
}

func (r *recEngine) ExecAttach(ctx context.Context, id string, o client.ExecAttachOptions) (client.ExecAttachResult,
	error) {
	r.note("attach")
	if r.attachErr != nil {
		return client.ExecAttachResult{}, r.attachErr
	}
	res, err := r.engineAPI.ExecAttach(ctx, id, o)
	if err != nil {
		return res, err
	}
	res.Conn = &recConn{Conn: res.Conn, r: r}
	if r.cutFrame {
		res.Reader = bufio.NewReader(io.LimitReader(res.Reader, 12))
	}
	return res, nil
}

func (r *recEngine) ExecInspect(ctx context.Context, id string, o client.ExecInspectOptions) (client.ExecInspectResult,
	error) {
	r.mu.Lock()
	r.inspects++
	n, fail := r.inspects, r.inspectErr
	r.mu.Unlock()
	r.note("inspect")
	res, err := r.engineAPI.ExecInspect(ctx, id, o)
	if fail != nil {
		if ferr := fail(n); ferr != nil {
			return client.ExecInspectResult{}, ferr
		}
	}
	return res, err
}

// recConn records the first close of the hijacked connection.
type recConn struct {
	net.Conn
	r    *recEngine
	once sync.Once
}

func (c *recConn) Close() error {
	c.once.Do(func() { c.r.note("close") })
	return c.Conn.Close()
}

// execRig is an execTester of the fake's container, pinned by a first
// inspect, so the target holds the last inspect the exec reads.
type execRig struct {
	f   *fakeEngine
	rec *recEngine
	x   execTester
	log *bytes.Buffer
}

func newExecRig(t *testing.T, f *fakeEngine, testTimeout time.Duration) *execRig {
	t.Helper()
	tg := testTarget(t, f, "nginx", true, 30*time.Second, nil)
	rec := &recEngine{engineAPI: tg.eng}
	tg.eng = rec
	if _, err := tg.Inspect(context.Background()); err != nil {
		t.Fatal(err)
	}
	log := &bytes.Buffer{}
	return &execRig{f: f, rec: rec, log: log,
		x: execTester{t: tg, nginx: DefaultNginx, testTimeout: testTimeout, log: log}}
}

// containerInspects counts the fake's container inspects.
func containerInspects(f *fakeEngine) int {
	n := 0
	for _, c := range f.Calls() {
		if c.Method == http.MethodGet && strings.HasPrefix(c.Path, "/containers/") && strings.HasSuffix(c.Path, "/json") {
			n++
		}
	}
	return n
}

// execCreates is the fake's recorded exec creates, decoded.
func execCreates(t *testing.T, f *fakeEngine) []container.ExecCreateRequest {
	t.Helper()
	var reqs []container.ExecCreateRequest
	for _, c := range f.Calls() {
		if c.Method == http.MethodPost && strings.HasSuffix(c.Path, "/exec") {
			var r container.ExecCreateRequest
			if err := json.Unmarshal(c.Body, &r); err != nil {
				t.Fatal(err)
			}
			reqs = append(reqs, r)
		}
	}
	return reqs
}

func execInspectCalls(f *fakeEngine) int {
	n := 0
	for _, c := range f.Calls() {
		if c.Method == http.MethodGet && strings.HasPrefix(c.Path, "/exec/") {
			n++
		}
	}
	return n
}

// drainStreams waits up to 1 s for the fake's open exec streams to reach
// zero (a stream counts as closed when the fake reads EOF on it).
func drainStreams(t *testing.T, f *fakeEngine) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		e, _ := f.OpenStreams()
		if e == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("%d exec streams still open after 1s: the tester did not close its hijacked connection", e)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// drainGoroutines waits up to 1 s for runtime.NumGoroutine to be back at
// base.
func drainGoroutines(t *testing.T, base int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		n := runtime.NumGoroutine()
		if n <= base {
			return
		}
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<20)
			t.Errorf("%d goroutines after 1s, %d before the call:\n%s", n, base, buf[:runtime.Stack(buf, true)])
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// writeHook is an exec hook that writes out and err and exits with code.
func writeHook(out, errText string, code int) func(*fakeExecRun) int {
	return func(r *fakeExecRun) int {
		if out != "" {
			_, _ = io.WriteString(r.Stdout, out)
		}
		if errText != "" {
			_, _ = io.WriteString(r.Stderr, errText)
		}
		return code
	}
}

// hangingNginx installs fakenginx over an includeDir whose only site holds
// HANG, and returns an exec hook that runs it as a real subprocess and keeps
// it running after the client closes the stream, as the Engine does, until
// release is closed. The hook reports the subprocess's PID, so ExecInspect
// has it.
func hangingNginx(t *testing.T, setPid bool) (bin string, hook func(*fakeExecRun) int, release func()) {
	t.Helper()
	root := t.TempDir()
	inc := filepath.Join(root, "conf.d")
	writeTree(t, inc, map[string]string{"a.conf": "server {\n    HANG;\n}\n"})
	bin = filepath.Join(root, "nginx")
	installFakeNginx(t, bin, fakeDirs(t, root, inc))
	stop := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(stop) }) }
	t.Cleanup(release)
	hook = func(r *fakeExecRun) int {
		cmd := exec.Command(bin, r.Argv[1:]...)
		cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = r.Env, "/", r.Stdout, r.Stderr
		if err := cmd.Start(); err != nil {
			t.Errorf("hanging nginx: %v", err)
			return 126
		}
		if setPid {
			r.SetPid(cmd.Process.Pid)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			return fakeExitCode(err)
		case <-stop:
			_ = cmd.Process.Kill()
			return fakeExitCode(<-done)
		}
	}
	return bin, hook, release
}

// waitNoFakeProcesses waits up to 2 s for no process started from bin.
func waitNoFakeProcesses(t *testing.T, bin string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for fakeProcesses(t, bin) != 0 {
		if time.Now().After(deadline) {
			t.Errorf("%d processes of %s left", fakeProcesses(t, bin), bin)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// killCall is one call of an injected kill.
type killCall struct {
	pid int
	id  execIdentity
}

// recordKill is an injected kill that records its calls and kills nothing.
func recordKill(calls *[]killCall, mu *sync.Mutex) func(int, execIdentity) error {
	return func(pid int, id execIdentity) error {
		mu.Lock()
		defer mu.Unlock()
		*calls = append(*calls, killCall{pid, id})
		return nil
	}
}

// execEnvFormula is test-strategy.md's expected execEnv: PATH, LC_ALL,
// bare HOSTNAME and TERM, then each key of Config.Env that is not PATH or
// LC_ALL, in its order.
func execEnvFormula(cfgEnv []string) []string {
	want := []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "HOSTNAME", "TERM"}
	for _, kv := range cfgEnv {
		if k, _, _ := strings.Cut(kv, "="); k != "PATH" && k != "LC_ALL" {
			want = append(want, k)
		}
	}
	return want
}

// nginx-docker-runtime TC-30: The exec is created exactly as FR-6 specifies, and the process sees
// only PATH and LC_ALL
// Owner WI 2.3. Type: integration. Requirements: FR-6, CON-4, A-8 (D-3).
func TestExecRequestAndEnvironment(t *testing.T) {
	// The captured exec's Env is execEnv of the captured container (A-8).
	if got, want := execEnv(fixtureInspect(t, "inspect-running.json")),
		fixtureExec(t, "exec-version.json").Create.Request.Env; !slices.Equal(got, want) {
		t.Errorf("execEnv(inspect-running.json) = %q; exec-version.json sent %q", got, want)
	}

	f := newFakeEngine(t)
	f.mu.Lock()
	f.ctr.env = append(slices.Clone(f.ctr.env), "LC_ALL=en_US.UTF-8", "SECRET_TOKEN=x")
	f.mu.Unlock()
	f.start()
	var got []string
	f.setExecHook(func(r *fakeExecRun) int {
		got = slices.Clone(r.Env)
		_, _ = io.WriteString(r.Stderr, plainSuccess)
		return 0
	})
	rig := newExecRig(t, f, 10*time.Second)
	last, _ := rig.x.t.lastInspect()
	cfgEnv := last.Config.Env
	if !slices.Contains(cfgEnv, "SECRET_TOKEN=x") || !slices.Contains(cfgEnv, "LC_ALL=en_US.UTF-8") {
		t.Fatalf("the fake container's Config.Env %q lacks the test's variables", cfgEnv)
	}

	if _, err := rig.x.Test(context.Background()); err != nil {
		t.Fatalf("Test: %v", err)
	}

	var creates []fakeEngineCall
	for _, c := range f.Calls() {
		if c.Method == http.MethodPost && strings.HasSuffix(c.Path, "/exec") {
			creates = append(creates, c)
		}
	}
	if len(creates) != 1 {
		t.Fatalf("%d exec creates; want 1", len(creates))
	}
	if want := "/containers/" + fakePlaceholderID + "/exec"; creates[0].Path != want {
		t.Errorf("exec create on %s; want the pinned ID, %s", creates[0].Path, want)
	}
	req := execCreates(t, f)[0]
	if !slices.Equal(req.Cmd, []string{DefaultNginx, "-t"}) || req.User != "0" || req.WorkingDir != "/" ||
		!req.AttachStdout || !req.AttachStderr || req.AttachStdin || req.Tty {
		t.Errorf("exec create %+v; want Cmd [%s -t], User 0, WorkingDir /, stdout and stderr only, no TTY",
			req, DefaultNginx)
	}
	if want := execEnvFormula(cfgEnv); !slices.Equal(req.Env, want) {
		t.Errorf("exec Env %q; want %q", req.Env, want)
	}
	if !slices.Contains(req.Env, "SECRET_TOKEN") {
		t.Errorf("exec Env %q does not unset SECRET_TOKEN", req.Env)
	}
	for _, kv := range cfgEnv {
		if slices.Contains(req.Env, kv) {
			t.Errorf("exec Env carries the container's %q", kv)
		}
		if _, v, _ := strings.Cut(kv, "="); v != "" && slices.ContainsFunc(req.Env, func(e string) bool {
			return strings.Contains(e, v) && e != "PATH=/usr/sbin:/usr/bin:/sbin:/bin" && e != "LC_ALL=C"
		}) {
			t.Errorf("exec Env carries the value of the container's %q", kv)
		}
	}
	// The process's environment is the fake's Engine merge, pinned to the
	// A-8 capture (TC-20): PATH and LC_ALL, and the HOME that runc adds for
	// user 0, which no exec Env can unset (exec-env-bare-names.json).
	readback := strings.Split(strings.TrimSuffix(textOf(fixtureExec(t, "exec-env-bare-names.json").Start.Frames),
		"\n"), "\n")
	if !slices.Equal(got, readback) {
		t.Errorf("the process environment %q; the captured readback %q", got, readback)
	}
	if rest := slices.DeleteFunc(slices.Clone(got), func(e string) bool { return e == "HOME=/root" }); !slices.Equal(rest,
		nginxEnv()) {
		t.Errorf("the process environment apart from runc's HOME is %q; want exactly %q", rest, nginxEnv())
	}
	if d := f.Denied(); len(d) != 0 {
		t.Errorf("the fake denied %v", d)
	}
}

// nginx-docker-runtime TC-31: Exit 0 is valid and non-zero is invalid with the output
// Owner WI 2.3. Type: integration. Requirements: FR-6.
func TestExecValidInvalid(t *testing.T) {
	f := newFakeEngine(t)
	f.start()
	rig := newExecRig(t, f, 10*time.Second)
	for _, step := range []struct {
		files map[string]string
		valid bool
		want  string
	}{
		{map[string]string{"default.conf": "server {}\n"}, true, "syntax is ok"},
		{map[string]string{"x.conf": "INVALID;\n"}, false, `unknown directive "INVALID"`},
	} {
		fakeNginxFor(t, f, step.files)
		before := containerInspects(f)
		out, err := rig.x.Test(context.Background())
		if err != nil {
			t.Fatalf("Test: %v; an invalid configuration is a result, not an error", err)
		}
		if out.Valid != step.valid || !strings.Contains(out.Output, step.want) {
			t.Errorf("Test = %+v; want Valid %v with %q", out, step.valid, step.want)
		}
		drainStreams(t, f)
		if n := containerInspects(f) - before; n != 0 {
			t.Errorf("Test sent %d container inspects of its own; the Env comes from the last inspect (F10)", n)
		}
	}
}

// nginx-docker-runtime TC-32: The exit code comes from ExecInspect, which is polled while it
// still says Running
// Owner WI 2.3. Type: integration. Requirements: FR-6, NFR-4, A-34.
func TestExecExitCodeFromInspect(t *testing.T) {
	t.Run("the stream says successful, the exit code says 1", func(t *testing.T) {
		f := newFakeEngine(t)
		f.start()
		f.setExecHook(writeHook("", plainSuccess, 1))
		out, err := newExecRig(t, f, 10*time.Second).x.Test(context.Background())
		if err != nil || out.Valid || !strings.Contains(out.Output, "test is successful") {
			t.Errorf("Test = %+v, %v; want Valid false with the stream's text", out, err)
		}
	})
	t.Run("Running once more after EOF", func(t *testing.T) {
		f := newFakeEngine(t)
		f.start()
		f.setExecHook(writeHook("", plainSuccess, 0))
		f.inspectRunningOnce()
		rig := newExecRig(t, f, 10*time.Second)
		out, err := rig.x.Test(context.Background())
		if err != nil || !out.Valid {
			t.Fatalf("Test = %+v, %v; want Valid true from the second inspect", out, err)
		}
		ts := rig.rec.at("inspect")
		if len(ts) < 2 {
			t.Fatalf("%d ExecInspect calls; want at least 2", len(ts))
		}
		if gap := ts[1].Sub(ts[0]); gap < execPoll {
			t.Errorf("the second ExecInspect came %s after the first; want at least %s (A-34)", gap, execPoll)
		}
	})
}

// nginx-docker-runtime TC-33: Output is capped as host mode caps it
// Owner WI 2.3. Type: integration. Requirements: FR-6.
func TestExecOutputCap(t *testing.T) {
	// TestOutputCap+1000 bytes, with "€" (3 bytes) at TestOutputCap-1, so the
	// cap cuts it in two.
	full := strings.Repeat("a", TestOutputCap-1) + "€" + strings.Repeat("b", 998)
	if len(full) != TestOutputCap+1000 || utf8.ValidString(full[:TestOutputCap]) {
		t.Fatalf("bad setup: %d bytes", len(full))
	}
	f := newFakeEngine(t)
	f.start()
	f.setExecHook(writeHook(full, "", 1))
	rig := newExecRig(t, f, 10*time.Second)
	out, err := rig.x.Test(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !out.Truncated {
		t.Error("Truncated is false")
	}
	if len(out.Output) > TestOutputCap || !utf8.ValidString(out.Output) {
		t.Errorf("output of %d bytes, valid UTF-8 %v", len(out.Output), utf8.ValidString(out.Output))
	}
	if want := string(validUTF8Prefix([]byte(full[:TestOutputCap]))); out.Output != want {
		t.Errorf("output is %d bytes; want validUTF8Prefix(full[:TestOutputCap]), %d bytes", len(out.Output), len(want))
	}
	// As nginxBin.Test, the log gets every byte; the operation log caps it.
	if rig.log.String() != full {
		t.Errorf("the log holds %d bytes; want all %d", rig.log.Len(), TestOutputCap+1000)
	}
}

// nginx-docker-runtime TC-34: Version runs nginx -v by exec, cached on the binary's stat
// Owner WI 2.3. Type: integration (live-state). Requirements: FR-7, A-30.
func TestExecVersionAndCache(t *testing.T) {
	stderr := textOf(fixtureExec(t, "exec-version.json").Start.Frames)
	m := versionRE.FindStringSubmatch(stderr)
	if m == nil {
		t.Fatalf("exec-version.json has no version: %q", stderr)
	}
	f := newFakeEngine(t)
	f.start()
	f.setExecHook(writeHook("", stderr, 0))
	rig := newExecRig(t, f, 10*time.Second)
	key := func() binaryKey {
		st, err := rig.x.t.eng.ContainerStatPath(context.Background(), fakePlaceholderID,
			client.ContainerStatPathOptions{Path: DefaultNginx})
		if err != nil {
			t.Fatal(err)
		}
		return binaryKey{path: DefaultNginx, size: st.Stat.Size, mtime: st.Stat.Mtime}
	}
	versions := func() int {
		n := 0
		for _, r := range execCreates(t, f) {
			if slices.Equal(r.Cmd, []string{DefaultNginx, "-v"}) {
				n++
			}
		}
		return n
	}
	var c versionCache
	for i := range 2 {
		if v := c.getWith(context.Background(), key(), VersionTimeout, rig.x.Version); v != m[1] {
			t.Errorf("getWith #%d = %q; want %q", i+1, v, m[1])
		}
	}
	if n := versions(); n != 1 {
		t.Errorf("%d exec -v for two calls on one stat; want 1", n)
	}
	drainStreams(t, f)

	k := key()
	f.setStat(DefaultNginx, container.PathStat{Name: "nginx", Size: k.size, Mode: 0o755, Mtime: k.mtime.Add(time.Second)})
	f.setExecHook(writeHook("", "nginx version: nginx/1.31.0\n", 0))
	if v := c.getWith(context.Background(), key(), VersionTimeout, rig.x.Version); v != "1.31.0" {
		t.Errorf("getWith after the mtime changed = %q; want the new 1.31.0", v)
	}
	if n := versions(); n != 2 {
		t.Errorf("%d exec -v after the mtime changed; want 2", n)
	}
	drainStreams(t, f)
	// Step 4, the host TestVersionCacheFollowsBinary (nginx-provider TC-65),
	// runs unedited in this package's suite.
}

// nginx-docker-runtime TC-35: A timed-out exec is killed only after its identity is checked
// Owner WI 2.3. Type: integration. Requirements: FR-6, NFR-2, ASM-6, A-9, A-10.
func TestExecTimeoutKill(t *testing.T) {
	f := newFakeEngine(t)
	f.start()
	bin, hook, release := hangingNginx(t, true)
	f.setExecHook(hook)
	rig := newExecRig(t, f, 500*time.Millisecond)
	var mu sync.Mutex
	var kills []killCall
	rig.x.kill = recordKill(&kills, &mu)
	last, _ := rig.x.t.lastInspect()
	inspectsBefore := containerInspects(f)

	start := time.Now()
	_, err := rig.x.Test(context.Background())
	elapsed := time.Since(start)

	if err == nil || !strings.Contains(err.Error(), "nginx -t did not finish within 500ms") {
		t.Errorf("Test: %v; want \"nginx -t did not finish within 500ms\"", err)
	}
	closes, inspects := rig.rec.at("close"), rig.rec.at("inspect")
	if len(closes) != 1 || len(inspects) != 1 {
		t.Fatalf("%d stream closes and %d ExecInspect calls; want one of each", len(closes), len(inspects))
	}
	if !closes[0].Before(inspects[0]) {
		t.Error("the post-bound ExecInspect was sent before the stream was closed (F9)")
	}
	if n := execInspectCalls(f); n != 1 {
		t.Errorf("the fake saw %d ExecInspect calls; want the one after the bound", n)
	}
	drainStreams(t, f)
	f.mu.Lock()
	var pid int
	for _, x := range f.execs {
		pid = x.pid
	}
	f.mu.Unlock()
	want := execIdentity{master: last.State.Pid, exe: DefaultNginx, cmdline: DefaultNginx + " -t"}
	mu.Lock()
	got := slices.Clone(kills)
	mu.Unlock()
	if len(got) != 1 || got[0].pid != pid || pid <= 0 || got[0].id != want {
		t.Errorf("kill calls %+v; want one with the hung process's PID %d and %+v", got, pid, want)
	}
	if n := containerInspects(f) - inspectsBefore; n != 0 {
		t.Errorf("%d container inspects for the identity; the master comes from the last inspect", n)
	}
	if limit := 500*time.Millisecond + execPIDTimeout + boundSlack; elapsed > limit {
		t.Errorf("Test took %s; want below %s", elapsed, limit)
	}
	release()
	waitNoFakeProcesses(t, bin)
}

// execStandInEnv makes a run of the test binary TC-36's nginx stand-in: it
// blocks on stdin until EOF, whatever its arguments.
const execStandInEnv = "NEXUS_EXEC_STANDIN"

// nginx-docker-runtime TC-36: The Linux pidfd kill signals only a process that is provably the
// exec
// Owner WI 2.3. Type: integration. Requirements: FR-6, ASM-6, A-9, A-31.
func TestExecPidfdKillIdentity(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the pidfd kill reads Linux /proc and needs pidfd_open: it runs on T0-linux")
	}
	// The test binary stands in for nginx: with execStandInEnv it ignores its
	// arguments (-t, -v) and blocks on its open stdin until EOF. A copy of
	// the host's cat would not do: on Ubuntu 26.04 cat is a multicall
	// coreutils binary that dispatches on argv[0] and exits "unknown program
	// 'nginx'" (the CR-1 gate found it).
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sleepPath, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep on this host")
	}
	tmp := t.TempDir()
	nginx := filepath.Join(tmp, "usr", "sbin", "nginx")
	if err := os.MkdirAll(filepath.Dir(nginx), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nginx, b, 0o755); err != nil {
		t.Fatal(err)
	}
	type proc struct {
		cmd  *exec.Cmd
		done chan struct{}
	}
	start := func(name string, args ...string) proc {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(name, args...)
		cmd.Env = append(os.Environ(), execStandInEnv+"=1")
		cmd.Stdin = r
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_ = r.Close()
		p := proc{cmd, make(chan struct{})}
		go func() { _ = cmd.Wait(); close(p.done) }()
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-p.done; _ = w.Close() })
		return p
	}
	alive := func(p proc) bool {
		select {
		case <-p.done:
			return false
		case <-time.After(200 * time.Millisecond):
			return true
		}
	}
	ident := execIdentity{master: os.Getpid(), exe: nginx, cmdline: nginx + " -t"}
	log := &bytes.Buffer{}
	x := execTester{t: &dockerTarget{name: "nginx"}, nginx: nginx, log: log, kill: killExec}

	p1, p2, p3 := start(nginx, "-t"), start(nginx, "-v"), start(sleepPath, "30")
	for _, p := range []proc{p2, p3} {
		err := killExec(p.cmd.Process.Pid, ident)
		if err == nil || !strings.Contains(err.Error(), "not ours") {
			t.Errorf("kill of %q: %v; want a \"not ours\" error", p.cmd.Args, err)
		}
		log.Reset()
		x.killOrLeave("-t", "exec-id", p.cmd.Process.Pid, ident)
		if !strings.Contains(log.String(), "may still be running in container nginx") ||
			!strings.Contains(log.String(), "not ours") {
			t.Errorf("the log %q does not say the process was left as not ours", log.String())
		}
		if !alive(p) {
			t.Errorf("%q is not alive after a refused kill", p.cmd.Args)
		}
	}
	if err := killExec(p1.cmd.Process.Pid, ident); err != nil {
		t.Fatalf("kill of the exec: %v", err)
	}
	<-p1.done
	if ws, ok := p1.cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || ws.Signal() != syscall.SIGKILL {
		t.Errorf("the exec ended %v; want killed by SIGKILL", p1.cmd.ProcessState)
	}

	// The reuse window: the exec was reaped before the kill.
	gone := start(nginx, "-t")
	pid := gone.cmd.Process.Pid
	if err := gone.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-gone.done
	if err := killExec(pid, ident); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("kill of a reaped exec: %v; want ESRCH", err)
	}
	if !alive(p2) || !alive(p3) {
		t.Error("a kill of a reaped exec signalled another process")
	}

	// No pidfd support: the exec is left and logged.
	saved := pidfdOpen
	t.Cleanup(func() { pidfdOpen = saved })
	pidfdOpen = func(int, int) (int, error) { return -1, syscall.ENOSYS }
	p4 := start(nginx, "-t")
	log.Reset()
	x.killOrLeave("-t", "exec-id", p4.cmd.Process.Pid, ident)
	if s := log.String(); !strings.Contains(s, "may still be running in container nginx") ||
		!strings.Contains(s, "it was left") || !strings.Contains(s, "Linux 5.3 or later") {
		t.Errorf("the log %q does not say the exec was left for want of pidfd", s)
	}
	if !alive(p4) {
		t.Error("the exec was killed without pidfd support")
	}
}

// nginx-docker-runtime TC-E3: A timed-out exec whose PID is unknown is logged and left
// Owner WI 2.3. Type: integration. Requirements: ASM-6, FR-6.
func TestExecTimeoutUnknownPID(t *testing.T) {
	for _, tc := range []struct {
		name string
		hang bool // the post-bound ExecInspect hangs past 5 s
	}{{"Pid 0", false}, {"ExecInspect hangs", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeEngine(t)
			f.start()
			_, hook, release := hangingNginx(t, false)
			f.setExecHook(hook)
			rig := newExecRig(t, f, 500*time.Millisecond)
			var mu sync.Mutex
			var kills []killCall
			rig.x.kill = recordKill(&kills, &mu)
			if tc.hang {
				f.hangPath("/json") // the container is already inspected
			}
			start := time.Now()
			out, err := rig.x.Test(context.Background())
			elapsed := time.Since(start)
			release()
			if err == nil {
				t.Errorf("Test = %+v; want could-not-run", out)
			}
			var id string
			f.mu.Lock()
			for k := range f.execs {
				id = k
			}
			f.mu.Unlock()
			if want := "nginx -t exec " + id + " may still be running in container nginx"; !strings.Contains(
				rig.log.String(), want) {
				t.Errorf("the log %q lacks %q", rig.log.String(), want)
			}
			mu.Lock()
			if len(kills) != 0 {
				t.Errorf("kill was called: %+v", kills)
			}
			mu.Unlock()
			if limit := 500*time.Millisecond + execPIDTimeout + boundSlack; tc.hang && elapsed > limit {
				t.Errorf("Test took %s; want within %s (A-10)", elapsed, limit)
			}
		})
	}
}

// nginx-docker-runtime TC-E4: In nexusd, a hung version exec is bounded and never killed
// Owner WI 2.3. Type: integration. Requirements: FR-7, NFR-2, A-37.
func TestVersionExecInNexusdIsBoundedAndNotKilled(t *testing.T) {
	f := newFakeEngine(t)
	f.start()
	f.setExecHook(func(r *fakeExecRun) int {
		r.SetPid(4243)
		<-r.Stop
		return 137
	})
	// nexusd's target is not pinned, and its tester has no kill (A-37).
	tg := testTarget(t, f, "nginx", false, 30*time.Second, nil)
	ctrl := dockerController{t: tg, stateTimeout: 30 * time.Second}
	if st, err := ctrl.Status(context.Background(), "nginx"); err != nil || st.State != svcctl.Running {
		t.Fatalf("Status: %+v, %v", st, err)
	}
	log := &bytes.Buffer{}
	x := execTester{t: tg, nginx: DefaultNginx, testTimeout: 10 * time.Second, log: log}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	inspectsBefore := execInspectCalls(f)
	start := time.Now()
	var c versionCache
	v := c.getWith(ctx, binaryKey{path: DefaultNginx, size: 1}, VersionTimeout, x.Version)
	elapsed := time.Since(start)
	if v != "" {
		t.Errorf("getWith = %q; want \"\"", v)
	}
	if limit := 750*time.Millisecond + boundSlack; elapsed > limit {
		t.Errorf("getWith took %s; want within 3/4 of the 1s deadline plus slack, %s", elapsed, limit)
	}
	if n := execInspectCalls(f) - inspectsBefore; n != 0 {
		t.Errorf("%d ExecInspect calls after the bound; with no kill there is nothing to look up", n)
	}
	if s := log.String(); !strings.Contains(s, "nginx -v exec") || !strings.Contains(s, "it was left") {
		t.Errorf("the log %q does not say the exec was left", s)
	}
	if st, err := ctrl.Status(context.Background(), "nginx"); err != nil || st.State != svcctl.Running {
		t.Errorf("Status after the hung version: %+v, %v", st, err)
	}
}

// nginx-docker-runtime TC-ERR11: The exec tester refuses any argument other than -t or -v
// Owner WI 2.3. Type: unit. Requirements: CON-4.
func TestExecRefusesOtherArgs(t *testing.T) {
	f := newFakeEngine(t)
	f.start()
	rig := newExecRig(t, f, 10*time.Second)
	for _, arg := range []string{"-T", "-s", "reload", "-t -c /tmp/x", "", "-V"} {
		_, err := rig.x.exec(context.Background(), arg, time.Second, io.Discard)
		if err == nil || !strings.Contains(err.Error(), strconv.Quote(arg)) {
			t.Errorf("exec %q: %v; want a refusal naming it", arg, err)
		}
	}
	if n := len(execCreates(t, f)); n != 0 {
		t.Errorf("%d exec creates; want none", n)
	}
}

// nginx-docker-runtime TC-ERR12: An exec create on a stopped container is a test that could not
// run
// Owner WI 2.3. Type: integration. Requirements: FR-6, NFR-4.
func TestExecCreateConflict(t *testing.T) {
	f := newFakeEngine(t)
	f.start()
	rig := newExecRig(t, f, 10*time.Second)
	ctrl := dockerController{t: rig.x.t, stateTimeout: 30 * time.Second}
	if _, err := ctrl.Do(context.Background(), svcctl.Stop, "nginx"); err != nil {
		t.Fatal(err)
	}
	out, err := rig.x.Test(context.Background())
	if err == nil || !errors.Is(err, svcctl.ErrNotStarted) {
		t.Fatalf("Test = %+v, %v; want an error wrapping ErrNotStarted", out, err)
	}
	if out.Valid || out.Output != "" {
		t.Errorf("Test gave a verdict %+v with its error", out)
	}
	if msg := fixtureMessage(t, "exec-409-stopped.json"); !strings.Contains(err.Error(), msg) {
		t.Errorf("the error %q does not quote the Engine's %q", err, msg)
	}
}

// errUpgrade500 is the moby client's error for an exec start answered 500
// instead of 101 (client hijack.go setupHijackConn).
var errUpgrade500 = errors.New("unable to upgrade to tcp, received 500")

// nginx-docker-runtime TC-ERR13: An attach or inspect failure is a test that could not run
// Owner WI 2.3. Type: integration. Requirements: FR-6.
func TestExecAttachInspectFailure(t *testing.T) {
	t.Run("exec start 500", func(t *testing.T) {
		f := newFakeEngine(t)
		f.start()
		rig := newExecRig(t, f, 10*time.Second)
		rig.rec.attachErr = errUpgrade500
		if out, err := rig.x.Test(context.Background()); err == nil || out.Valid {
			t.Errorf("Test = %+v, %v; want an error and no verdict", out, err)
		}
	})
	t.Run("ExecInspect 404", func(t *testing.T) {
		f := newFakeEngine(t)
		f.start()
		f.setExecHook(writeHook("", plainSuccess, 0))
		rig := newExecRig(t, f, 10*time.Second)
		// The fake answers 404 for an exec it does not know.
		inner := rig.rec.engineAPI
		rig.rec.engineAPI = idSuffixEngine{inner}
		out, err := rig.x.Test(context.Background())
		if err == nil || out.Valid {
			t.Errorf("Test = %+v, %v; want an error and no verdict", out, err)
		}
		if err != nil && !strings.Contains(err.Error(), "No such exec instance") {
			t.Errorf("the error %q does not quote the Engine's 404", err)
		}
	})
}

// idSuffixEngine inspects an exec ID the fake does not know, so the fake
// answers 404 on the wire.
type idSuffixEngine struct{ engineAPI }

func (e idSuffixEngine) ExecInspect(ctx context.Context, id string, o client.ExecInspectOptions) (
	client.ExecInspectResult, error) {
	return e.engineAPI.ExecInspect(ctx, id+"0", o)
}

// nginx-docker-runtime TC-109: The exec tester closes its hijacked stream and joins its copy
// goroutine on every path
// Owner WI 2.3. Type: integration. Requirements: FR-6, NFR-6, NFR-2 (F9).
func TestExecClosesStreamOnEveryPath(t *testing.T) {
	type outcome struct {
		name string
		set  func(t *testing.T, rig *execRig) (release func())
		run  func(rig *execRig) error
	}
	test := func(rig *execRig) error { _, err := rig.x.Test(context.Background()); return err }
	outcomes := []outcome{
		{"valid", func(t *testing.T, rig *execRig) func() {
			rig.f.setExecHook(writeHook("", plainSuccess, 0))
			return func() {}
		}, test},
		{"invalid", func(t *testing.T, rig *execRig) func() {
			rig.f.setExecHook(writeHook("", "nginx: [emerg] unknown directive \"INVALID\"\n", 1))
			return func() {}
		}, test},
		{"version", func(t *testing.T, rig *execRig) func() {
			rig.f.setExecHook(writeHook("", "nginx version: nginx/1.30.8\n", 0))
			return func() {}
		}, func(rig *execRig) error { _, err := rig.x.Version(context.Background(), 10*time.Second); return err }},
		{"hang past testTimeout", func(t *testing.T, rig *execRig) func() {
			_, hook, release := hangingNginx(t, true)
			rig.f.setExecHook(hook)
			var mu sync.Mutex
			var kills []killCall
			rig.x.kill = recordKill(&kills, &mu)
			return release
		}, test},
		{"ExecCreate 409", func(t *testing.T, rig *execRig) func() {
			ctrl := dockerController{t: rig.x.t, stateTimeout: 30 * time.Second}
			if _, err := ctrl.Do(context.Background(), svcctl.Stop, "nginx"); err != nil {
				t.Fatal(err)
			}
			return func() {}
		}, test},
		{"ExecInspect 500 after the stream ends", func(t *testing.T, rig *execRig) func() {
			rig.f.setExecHook(writeHook("", plainSuccess, 0))
			rig.rec.inspectErr = func(int) error {
				return errors.New("Error response from daemon: fake Engine: injected failure")
			}
			return func() {}
		}, test},
		{"stream ends mid-frame", func(t *testing.T, rig *execRig) func() {
			rig.f.setExecHook(writeHook("", plainSuccess, 0))
			rig.rec.cutFrame = true
			return func() {}
		}, test},
	}
	for _, o := range outcomes {
		t.Run(o.name, func(t *testing.T) {
			f := newFakeEngine(t)
			f.start()
			rig := newExecRig(t, f, 500*time.Millisecond)
			release := o.set(t, rig)
			base := runtime.NumGoroutine()
			err := o.run(rig)
			release()
			drainStreams(t, f)
			drainGoroutines(t, base)
			switch o.name {
			case "valid", "invalid", "version", "stream ends mid-frame":
				if err != nil {
					t.Errorf("%s: %v", o.name, err)
				}
			default:
				if err == nil {
					t.Errorf("%s: no error", o.name)
				}
			}
			if o.name == "hang past testTimeout" {
				closes, inspects := rig.rec.at("close"), rig.rec.at("inspect")
				if len(closes) == 0 || len(inspects) == 0 || !closes[0].Before(inspects[0]) {
					t.Errorf("closes %v, inspects %v: the stream must close before the post-bound ExecInspect",
						closes, inspects)
				}
			}
		})
	}
}

// ---- TC-119: the probe's pidfd kill and the shipped one, by source parse ----

// pidfdKillSequence lists, in source order, the pidfd calls and the /proc
// reads of the probe's pidfdKill (src is probe/main.go).
func pidfdKillSequence(src []byte) (seq []string, doc string, err error) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", src, parser.ParseComments)
	if err != nil {
		return nil, "", err
	}
	fn := funcDecl(f, "pidfdKill")
	if fn == nil {
		return nil, "", errors.New("no func pidfdKill")
	}
	return killSteps(fn.Body, nil, nil), fn.Doc.Text(), nil
}

// shippedKillSequence lists the same for the shipped kill: pidfdSignal's
// open, same and send (pidfd_linux.go), with same expanded to the /proc
// reads of the check killExec passes it and the signal killExec passes
// (dockerexec_linux.go). killExec's read of the master's ns/pid, before the
// open, is the expected namespace: the probe's --ns.
func shippedKillSequence(exec, pidfd []byte) ([]string, error) {
	fx, err := parser.ParseFile(token.NewFileSet(), "dockerexec_linux.go", exec, 0)
	if err != nil {
		return nil, err
	}
	fp, err := parser.ParseFile(token.NewFileSet(), "pidfd_linux.go", pidfd, 0)
	if err != nil {
		return nil, err
	}
	kill, signal := funcDecl(fx, "killExec"), funcDecl(fp, "pidfdSignal")
	if kill == nil || signal == nil {
		return nil, errors.New("no killExec in dockerexec_linux.go or no pidfdSignal in pidfd_linux.go")
	}
	var call *ast.CallExpr
	ast.Inspect(kill.Body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "pidfdSignal" && len(c.Args) == 3 {
				call = c
			}
		}
		return call == nil
	})
	if call == nil {
		return nil, errors.New("killExec does not call pidfdSignal(pid, sig, same)")
	}
	same := killSteps(call.Args[2], fx, nil)
	return killSteps(signal.Body, nil, &sendSubst{same: same, sig: exprName(call.Args[1])}), nil
}

// sendSubst binds pidfdSignal's parameters to killExec's arguments.
type sendSubst struct {
	same []string
	sig  string
}

func funcDecl(f *ast.File, name string) *ast.FuncDecl {
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == name {
			return fn
		}
	}
	return nil
}

func exprName(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return v.Sel.Name
	}
	return fmt.Sprintf("%T", e)
}

// killSteps walks n in source order. A deferred call is not a step. The
// steps are "PidfdOpen" (unix.PidfdOpen or the pidfdOpen seam),
// "read <x>" for an os.Readlink or os.ReadFile of "/proc/%d/<x>",
// "PidfdSendSignal(…, <sig>)", a same() call expanded through sub, and the
// steps of a function of file that n calls.
func killSteps(n ast.Node, file *ast.File, sub *sendSubst) []string {
	var seq []string
	ast.Inspect(n, func(n ast.Node) bool {
		if _, ok := n.(*ast.DeferStmt); ok {
			return false
		}
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fn := c.Fun.(type) {
		case *ast.Ident:
			switch {
			case fn.Name == "pidfdOpen":
				seq = append(seq, "PidfdOpen")
			case fn.Name == "same" && sub != nil:
				seq = append(seq, sub.same...)
			case file != nil:
				if d := funcDecl(file, fn.Name); d != nil {
					seq = append(seq, killSteps(d.Body, file, sub)...)
				}
			}
		case *ast.SelectorExpr:
			pkg, _ := fn.X.(*ast.Ident)
			switch {
			case pkg == nil:
			case pkg.Name == "unix" && fn.Sel.Name == "PidfdOpen":
				seq = append(seq, "PidfdOpen")
			case pkg.Name == "unix" && fn.Sel.Name == "PidfdSendSignal" && len(c.Args) >= 2:
				sig := exprName(c.Args[1])
				if sub != nil && sig == "sig" {
					sig = sub.sig
				}
				seq = append(seq, "PidfdSendSignal(…, "+sig+")")
			case pkg.Name == "os" && (fn.Sel.Name == "Readlink" || fn.Sel.Name == "ReadFile") && len(c.Args) == 1:
				if p := procPath(c.Args[0]); p != "" {
					seq = append(seq, "read "+p)
				}
			}
		}
		return true
	})
	return seq
}

// procPath is <x> of fmt.Sprintf("/proc/%d/<x>", …), or "".
func procPath(e ast.Expr) string {
	c, ok := e.(*ast.CallExpr)
	if !ok || len(c.Args) == 0 {
		return ""
	}
	lit, ok := c.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return ""
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil || !strings.HasPrefix(s, "/proc/%d/") {
		return ""
	}
	return strings.TrimPrefix(s, "/proc/%d/")
}

// killSequenceWant is TC-119's expected order: the open, the identity reads,
// then the SIGKILL through the pidfd.
var killSequenceWant = []string{"PidfdOpen", "read ns/pid", "read exe", "read cmdline", "PidfdSendSignal(…, SIGKILL)"}

// plantSendFirst is pidfd_linux.go with pidfdSignal's send moved before its
// same check: TC-119's negative control.
func plantSendFirst(t *testing.T, src []byte) []byte {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "pidfd_linux.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	fn := funcDecl(f, "pidfdSignal")
	if fn == nil {
		t.Fatal("no pidfdSignal")
	}
	stmts := fn.Body.List
	has := func(s ast.Stmt, want string) bool {
		found := false
		ast.Inspect(s, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && exprName(c.Fun) == want {
				found = true
			}
			return !found
		})
		return found
	}
	i := slices.IndexFunc(stmts, func(s ast.Stmt) bool { return has(s, "same") })
	j := slices.IndexFunc(stmts, func(s ast.Stmt) bool { return has(s, "PidfdSendSignal") })
	if i < 0 || j < 0 {
		t.Fatalf("pidfdSignal has no same (%d) or send (%d) statement", i, j)
	}
	stmts[i], stmts[j] = stmts[j], stmts[i]
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, f); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
