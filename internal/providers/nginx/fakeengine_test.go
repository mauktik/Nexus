// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
)

// fakeEngine is the Docker Engine API on a Unix socket, driven through the
// real moby client (nginx-docker-runtime test-strategy.md, "fakeEngine").
// It holds one container and a state machine that encodes the Engine's
// refusals (404, 409, 304), its timing (a restart answers only once the new
// State.Pid is set; crash loops) and its exec rules (the exit code is only
// in ExecInspect; the environment is the Engine's merge). Its answers are
// pinned to the captures in testdata/docker by engine_fidelity_test.go:
// where the fake and a capture disagree, the capture wins.
//
// The container's state is a pure function of the recorded events (start,
// stop, restart, kill, and the test's own pause, unpause and markDead) and
// of now minus the last event, evaluated at each request. No goroutine of
// the fake changes the state behind the code's back.
//
// Strictness is test discipline, not Engine behaviour: an exec or a kill
// the runtime must never send (CON-4, FR-6), and every endpoint outside
// engineAPI (OOS-1), is answered 400 or 501 and recorded in denied. A
// t.Cleanup fails the test unless it declared exactly that many denials.
type fakeEngine struct {
	t      testing.TB
	socket string
	srv    *http.Server
	quit   chan struct{}

	mu      sync.Mutex
	now     func() time.Time
	nginx   string // container.nginx: the exec argv[0] the strictness accepts
	ctr     *fakeCtr
	gone    []*fakeCtr // renamed by replace or dropped by remove
	execs   map[string]*fakeExec
	calls   []fakeEngineCall
	pings   int
	denied  []fakeEngineCall
	declare int
	nextPid int

	security []string // Info.SecurityOptions

	// Hooks. A path is matched as a suffix of the unversioned request path.
	hang        bool
	hangPaths   []string
	fail5xx     map[string]bool // path -> apply the effect first
	drops       []string        // dropAfterEffect paths
	delays      map[string]time.Duration
	onHUP       func()
	execHook    func(r *fakeExecRun) int
	runningOnce bool // inspectRunningOnce: one more Running: true after EOF (A-34)
	nginxBin    string
	// inspectEdit, when set, edits every inspect answer after it is built
	// (WI 5.3: State.Pid naming a real process, AppArmorProfile,
	// ProcessLabel, a restart between the shadow sandwich's inspects).
	inspectEdit func(m map[string]any)

	openExecs atomic.Int64
	openLogs  atomic.Int64
	hijacked  sync.WaitGroup
	conns     sync.Map // net.Conn -> struct{}: hijacked, closed at shutdown
}

// fakeEngineCall is one request the fake received.
type fakeEngineCall struct {
	Method string
	Path   string // without the /v1.NN prefix
	Query  url.Values
	Body   []byte
}

// fakeModel is how the container behaves once started.
type fakeModel struct {
	kind  string        // "healthy" (the default), "exitsOnStart" or "crashLoop"
	code  int           // exitsOnStart: the exit code
	after time.Duration // exitsOnStart: how long it runs
	emerg string        // exitsOnStart: the log line it adds on exit
	// crashLoop (restart policy unless-stopped): running for runFor, then
	// restarting for backoff, doubling at each restart as Docker's does.
	runFor, backoff time.Duration
}

var fakeHealthy = fakeModel{kind: "healthy"}

func fakeExitsOnStart(code int, after time.Duration, emerg string) fakeModel {
	return fakeModel{kind: "exitsOnStart", code: code, after: after, emerg: emerg}
}

func fakeCrashLoop(runFor, backoff time.Duration) fakeModel {
	return fakeModel{kind: "crashLoop", runFor: runFor, backoff: backoff}
}

// fakeCtr is the container. status is its state as of the last event; the
// model advances it lazily (settle).
type fakeCtr struct {
	id, name    string
	hostname    string
	env         []string
	tty         bool
	stopTimeout *int
	usernsMode  string
	mounts      []container.MountPoint
	created     time.Time
	model       fakeModel
	stats       map[string]container.PathStat

	status       string // created, running, paused, exited, dead, restarting, removing
	pid          int
	exitCode     int
	oomKilled    bool
	startedAt    time.Time
	finishedAt   time.Time
	restartCount int
	runStart     time.Time // the start the model evaluates from
	rcBase       int       // restartCount at runStart
	pidBase      int
	exited       bool // exitsOnStart has applied its exit
	pendingHUP   bool // a HUP sent while paused, delivered on unpause
	logs         []fakeLogLine
}

type fakeLogLine struct {
	stream byte // 1 stdout, 2 stderr
	text   string
}

// fakeExec is one exec instance.
type fakeExec struct {
	id          string
	ctr         *fakeCtr
	cmd         []string
	env         []string
	user        string
	started     bool
	running     bool
	done        bool
	exitCode    int
	pid         int
	runningOnce bool
}

// fakeExecRun is what the exec hook gets: the argv and the Engine-merged
// environment, the two output streams, and stop, closed when the client
// closes the stream or the test ends.
type fakeExecRun struct {
	Argv   []string
	Env    []string
	Stdout io.Writer
	Stderr io.Writer
	Stop   <-chan struct{}
	SetPid func(int)
}

// fakePlaceholderID is the container ID of every capture (test-strategy.md,
// Test Data), and its first 12 hex digits the container's hostname.
const fakePlaceholderID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// fakeAPIVersion is the captured Engine's (testdata/docker/README.md).
const fakeAPIVersion = "1.53"

var fakeVersioned = regexp.MustCompile(`^/v1\.[0-9]+(/.*)$`)

// newFakeEngine starts the fake with one container, "nginx", created and
// never started, whose configuration is the captured running container's
// (testdata/docker/inspect-running.json).
func newFakeEngine(t testing.TB) *fakeEngine {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ng")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := &fakeEngine{t: t, socket: filepath.Join(dir, "d.sock"), quit: make(chan struct{}), now: time.Now,
		nginx: "/usr/sbin/nginx", execs: map[string]*fakeExec{}, nextPid: 4242,
		security: []string{"name=apparmor", "name=seccomp,profile=builtin", "name=cgroupns"},
		fail5xx:  map[string]bool{}, delays: map[string]time.Duration{}}
	f.ctr = f.newCtr(fakePlaceholderID, "/nginx")
	f.execHook = f.runFakeNginx
	ln, err := net.Listen("unix", f.socket)
	if err != nil {
		t.Fatal(err)
	}
	f.srv = &http.Server{Handler: http.HandlerFunc(f.serve), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = f.srv.Serve(ln) }()
	t.Cleanup(f.shutdown)
	t.Cleanup(f.checkStreams)
	t.Cleanup(f.checkDenied)
	return f
}

// fakeTemplate is the captured running container, the base of every
// inspect answer.
func fakeTemplate(t testing.TB) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "docker", "inspect-running.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *fakeEngine) newCtr(id, name string) *fakeCtr {
	tpl := fakeTemplate(f.t)
	var cfg struct {
		Config struct {
			Hostname string
			Env      []string
			Tty      bool
		}
		Mounts []container.MountPoint
	}
	b, _ := json.Marshal(tpl)
	if err := json.Unmarshal(b, &cfg); err != nil {
		f.t.Fatal(err)
	}
	return &fakeCtr{id: id, name: name, hostname: id[:12], env: cfg.Config.Env, tty: cfg.Config.Tty,
		mounts: cfg.Mounts, created: f.now().UTC(), model: fakeHealthy, status: "created",
		stats: map[string]container.PathStat{
			// The modes of the captured stats (stat-nginx.txt, stat-errorlog.txt).
			"/usr/sbin/nginx":          {Name: "nginx", Size: 1695328, Mode: 0o755},
			"/var/log/nginx/error.log": {Name: "error.log", Size: 11, Mode: os.ModeSymlink | 0o777, LinkTarget: "/dev/stderr"},
			"/etc/nginx":               {Name: "nginx", Size: 4096, Mode: os.ModeDir | 0o755},
			"/etc/nginx/conf.d":        {Name: "conf.d", Size: 4096, Mode: os.ModeDir | 0o755},
		}}
}

// --- test controls (not Engine endpoints) ---

func (f *fakeEngine) lock() func() { f.mu.Lock(); return f.mu.Unlock }

// setClock replaces the fake's clock (TC-E1 evaluates the crash loop at
// the capture's own poll times).
func (f *fakeEngine) setClock(now func() time.Time) { defer f.lock()(); f.now = now }

func (f *fakeEngine) setModel(m fakeModel) { defer f.lock()(); f.ctr.model = m }

func (f *fakeEngine) setStopTimeout(s *int) { defer f.lock()(); f.ctr.stopTimeout = s }

func (f *fakeEngine) setSecurityOptions(o []string) { defer f.lock()(); f.security = slices.Clone(o) }

func (f *fakeEngine) setStat(path string, s container.PathStat) {
	defer f.lock()()
	f.ctr.stats[path] = s
}

func (f *fakeEngine) setMounts(m []container.MountPoint) { defer f.lock()(); f.ctr.mounts = m }

func (f *fakeEngine) setLogs(lines []fakeLogLine) { defer f.lock()(); f.ctr.logs = slices.Clone(lines) }

// start starts the container as a test precondition, recorded as an event
// but not as a call.
func (f *fakeEngine) start() { defer f.lock()(); f.settle(); f.doStart(f.ctr) }

// pause and unpause stand for `docker pause` and `docker unpause`, which
// the runtime never calls (OOS-1). A HUP sent while paused is delivered on
// unpause.
func (f *fakeEngine) pause() { defer f.lock()(); f.settle(); f.ctr.status = "paused" }

func (f *fakeEngine) unpause() {
	f.mu.Lock()
	f.settle()
	c := f.ctr
	c.status = "running"
	hup := c.pendingHUP
	c.pendingHUP = false
	cb := f.onHUP
	f.mu.Unlock()
	if hup && cb != nil {
		cb()
	}
}

// hupMaster is the kernel's side of a SIGHUP sent to pid by pidfd from
// outside the Engine (D-15, test-strategy.md; TC-139), which the tests'
// recording signal calls once the identity re-check passed. It is not an
// Engine request: it records nothing and changes neither State nor
// RestartCount.
//   - ESRCH, and no onHUP, when the container is not running (stopped,
//     exited, restarting) or pid is not its State.Pid: there is no such
//     process to signal;
//   - while the container is paused the frozen master holds the HUP: onHUP
//     runs once, on the next unpause, as for the Engine's kill of the same
//     frozen task (kill-paused.txt, A-52). A second HUP while it is held
//     coalesces with the first, as a pending standard signal does;
//   - otherwise onHUP runs at once, before hupMaster returns.
func (f *fakeEngine) hupMaster(pid int) error {
	f.mu.Lock()
	f.settle()
	c := f.ctr
	switch {
	case c == nil || c.pid <= 0 || pid != c.pid || (c.status != "running" && c.status != "paused"):
		f.mu.Unlock()
		return syscall.ESRCH
	case c.status == "paused":
		c.pendingHUP = true
		f.mu.Unlock()
		return nil
	}
	cb := f.onHUP
	f.mu.Unlock()
	if cb != nil {
		cb()
	}
	return nil
}

// setStatus forces a state the Engine reaches on its own (dead, removing).
func (f *fakeEngine) setStatus(s string) {
	defer f.lock()()
	f.settle()
	f.ctr.status = s
	if s != "running" && s != "paused" && s != "restarting" {
		f.ctr.pid = 0
	}
}

// removeContainer drops the container, as `docker rm` would.
func (f *fakeEngine) removeContainer() {
	defer f.lock()()
	if f.ctr != nil {
		f.gone = append(f.gone, f.ctr)
	}
	f.ctr = nil
}

// replace mirrors docker/standalone.go: the old container is renamed to
// /nginx-old-<12 hex>, then a new /nginx with a fresh ID is created and
// started (A-15).
func (f *fakeEngine) replace() {
	defer f.lock()()
	if old := f.ctr; old != nil {
		old.name = "/nginx-old-" + old.id[:12]
		f.gone = append(f.gone, old)
	}
	c := f.newCtr(fakeRandomID(), "/nginx")
	f.ctr = c
	f.doStart(c)
}

func (f *fakeEngine) setHang(on bool)                 { defer f.lock()(); f.hang = on }
func (f *fakeEngine) hangPath(p string)               { defer f.lock()(); f.hangPaths = append(f.hangPaths, p) }
func (f *fakeEngine) failWith5xx(p string, eff bool)  { defer f.lock()(); f.fail5xx[p] = eff }
func (f *fakeEngine) dropAfterEffect(p string)        { defer f.lock()(); f.drops = append(f.drops, p) }
func (f *fakeEngine) delay(p string, d time.Duration) { defer f.lock()(); f.delays[p] = d }
func (f *fakeEngine) setOnHUP(fn func())              { defer f.lock()(); f.onHUP = fn }
func (f *fakeEngine) setExecHook(h func(*fakeExecRun) int) {
	defer f.lock()()
	f.execHook = h
}
func (f *fakeEngine) inspectRunningOnce()           { defer f.lock()(); f.runningOnce = true }
func (f *fakeEngine) setNginx(containerPath string) { defer f.lock()(); f.nginx = containerPath }

// setInspectEdit makes edit change every later inspect answer, on the
// request's goroutine (nil stops it).
func (f *fakeEngine) setInspectEdit(edit func(m map[string]any)) {
	defer f.lock()()
	f.inspectEdit = edit
}

// editInspectState applies edit to an inspect answer's State.
func editInspectState(m map[string]any, edit func(st *container.State)) {
	st := m["State"].(container.State)
	edit(&st)
	m["State"] = st
}

// useFakeNginx makes the exec hook run fakenginx (installed at bin, beside
// its sidecar) for the container's nginx.
func (f *fakeEngine) useFakeNginx(bin string) { defer f.lock()(); f.nginxBin = bin }

// declareDenied declares that the test expects n strictness denials.
func (f *fakeEngine) declareDenied(n int) { defer f.lock()(); f.declare = n }

func (f *fakeEngine) Calls() []fakeEngineCall { defer f.lock()(); return slices.Clone(f.calls) }

func (f *fakeEngine) Denied() []fakeEngineCall { defer f.lock()(); return slices.Clone(f.denied) }

func (f *fakeEngine) Pings() int { defer f.lock()(); return f.pings }

// mutating returns the POST calls: start, stop, restart, kill, exec create
// and exec start.
func (f *fakeEngine) mutating() []fakeEngineCall {
	var m []fakeEngineCall
	for _, c := range f.Calls() {
		if c.Method == http.MethodPost {
			m = append(m, c)
		}
	}
	return m
}

func (f *fakeEngine) OpenStreams() (execs, logs int64) { return f.openExecs.Load(), f.openLogs.Load() }

// --- strictness and stream cleanups ---

func (f *fakeEngine) checkDenied() {
	f.mu.Lock()
	d, n := slices.Clone(f.denied), f.declare
	f.mu.Unlock()
	if len(d) != n {
		var b strings.Builder
		for _, c := range d {
			fmt.Fprintf(&b, "\n  %s %s %s", c.Method, c.Path, c.Body)
		}
		f.t.Errorf("fake Engine: %d strictness denials, %d declared:%s", len(d), n, b.String())
	}
}

// checkStreams fails the test while a hijacked exec connection or a log
// stream is still open, after a 1 s drain (F9).
func (f *fakeEngine) checkStreams() {
	deadline := time.Now().Add(time.Second)
	for {
		e, l := f.OpenStreams()
		if e == 0 && l == 0 {
			return
		}
		if time.Now().After(deadline) {
			f.t.Errorf("fake Engine: %d exec streams and %d log streams still open: the client did not close them", e, l)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *fakeEngine) shutdown() {
	close(f.quit)
	f.conns.Range(func(k, _ any) bool { _ = k.(net.Conn).Close(); return true })
	_ = f.srv.Close()
	f.hijacked.Wait()
}

// --- the state machine ---

// settle advances the container's model to now. Caller holds mu.
func (f *fakeEngine) settle() {
	c := f.ctr
	if c == nil {
		return
	}
	now := f.now().UTC()
	switch c.model.kind {
	case "exitsOnStart":
		if c.status == "running" && !c.exited && !now.Before(c.runStart.Add(c.model.after)) {
			c.exited = true
			c.status, c.exitCode, c.pid = "exited", c.model.code, 0
			c.finishedAt = c.runStart.Add(c.model.after)
			if c.model.emerg != "" {
				c.logs = append(c.logs, fakeLogLine{stream: 2, text: c.model.emerg})
			}
		}
	case "crashLoop":
		if c.status != "running" && c.status != "restarting" {
			return
		}
		// Run k starts at s and ends at s+runFor; the restart after it
		// waits backoff*2^k (Docker's doubling from the first backoff).
		// RestartCount counts up when the container enters restarting, and
		// StartedAt changes when it runs again (inspect-crashloop.jsonl).
		s := c.runStart
		var prevEnd time.Time
		for k := 0; ; k++ {
			end := s.Add(c.model.runFor)
			if now.Before(end) {
				c.status, c.restartCount, c.startedAt, c.pid, c.exitCode = "running", c.rcBase+k, s, c.pidBase+k, 0
				if k > 0 {
					c.finishedAt = prevEnd
				}
				return
			}
			next := end.Add(c.model.backoff << k)
			if now.Before(next) {
				c.status, c.restartCount, c.startedAt, c.finishedAt = "restarting", c.rcBase+k+1, s, end
				c.pid, c.exitCode = 0, 1
				return
			}
			prevEnd, s = end, next
		}
	}
}

// doStart starts c now. Caller holds mu.
func (f *fakeEngine) doStart(c *fakeCtr) {
	now := f.now().UTC()
	c.status, c.exitCode, c.oomKilled, c.exited = "running", 0, false, false
	c.startedAt, c.runStart, c.rcBase = now, now, c.restartCount
	c.pid = f.nextPid
	c.pidBase = f.nextPid
	f.nextPid += 1000 // room for a crash loop's later runs
}

// doStop stops c: nginx exits 0 on Docker's SIGQUIT stop signal
// (inspect-exited-0.json). Caller holds mu.
func (f *fakeEngine) doStop(c *fakeCtr) {
	c.status, c.pid, c.exitCode, c.pendingHUP = "exited", 0, 0, false
	c.finishedAt = f.now().UTC()
}

// running is the Engine's State.Running: true while running, paused or
// restarting (moby daemon/container/state.go SetRestarting).
func (c *fakeCtr) running() bool {
	return c.status == "running" || c.status == "paused" || c.status == "restarting"
}

// --- the HTTP side ---

func (f *fakeEngine) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_ping" {
		f.mu.Lock()
		f.pings++
		hang := f.hang
		f.mu.Unlock()
		if hang {
			f.block(r)
			return
		}
		w.Header().Set("Api-Version", fakeAPIVersion)
		w.Header().Set("Ostype", "linux")
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, "OK")
		}
		return
	}
	m := fakeVersioned.FindStringSubmatch(r.URL.Path)
	if m == nil {
		fakeError(w, http.StatusNotFound, "page not found")
		return
	}
	body, _ := io.ReadAll(r.Body)
	call := fakeEngineCall{Method: r.Method, Path: m[1], Query: r.URL.Query(), Body: body}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	hang := f.hang || f.matches(f.hangPaths, call.Path)
	d := f.delays[f.match(slices.Collect(maps.Keys(f.delays)), call.Path)]
	f.mu.Unlock()
	if hang {
		f.block(r)
		return
	}
	if d > 0 {
		select {
		case <-time.After(d):
		case <-r.Context().Done():
			return
		case <-f.quit:
			return
		}
	}
	w.Header().Set("Api-Version", fakeAPIVersion)
	f.route(w, r, call)
}

func (f *fakeEngine) block(r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-f.quit:
	}
}

func (f *fakeEngine) matches(paths []string, p string) bool { return f.match(paths, p) != "" }

func (f *fakeEngine) match(paths []string, p string) string {
	for _, s := range paths {
		if strings.HasSuffix(p, s) {
			return s
		}
	}
	return ""
}

func (f *fakeEngine) deny(w http.ResponseWriter, call fakeEngineCall, status int, why string) {
	f.mu.Lock()
	f.denied = append(f.denied, call)
	f.mu.Unlock()
	fakeError(w, status, "fake Engine: denied: "+why)
}

func fakeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
}

func fakeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

var (
	fakeCtrPath  = regexp.MustCompile(`^/containers/([^/]+)/([a-z]+)$`)
	fakeExecPath = regexp.MustCompile(`^/exec/([^/]+)/(start|json)$`)
)

func (f *fakeEngine) route(w http.ResponseWriter, r *http.Request, call fakeEngineCall) {
	if call.Path == "/info" && r.Method == http.MethodGet {
		f.mu.Lock()
		sec := slices.Clone(f.security)
		f.mu.Unlock()
		fakeJSON(w, http.StatusOK, map[string]any{"ServerVersion": "29.2.1", "SecurityOptions": sec})
		return
	}
	if m := fakeExecPath.FindStringSubmatch(call.Path); m != nil {
		switch {
		case m[2] == "start" && r.Method == http.MethodPost:
			f.execStart(w, r, call, m[1])
			return
		case m[2] == "json" && r.Method == http.MethodGet:
			f.execInspect(w, m[1])
			return
		}
	}
	if m := fakeCtrPath.FindStringSubmatch(call.Path); m != nil {
		ref, op := m[1], m[2]
		switch {
		case op == "json" && r.Method == http.MethodGet:
			f.inspect(w, r, call, ref)
			return
		case op == "logs" && r.Method == http.MethodGet:
			f.logs(w, call, ref)
			return
		case op == "archive" && r.Method == http.MethodHead:
			f.stat(w, call, ref)
			return
		case op == "exec" && r.Method == http.MethodPost:
			f.execCreate(w, call, ref)
			return
		case (op == "start" || op == "stop" || op == "restart" || op == "kill") && r.Method == http.MethodPost:
			f.lifecycle(w, r, call, ref, op)
			return
		}
	}
	f.deny(w, call, http.StatusNotImplemented, "not an engineAPI endpoint (OOS-1)")
}

// lookup finds the container by name (with or without the leading slash)
// or full ID. Caller holds mu.
func (f *fakeEngine) lookup(ref string) *fakeCtr {
	c := f.ctr
	if c != nil && (ref == c.id || "/"+strings.TrimPrefix(ref, "/") == c.name) {
		return c
	}
	for _, g := range f.gone {
		if strings.HasPrefix(g.name, "/nginx-old-") && (ref == g.id || "/"+strings.TrimPrefix(ref, "/") == g.name) {
			return g
		}
	}
	return nil
}

func (f *fakeEngine) inspect(w http.ResponseWriter, r *http.Request, call fakeEngineCall, ref string) {
	f.mu.Lock()
	f.settle()
	// An inspect is a read: fail5xx answers 500 and dropAfterEffect closes
	// the connection with no answer, with no effect either way (TC-71).
	_, fail := f.fail5xx[f.match(slices.Collect(maps.Keys(f.fail5xx)), call.Path)]
	drop := f.matches(f.drops, call.Path)
	if fail || drop {
		f.mu.Unlock()
		if drop {
			f.dropConn(w)
			return
		}
		fakeError(w, http.StatusInternalServerError, "fake Engine: injected failure")
		return
	}
	c := f.lookup(ref)
	if c == nil {
		f.mu.Unlock()
		fakeError(w, http.StatusNotFound, "No such container: "+ref)
		return
	}
	m := f.inspectBody(c)
	edit := f.inspectEdit
	f.mu.Unlock()
	if edit != nil {
		edit(m)
	}
	fakeJSON(w, http.StatusOK, m)
}

func fakeTime(t time.Time) string {
	if t.IsZero() {
		return "0001-01-01T00:00:00Z"
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// inspectBody is the captured running container with this container's
// identity, configuration and state. Caller holds mu.
func (f *fakeEngine) inspectBody(c *fakeCtr) map[string]any {
	m := fakeTemplate(f.t)
	m["Id"] = c.id
	m["Name"] = c.name
	m["Created"] = fakeTime(c.created)
	m["RestartCount"] = c.restartCount
	m["Mounts"] = c.mounts
	cfg := m["Config"].(map[string]any)
	cfg["Hostname"] = c.hostname
	cfg["Env"] = c.env
	cfg["Tty"] = c.tty
	delete(cfg, "StopTimeout")
	if c.stopTimeout != nil {
		cfg["StopTimeout"] = *c.stopTimeout
	}
	hc := m["HostConfig"].(map[string]any)
	hc["UsernsMode"] = c.usernsMode
	if c.model.kind == "crashLoop" {
		hc["RestartPolicy"] = map[string]any{"Name": "unless-stopped", "MaximumRetryCount": 0}
	}
	var ids []string
	for _, x := range f.execs {
		if x.ctr == c && x.running {
			ids = append(ids, x.id)
		}
	}
	m["ExecIDs"] = ids
	m["State"] = container.State{
		Status:     container.ContainerState(c.status),
		Running:    c.running(),
		Paused:     c.status == "paused",
		Restarting: c.status == "restarting",
		OOMKilled:  c.oomKilled,
		Dead:       c.status == "dead",
		Pid:        c.pid,
		ExitCode:   c.exitCode,
		StartedAt:  fakeTime(c.startedAt),
		FinishedAt: fakeTime(c.finishedAt),
	}
	return m
}

// lifecycle is start, stop, restart and kill, with the Engine's answers
// and the fail5xx and dropAfterEffect hooks.
func (f *fakeEngine) lifecycle(w http.ResponseWriter, r *http.Request, call fakeEngineCall, ref, op string) {
	if op == "kill" {
		if sig := call.Query.Get("signal"); sig != "HUP" && sig != "SIGHUP" {
			f.deny(w, call, http.StatusBadRequest, "kill with signal "+strconv.Quote(sig)+", not HUP (CON-4)")
			return
		}
	}
	f.mu.Lock()
	f.settle()
	failEff, fail := f.fail5xx[f.match(slices.Collect(maps.Keys(f.fail5xx)), call.Path)]
	drop := f.matches(f.drops, call.Path)
	c := f.lookup(ref)
	if c == nil {
		f.mu.Unlock()
		fakeError(w, http.StatusNotFound, "No such container: "+ref)
		return
	}
	if fail && !failEff {
		f.mu.Unlock()
		fakeError(w, http.StatusInternalServerError, "fake Engine: injected failure before any effect")
		return
	}
	status, msg, hup := f.apply(c, ref, op)
	cb := f.onHUP
	f.mu.Unlock()
	if hup && cb != nil {
		cb() // before the answer, as an accepted kill is
	}
	switch {
	case drop && status < 300:
		f.dropConn(w)
	case fail:
		fakeError(w, http.StatusInternalServerError, "fake Engine: injected failure after the effect")
	case msg != "":
		fakeError(w, status, msg)
	default:
		w.WriteHeader(status)
	}
}

// apply is the effect of op on c and the Engine's answer: the status, an
// error message, and whether a HUP reaches nginx now. Caller holds mu.
func (f *fakeEngine) apply(c *fakeCtr, ref, op string) (int, string, bool) {
	switch op {
	case "start":
		// moby daemon/start.go validateState: paused first, then running
		// (restarting counts as running: start-restarting.txt), then dead.
		switch {
		case c.status == "paused":
			return http.StatusConflict, "cannot start a paused container, try unpause instead", false
		case c.running():
			return http.StatusNotModified, "", false
		case c.status == "dead" || c.status == "removing":
			return http.StatusConflict, "container is marked for removal and cannot be started", false
		}
		f.doStart(c)
		return http.StatusNoContent, "", false
	case "stop":
		if !c.running() {
			return http.StatusNotModified, "", false
		}
		f.doStop(c)
		return http.StatusNoContent, "", false
	case "restart":
		if c.status == "dead" || c.status == "removing" {
			return http.StatusConflict, "container is marked for removal and cannot be started", false
		}
		if c.running() {
			f.doStop(c)
		}
		f.doStart(c) // the answer follows the new State.Pid
		return http.StatusNoContent, "", false
	case "kill":
		switch {
		case c.status == "paused":
			// The Engine signals a frozen task: 204 (kill-paused.txt). nginx
			// sees the HUP when it is thawed.
			c.pendingHUP = true
			return http.StatusNoContent, "", false
		case c.status != "running":
			return http.StatusConflict, fmt.Sprintf("cannot kill container: %s: container %s is not running", ref, c.id), false
		}
		return http.StatusNoContent, "", true
	}
	return http.StatusNotImplemented, "unknown operation", false
}

// dropConn closes the connection with no status line, after the effect
// (F6): moby wraps that in errConnectionFailed, as it does a refused dial.
func (f *fakeEngine) dropConn(w http.ResponseWriter) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		f.t.Errorf("fake Engine: hijack: %v", err)
		return
	}
	_ = conn.Close()
}

// execCreate checks CON-4 and FR-6, then the container's state, as moby
// daemon/exec.go getActiveContainer does: not running, paused, restarting.
func (f *fakeEngine) execCreate(w http.ResponseWriter, call fakeEngineCall, ref string) {
	var req container.ExecCreateRequest
	if err := json.Unmarshal(call.Body, &req); err != nil {
		fakeError(w, http.StatusBadRequest, err.Error())
		return
	}
	f.mu.Lock()
	f.settle()
	nginx := f.nginx
	c := f.lookup(ref)
	f.mu.Unlock()
	switch {
	case len(req.Cmd) != 2 || req.Cmd[0] != nginx || (req.Cmd[1] != "-t" && req.Cmd[1] != "-v"):
		f.deny(w, call, http.StatusBadRequest, fmt.Sprintf("exec Cmd %q is not [%s -t|-v] (CON-4)", req.Cmd, nginx))
		return
	case req.Tty || req.AttachStdin || req.User != "0" || req.WorkingDir != "/":
		f.deny(w, call, http.StatusBadRequest, fmt.Sprintf("exec Tty %v, AttachStdin %v, User %q, WorkingDir %q (FR-6)",
			req.Tty, req.AttachStdin, req.User, req.WorkingDir))
		return
	case c == nil:
		fakeError(w, http.StatusNotFound, "No such container: "+ref)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case !c.running():
		fakeError(w, http.StatusConflict, fmt.Sprintf("container %s is not running", c.id))
		return
	case c.status == "paused":
		fakeError(w, http.StatusConflict, fmt.Sprintf("Container %s is paused, unpause the container before exec", ref))
		return
	case c.status == "restarting":
		fakeError(w, http.StatusConflict, fmt.Sprintf("Container %s is restarting, wait until the container is running", c.id))
		return
	}
	x := &fakeExec{id: fakeRandomID(), ctr: c, cmd: req.Cmd, user: req.User,
		env: fakeExecEnv(c.env, c.hostname, req.Tty, req.Env, req.User), runningOnce: f.runningOnce}
	f.execs[x.id] = x
	fakeJSON(w, http.StatusCreated, map[string]string{"Id": x.id})
}

// fakeExecEnv is the environment the Engine gives an exec's process:
// moby's CreateDaemonEnvironment (PATH, HOSTNAME, TERM with a TTY, then
// Config.Env by ReplaceOrAppendEnvValues), the exec's own Env by
// ReplaceOrAppendEnvValues, where a bare NAME unsets it (moby
// docker-v29.2.1 daemon/exec.go:143, daemon/container/container.go:805,
// daemon/container/env.go:9), and HOME from the user's passwd entry when
// still unset, which runc adds (exec-env-bare-names.json reads it back as
// HOME=/root for user 0).
func fakeExecEnv(cfgEnv []string, hostname string, tty bool, execEnv []string, user string) []string {
	env := []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOSTNAME=" + hostname}
	if tty {
		env = append(env, "TERM=xterm")
	}
	env = fakeReplaceOrAppend(env, cfgEnv)
	env = fakeReplaceOrAppend(env, execEnv)
	if !slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, "HOME=") }) {
		home := "/root"
		if user != "" && user != "0" && user != "root" {
			home = "/"
		}
		env = append(env, "HOME="+home)
	}
	return env
}

// fakeReplaceOrAppend is moby's ReplaceOrAppendEnvValues.
func fakeReplaceOrAppend(defaults, overrides []string) []string {
	defaults = slices.Clone(defaults)
	cache := make(map[string]int, len(defaults))
	for i, e := range defaults {
		k, _, _ := strings.Cut(e, "=")
		cache[k] = i
	}
	for _, v := range overrides {
		k, _, ok := strings.Cut(v, "=")
		if !ok {
			if i, exists := cache[v]; exists {
				defaults[i] = ""
			}
			continue
		}
		if i, exists := cache[k]; exists {
			defaults[i] = v
		} else {
			defaults = append(defaults, v)
		}
	}
	return slices.DeleteFunc(defaults, func(e string) bool { return e == "" })
}

func fakeRandomID() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// hijack takes over the connection for a raw stream, writes the status
// line and headers, and counts it open until the client closes it (the
// server reads EOF). The returned stop is closed then.
func (f *fakeEngine) hijack(w http.ResponseWriter, status string, header []string, open *atomic.Int64) (net.Conn,
	<-chan struct{}, bool) {
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		f.t.Errorf("fake Engine: hijack: %v", err)
		return nil, nil, false
	}
	f.conns.Store(conn, struct{}{})
	open.Add(1)
	f.hijacked.Add(1)
	_, _ = io.WriteString(conn, status+"\r\n"+strings.Join(header, "\r\n")+"\r\n\r\n")
	stop := make(chan struct{})
	go func() {
		defer f.hijacked.Done()
		_, _ = io.Copy(io.Discard, rw.Reader)
		open.Add(-1)
		close(stop)
		_ = conn.Close()
		f.conns.Delete(conn)
	}()
	return conn, stop, true
}

// frameWriter writes stdcopy frames (the 8-byte header) on one stream.
type frameWriter struct {
	mu     *sync.Mutex
	w      io.Writer
	stream byte
	raw    bool // a TTY: no framing
}

func (fw frameWriter) Write(p []byte) (int, error) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if fw.raw {
		return fw.w.Write(p)
	}
	hdr := [8]byte{fw.stream}
	binary.BigEndian.PutUint32(hdr[4:], uint32(len(p)))
	if _, err := fw.w.Write(append(hdr[:], p...)); err != nil {
		return 0, err
	}
	return len(p), nil
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

// execStart is the hijacked exec stream: 101 when the client asks for the
// upgrade, as moby's ExecAttach does (exec-start-upgrade.txt), then the
// process's stdout and stderr as frames. The exit code is not in the
// stream: only ExecInspect has it.
func (f *fakeEngine) execStart(w http.ResponseWriter, r *http.Request, call fakeEngineCall, id string) {
	f.mu.Lock()
	x := f.execs[id]
	hook := f.execHook
	if x != nil && x.started {
		f.mu.Unlock()
		fakeError(w, http.StatusConflict, "Error: Exec command "+id+" is already running")
		return
	}
	if x != nil {
		x.started, x.running = true, true
	}
	f.mu.Unlock()
	if x == nil {
		fakeError(w, http.StatusNotFound, "No such exec instance: "+id)
		return
	}
	status := "HTTP/1.1 200 OK"
	header := []string{"Content-Type: application/vnd.docker.raw-stream", "Api-Version: " + fakeAPIVersion}
	if strings.EqualFold(r.Header.Get("Upgrade"), "tcp") {
		status = "HTTP/1.1 101 UPGRADED"
		header = []string{"Content-Type: application/vnd.docker.multiplexed-stream", "Connection: Upgrade",
			"Upgrade: tcp", "Api-Version: " + fakeAPIVersion}
	}
	conn, stop, ok := f.hijack(w, status, header, &f.openExecs)
	if !ok {
		return
	}
	mu := &sync.Mutex{}
	run := &fakeExecRun{Argv: x.cmd, Env: x.env, Stdout: frameWriter{mu: mu, w: conn, stream: 1},
		Stderr: frameWriter{mu: mu, w: conn, stream: 2}, Stop: fakeAnyClosed(stop, f.quit),
		SetPid: func(pid int) { defer f.lock()(); x.pid = pid }}
	code := hook(run)
	f.mu.Lock()
	x.running, x.done, x.exitCode = false, true, code
	f.mu.Unlock()
	closeWrite(conn)
}

func fakeAnyClosed(a, b <-chan struct{}) <-chan struct{} {
	c := make(chan struct{})
	go func() {
		select {
		case <-a:
		case <-b:
		}
		close(c)
	}()
	return c
}

func (f *fakeEngine) execInspect(w http.ResponseWriter, id string) {
	f.mu.Lock()
	x := f.execs[id]
	if x == nil {
		f.mu.Unlock()
		fakeError(w, http.StatusNotFound, "No such exec instance: "+id)
		return
	}
	running := x.running
	if x.done && x.runningOnce {
		x.runningOnce = false
		running = true
	}
	var code *int
	if !running && x.done {
		c := x.exitCode
		code = &c
	}
	privileged := false
	resp := container.ExecInspectResponse{ID: x.id, Running: running, ExitCode: code, ContainerID: x.ctr.id,
		Pid: x.pid, OpenStdout: true, OpenStderr: true, ProcessConfig: &container.ExecProcessConfig{
			Entrypoint: x.cmd[0], Arguments: x.cmd[1:], User: x.user, Privileged: &privileged}}
	f.mu.Unlock()
	fakeJSON(w, http.StatusOK, resp)
}

// logs is the container's log, framed unless Config.Tty, honouring tail
// (logs-emerg.bin). It is a raw stream counted open until the client
// closes it.
func (f *fakeEngine) logs(w http.ResponseWriter, call fakeEngineCall, ref string) {
	f.mu.Lock()
	f.settle()
	c := f.lookup(ref)
	if c == nil {
		f.mu.Unlock()
		fakeError(w, http.StatusNotFound, "No such container: "+ref)
		return
	}
	lines, tty := slices.Clone(c.logs), c.tty
	f.mu.Unlock()
	q := call.Query
	var keep []fakeLogLine
	for _, l := range lines {
		if (l.stream == 1 && q.Get("stdout") == "1") || (l.stream == 2 && q.Get("stderr") == "1") {
			keep = append(keep, l)
		}
	}
	if n, err := strconv.Atoi(q.Get("tail")); err == nil && n >= 0 && n < len(keep) {
		keep = keep[len(keep)-n:]
	}
	ctype := "application/vnd.docker.multiplexed-stream"
	if tty {
		ctype = "application/vnd.docker.raw-stream"
	}
	conn, _, ok := f.hijack(w, "HTTP/1.1 200 OK", []string{"Content-Type: " + ctype, "Api-Version: " + fakeAPIVersion,
		"Connection: close"}, &f.openLogs)
	if !ok {
		return
	}
	mu := &sync.Mutex{}
	for _, l := range keep {
		_, _ = frameWriter{mu: mu, w: conn, stream: l.stream, raw: tty}.Write([]byte(l.text))
	}
	closeWrite(conn)
}

// stat answers ContainerStatPath with the X-Docker-Container-Path-Stat
// header, with lstat semantics: a symlink reports ModeSymlink.
func (f *fakeEngine) stat(w http.ResponseWriter, call fakeEngineCall, ref string) {
	f.mu.Lock()
	c := f.lookup(ref)
	var st container.PathStat
	var found bool
	if c != nil {
		st, found = c.stats[call.Query.Get("path")]
	}
	f.mu.Unlock()
	if c == nil || !found {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if st.Mtime.IsZero() {
		st.Mtime = time.Date(2026, 11, 19, 19, 20, 33, 0, time.UTC)
	}
	b, _ := json.Marshal(st)
	w.Header().Set("X-Docker-Container-Path-Stat", base64.StdEncoding.EncodeToString(b))
	w.WriteHeader(http.StatusOK)
}

// runFakeNginx is the default exec hook: fakenginx as a real host
// subprocess, with the merged environment and cwd /, its real exit code
// reported by ExecInspect and its PID while it runs.
func (f *fakeEngine) runFakeNginx(r *fakeExecRun) int {
	f.mu.Lock()
	bin := f.nginxBin
	f.mu.Unlock()
	if bin == "" {
		f.t.Errorf("fake Engine: an exec of %q with no fakenginx installed (useFakeNginx)", r.Argv)
		return 126
	}
	cmd := exec.Command(bin, r.Argv[1:]...)
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = r.Env, "/", r.Stdout, r.Stderr
	if err := cmd.Start(); err != nil {
		f.t.Errorf("fake Engine: exec %s: %v", bin, err)
		return 126
	}
	r.SetPid(cmd.Process.Pid)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return fakeExitCode(err)
	case <-r.Stop:
		_ = cmd.Process.Kill()
		return fakeExitCode(<-done)
	}
}

func fakeExitCode(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		if c := ee.ExitCode(); c >= 0 {
			return c
		}
		return 137
	}
	return 126
}

// fakeHangExec is an exec hook that runs until the stream is closed.
func fakeHangExec(r *fakeExecRun) int {
	r.SetPid(os.Getpid())
	<-r.Stop
	return 137
}

// fakeRaw sends one request to the fake's socket without the moby client,
// for the status codes and raw bodies the client hides (304, header
// fields).
func fakeRaw(t testing.TB, socket, method, path string, body io.Reader) (*http.Response, []byte) {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}}, Timeout: 10 * time.Second}
	req, err := http.NewRequest(method, "http://example.com"+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(bufio.NewReader(resp.Body))
	if err != nil {
		t.Fatal(err)
	}
	return resp, b
}
