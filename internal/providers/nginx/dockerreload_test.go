// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Tests of planning/nginx-docker-runtime/test-cases.md TC-59, TC-68 to
// TC-71, TC-137, TC-139, TC-140, TC-E9 and TC-ERR24 to TC-ERR31 (WI 4.2):
// reload, the toggles and enabled-site writes in docker mode, with
// rollback. The reload is a SIGHUP by pidfd to the master WI 4.1
// identifies (D-15). The env is built by newDockerEnv on the fake Engine of
// WI 2.1, driven through the real moby client; its signal is the recording
// one, which hands the HUP to the fake's hupMaster (the kernel's side), and
// its /proc is a fake ProcReader that replays captured reload sequences
// (testdata/reload) with the docker master's title (WI 1.4's
// proc-master.txt). TC-114 was retired by WI 4.2 (D-15): its stub is gone.

package nginx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/mauktik/nexus/internal/config"
	"github.com/mauktik/nexus/internal/problem"
	"github.com/mauktik/nexus/internal/providers/nginx/spec"
)

// The reload captures the docker reload tests replay: one nginx applies,
// one keeps its previous configuration (testdata/reload/README.md).
const (
	capValid    = "alpine-valid.jsonl"
	capRejected = "alpine-bind-rejected.jsonl"
)

// event is one entry of a reload test's timeline: an Engine call the
// client made ("engine"), a call of the recording signal ("signal"), or a
// read of the fake ProcReader ("proc").
type event struct {
	kind     string
	name     string // inspect, exec-create, exec-start, exec-inspect, …; the ProcReader method; SIGHUP
	ref      string
	pid      int
	sent     time.Time
	answered time.Time
	deadline time.Time // the call's ctx.Deadline(), zero when it has none
	extra    bool      // made by the recording engine itself (TC-59's injectExtra)
	err      error
	same     error // signal: what same() returned
}

// timeline is the one ordered record of a test's events.
type timeline struct {
	mu sync.Mutex
	ev []event
}

func (l *timeline) add(e event) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ev = append(l.ev, e)
	return len(l.ev) - 1
}

func (l *timeline) set(i int, edit func(*event)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	edit(&l.ev[i])
}

func (l *timeline) events() []event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.ev)
}

// of is the events of kind, and of name when name is not "".
func (l *timeline) of(kind, name string) []event {
	var out []event
	for _, e := range l.events() {
		if e.kind == kind && (name == "" || e.name == name) {
			out = append(out, e)
		}
	}
	return out
}

// lineEngine is the test-only recording engineAPI (test-strategy.md; N-8):
// it wraps the shared dockerTarget's eng after newDockerEnv, so it sees
// every Engine call of the operation, ExecAttach included, and logs each
// into the timeline with its ctx.Deadline(). before runs before a call is
// forwarded, with the fake's path of the call: the tests arm the fake's
// failures there. delay, when set, is how long the fake delays the answer
// to the call (TC-59). inject names the identifications (1, 2) before
// which it makes one extra inspect of the container on a fresh
// stateTimeout context, the pre-fix shape (TC-59's negative controls):
// before identification 1 when the env is built, before identification 2
// when the second test's last ExecInspect returns. Either way the extra
// inspect is made before the identification's own context exists, as the
// pre-fix requireRunning and rollback re-inspect were.
type lineEngine struct {
	engineAPI
	f      *fakeEngine
	line   *timeline
	before func(e event, path string)
	delay  func(e event, n int) time.Duration
	inject map[int]bool
	state  time.Duration
}

func (r *lineEngine) forward(ctx context.Context, name, ref, path string, call func() error) {
	e := event{kind: "engine", name: name, ref: ref, sent: time.Now()}
	e.deadline, _ = ctx.Deadline()
	n := 0
	if name == "inspect" {
		n = r.inspectsSoFar() + 1
	}
	if r.before != nil {
		r.before(e, path)
	}
	r.setDelay(e, n, path)
	i := r.line.add(e)
	err := call()
	r.line.set(i, func(e *event) { e.answered, e.err = time.Now(), err })
}

// inspectsSoFar counts the inspects forwarded for the code, not the extras.
func (r *lineEngine) inspectsSoFar() int {
	n := 0
	for _, e := range r.line.of("engine", "inspect") {
		if !e.extra {
			n++
		}
	}
	return n
}

func (r *lineEngine) setDelay(e event, n int, path string) {
	if r.delay == nil {
		return
	}
	d := r.delay(e, n)
	defer r.f.lock()()
	r.f.delays = map[string]time.Duration{}
	if d > 0 {
		r.f.delays[path] = d
	}
}

// extraInspect is TC-59's injected inspect of ref on a fresh stateTimeout
// context, recorded like any call: the pre-fix shape, a separate
// full-budget inspect just before an identification step.
func (r *lineEngine) extraInspect(ref string) {
	path := "/containers/" + ref + "/json"
	xctx, cancel := context.WithTimeout(context.Background(), r.state)
	defer cancel()
	x := event{kind: "engine", name: "inspect", ref: ref, sent: time.Now(), extra: true}
	x.deadline, _ = xctx.Deadline()
	r.setDelay(x, 0, path)
	i := r.line.add(x)
	_, err := r.engineAPI.ContainerInspect(xctx, ref, client.ContainerInspectOptions{})
	r.line.set(i, func(e *event) { e.answered, e.err = time.Now(), err })
}

func (r *lineEngine) ContainerInspect(ctx context.Context, id string, o client.ContainerInspectOptions) (
	client.ContainerInspectResult, error) {
	path := "/containers/" + id + "/json"
	var res client.ContainerInspectResult
	var err error
	r.forward(ctx, "inspect", id, path, func() error {
		res, err = r.engineAPI.ContainerInspect(ctx, id, o)
		return err
	})
	return res, err
}

func (r *lineEngine) ExecCreate(ctx context.Context, id string, o client.ExecCreateOptions) (client.ExecCreateResult,
	error) {
	var res client.ExecCreateResult
	var err error
	r.forward(ctx, "exec-create", id, "/containers/"+id+"/exec", func() error {
		res, err = r.engineAPI.ExecCreate(ctx, id, o)
		return err
	})
	return res, err
}

func (r *lineEngine) ExecAttach(ctx context.Context, id string, o client.ExecAttachOptions) (client.ExecAttachResult,
	error) {
	var res client.ExecAttachResult
	var err error
	r.forward(ctx, "exec-start", id, "/exec/"+id+"/start", func() error {
		res, err = r.engineAPI.ExecAttach(ctx, id, o)
		return err
	})
	return res, err
}

func (r *lineEngine) ExecInspect(ctx context.Context, id string, o client.ExecInspectOptions) (client.ExecInspectResult,
	error) {
	var res client.ExecInspectResult
	var err error
	r.forward(ctx, "exec-inspect", id, "/exec/"+id+"/json", func() error {
		res, err = r.engineAPI.ExecInspect(ctx, id, o)
		return err
	})
	// The second test has ended: identification 2, the rollback's, comes
	// next, and the pre-fix shape inspected once more before it.
	if err == nil && !res.Running && r.inject[2] && len(r.line.of("engine", "exec-create")) == 2 {
		ins := r.line.of("engine", "inspect")
		r.extraInspect(ins[len(ins)-1].ref)
	}
	return res, err
}

func (r *lineEngine) ContainerStart(ctx context.Context, id string, o client.ContainerStartOptions) (
	client.ContainerStartResult, error) {
	var res client.ContainerStartResult
	var err error
	r.forward(ctx, "start", id, "/containers/"+id+"/start", func() error {
		res, err = r.engineAPI.ContainerStart(ctx, id, o)
		return err
	})
	return res, err
}

func (r *lineEngine) ContainerStop(ctx context.Context, id string, o client.ContainerStopOptions) (
	client.ContainerStopResult, error) {
	var res client.ContainerStopResult
	var err error
	r.forward(ctx, "stop", id, "/containers/"+id+"/stop", func() error {
		res, err = r.engineAPI.ContainerStop(ctx, id, o)
		return err
	})
	return res, err
}

func (r *lineEngine) ContainerRestart(ctx context.Context, id string, o client.ContainerRestartOptions) (
	client.ContainerRestartResult, error) {
	var res client.ContainerRestartResult
	var err error
	r.forward(ctx, "restart", id, "/containers/"+id+"/restart", func() error {
		res, err = r.engineAPI.ContainerRestart(ctx, id, o)
		return err
	})
	return res, err
}

func (r *lineEngine) ContainerLogs(ctx context.Context, id string, o client.ContainerLogsOptions) (
	client.ContainerLogsResult, error) {
	var res client.ContainerLogsResult
	var err error
	r.forward(ctx, "logs", id, "/containers/"+id+"/logs", func() error {
		res, err = r.engineAPI.ContainerLogs(ctx, id, o)
		return err
	})
	return res, err
}

func (r *lineEngine) ContainerStatPath(ctx context.Context, id string, o client.ContainerStatPathOptions) (
	client.ContainerStatPathResult, error) {
	var res client.ContainerStatPathResult
	var err error
	r.forward(ctx, "stat", id, "/containers/"+id+"/archive", func() error {
		res, err = r.engineAPI.ContainerStatPath(ctx, id, o)
		return err
	})
	return res, err
}

// recSignal is the recording signal (test-strategy.md), injected as
// dockerEnv.signal in place of pidfdSignal. It logs (pid, sig) into the
// timeline, runs same(), and only when same passed calls the fake's
// hupMaster, the kernel's side of the send. beforeHUP, when set, runs after
// same passed and before hupMaster (the residual and ESRCH cases). It fails
// the test for any signal but SIGHUP (CON-4).
type recSignal struct {
	t         *testing.T
	f         *fakeEngine
	line      *timeline
	beforeHUP func(n int)
	calls     atomic.Int64
	// refuse, when set, is the kernel's refusal of the send: signal returns
	// it before the identity re-check, as pidfd_open or pidfd_send_signal
	// would (ENOSYS, EPERM, EACCES), shaped as pidfdError shapes it.
	refuse error
}

func (s *recSignal) signal(pid int, sig syscall.Signal, same func() error) error {
	if sig != syscall.SIGHUP {
		s.t.Errorf("the docker env sent signal %v to %d; only SIGHUP is a reload (CON-4)", sig, pid)
	}
	n := int(s.calls.Add(1))
	i := s.line.add(event{kind: "signal", name: sig.String(), pid: pid, sent: time.Now()})
	if s.refuse != nil {
		s.line.set(i, func(e *event) { e.err, e.answered = s.refuse, time.Now() })
		return s.refuse
	}
	err := same()
	var hup error
	if err == nil {
		if s.beforeHUP != nil {
			s.beforeHUP(n)
		}
		hup = s.f.hupMaster(pid)
	}
	s.line.set(i, func(e *event) { e.same, e.err, e.answered = err, hup, time.Now() })
	if err != nil {
		return err
	}
	return hup
}

// dockerProc is the fake ProcReader of the docker master (test-strategy.md,
// Fake ProcReader): the master is the fake Engine's State.Pid, with the
// title and exe link WI 1.4 read on a real container, in the container's
// PID namespace, and its workers replay one captured reload sequence per
// HUP, in lockstep with the fake's onHUP. Until the first HUP it shows the
// first capture's last scan before its reload. A HUP replays the next
// capture's scans after its reload, one per Snapshot, the last repeating.
// The first capture is replayed as captured (its master renumbered), so
// refVerify applies to it; a later one is re-based on the workers shown
// last, so its transition applies to the generation running now.
type dockerProc struct {
	t     *testing.T
	line  *timeline
	plan  []reloadCapture
	names []string

	mu     sync.Mutex
	master int
	title  string
	exe    map[int]string
	ns     map[int]string
	ticks  map[int]uint64 // StartTicks overrides
	extra  map[int]Proc
	cur    []map[int]Proc // the scans being replayed
	reads  int
	shown  map[int]Proc // the last snapshot returned
	hups   int
}

func newDockerProc(t *testing.T, line *timeline, master int, plan ...string) *dockerProc {
	t.Helper()
	exe, title := procMaster(t)
	p := &dockerProc{t: t, line: line, names: plan, master: master, title: title,
		exe: map[int]string{1: "/usr/lib/systemd/systemd", master: exe},
		ns:  map[int]string{1: ctrHostPIDNS, master: ctrMasterPIDNS}, ticks: map[int]uint64{},
		extra: map[int]Proc{}}
	for _, name := range plan {
		p.plan = append(p.plan, loadCapture(t, name))
	}
	fx := p.plan[0]
	p.cur = []map[int]Proc{p.remap(fx, fx.pre[len(fx.pre)-1], nil, 0)}
	return p
}

// remap is scan s of capture fx as the container shows it: the captured
// master is the fake's, with the docker title and fixed start ticks; the
// processes in workers take those PIDs and start ticks; every other PID
// is moved by offset.
func (p *dockerProc) remap(fx reloadCapture, s captureScan, workers map[int]Worker, offset int) map[int]Proc {
	p.t.Helper()
	capMaster := fx.header.MasterPID
	out := map[int]Proc{}
	for _, q := range snapshotOf(p.t, s) {
		switch w, ok := workers[q.PID]; {
		case q.PID == capMaster:
			q.PID, q.PPID, q.StartTicks, q.Title = p.master, 1, ctrMasterStart, p.title
		case ok:
			q.PID, q.StartTicks = w.PID, w.StartTicks
		default:
			q.PID += offset
		}
		if q.PPID == capMaster {
			q.PPID = p.master
		}
		if _, dup := out[q.PID]; dup || (q.PID == p.master && q.Title != p.title) {
			p.t.Fatalf("%s: pid %d is used twice once the master is %d", fx.header.Capture, q.PID, p.master)
		}
		out[q.PID] = q
	}
	return out
}

// hup is nginx's side of a delivered HUP: the next capture's scans after
// its reload start replaying.
func (p *dockerProc) hup() {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := min(p.hups, len(p.plan)-1)
	fx := p.plan[i]
	var workers map[int]Worker
	offset := 0
	if p.hups > 0 {
		// Re-base: the capture's generation before its reload is the one
		// running now, and its other processes get PIDs of their own.
		offset = 100000 * p.hups
		was := workersOf(Master{PID: fx.header.MasterPID}, snapshotOf(p.t, fx.pre[len(fx.pre)-1]))
		now := workersOf(Master{PID: p.master}, p.shown)
		if len(was) != len(now) {
			p.t.Fatalf("%s has %d workers before its reload, nginx has %d", fx.header.Capture, len(was), len(now))
		}
		workers = map[int]Worker{}
		for k, w := range was {
			workers[w.PID] = now[k]
		}
	}
	p.cur = nil
	for _, s := range fx.post {
		p.cur = append(p.cur, p.remap(fx, s, workers, offset))
	}
	p.reads = 0
	p.hups++
}

func (p *dockerProc) note(method string, pid int) {
	p.line.add(event{kind: "proc", name: method, pid: pid, sent: time.Now()})
}

func (p *dockerProc) Snapshot() (map[int]Proc, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.note("Snapshot", 0)
	s := p.cur[min(p.reads, len(p.cur)-1)]
	p.reads++
	p.shown = s
	out := maps.Clone(s)
	for pid, tk := range p.ticks {
		if q, ok := out[pid]; ok {
			q.StartTicks = tk
			out[pid] = q
		}
	}
	maps.Copy(out, p.extra)
	return out, nil
}

func (p *dockerProc) Exe(pid int) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.note("Exe", pid)
	if e, ok := p.exe[pid]; ok {
		return e, nil
	}
	return "", fs.ErrNotExist
}

// RealUID is the managed owner (root, in production) of the masters.
func (p *dockerProc) RealUID(pid int) (uint32, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.note("RealUID", pid)
	if _, ok := p.exe[pid]; ok {
		return managedUID, nil
	}
	return 0, fs.ErrNotExist
}

func (p *dockerProc) PIDNamespace(pid int) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.note("PIDNamespace", pid)
	if ns, ok := p.ns[pid]; ok {
		return ns, nil
	}
	return "", fs.ErrNotExist
}

func (p *dockerProc) set(edit func(*dockerProc)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	edit(p)
}

// generation is the master's workers as the last snapshot showed them.
func (p *dockerProc) generation() []Worker {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.shown
	if s == nil {
		s = p.cur[min(p.reads, len(p.cur)-1)]
	}
	return workersOf(Master{PID: p.master, StartTicks: ctrMasterStart}, s)
}

// reloadRig is TC-68's setup: the fake Engine running the container, a
// host includeDir with the enabled site a.conf (content A) that the exec
// hook's fakenginx tests, the fake ProcReader in lockstep with onHUP, and
// the recording signal and engine, all logging into one timeline.
type reloadRig struct {
	*helperRig
	line   *timeline
	proc   *dockerProc
	sig    *recSignal
	eng    *lineEngine
	master int
	verify time.Duration // reloadVerifyTimeout
	socket string        // the input's DockerSocket, when not the fake's own

	// execEnd runs when the n-th nginx -t exec (from 1) has ended, before
	// ExecInspect can read its exit code.
	execEnd func(n int)
	tests   atomic.Int64

	hupMu   sync.Mutex
	hupSums []string // the sha256 of a.conf at each onHUP
}

func newReloadRig(t *testing.T, plan ...string) *reloadRig {
	t.Helper()
	h := newHelperRig(t)
	setIncludeDirUID(t, uint32(os.Getuid()))
	setManagedUID(t, uint32(os.Getuid()))
	// A write chowns the file it makes to managedUID:managedGID, and a
	// non-root user may only chown to a group it is in: root's group 0 is
	// EPERM for it (the CR-1 non-root gate found it).
	oldGID := managedGID
	managedGID = uint32(os.Getgid())
	t.Cleanup(func() { managedGID = oldGID })
	h.f.start()
	_, pid, _ := fakeState(h.f)
	line := &timeline{}
	r := &reloadRig{helperRig: h, line: line, master: pid, verify: 15 * time.Second}
	r.proc = newDockerProc(t, line, pid, plan...)
	r.sig = &recSignal{t: t, f: h.f, line: line}
	r.eng = &lineEngine{f: h.f, line: line, state: h.state}
	h.f.setOnHUP(func() {
		r.hupMu.Lock()
		r.hupSums = append(r.hupSums, r.sum("a.conf"))
		r.hupMu.Unlock()
		r.proc.hup()
	})
	h.f.setExecHook(func(x *fakeExecRun) int {
		code := h.f.runFakeNginx(x)
		if len(x.Argv) == 2 && x.Argv[1] == "-t" {
			if n := int(r.tests.Add(1)); r.execEnd != nil {
				r.execEnd(n)
			}
		}
		return code
	})
	return r
}

func (r *reloadRig) onHUPs() []string {
	r.hupMu.Lock()
	defer r.hupMu.Unlock()
	return slices.Clone(r.hupSums)
}

// sum is the sha256 of includeDir's file, or "" when it is absent.
func (r *reloadRig) sum(file string) string {
	b, err := os.ReadFile(filepath.Join(r.inc, file))
	if err != nil {
		return ""
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// reloadRun is one runHelper of a docker action through the rig.
type reloadRun struct {
	helperRun
	dir string
}

// run runs docker action through runHelper, with the env's /proc, signal
// and Engine handle replaced by the rig's.
func (r *reloadRig) run(action string, edit func(*helperInput), content []byte) reloadRun {
	t := r.t
	t.Helper()
	in := r.input(action)
	in.Settings.ReloadVerifyTimeout = r.verify
	if r.socket != "" {
		in.DockerSocket = r.socket
	}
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
	h := reloadRun{helperRun: helperRun{stdout: &syncBuffer{}, ctx: context.Background(), content: content}, dir: dir}
	build := func(in helperInput, out io.Writer) (env, error) {
		e, err := newEnv(in, out)
		if err != nil {
			return e, err
		}
		if e.docker == nil {
			t.Fatal("newEnv on docker input built no docker env")
		}
		e.proc = r.proc
		e.docker.signal = r.sig.signal
		r.eng.engineAPI = e.docker.target.eng
		e.docker.target.eng = r.eng
		if r.eng.inject[1] {
			// The pre-fix shape inspected once before identification 1.
			r.eng.extraInspect(e.docker.target.ref())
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

// update runs docker:update of site a to content, with ifMatch the sha256
// of what a.conf holds now.
func (r *reloadRig) update(content string) reloadRun {
	ifMatch := r.sum("a.conf")
	return r.run(actionUpdate, func(in *helperInput) { in.Name, in.IfMatch = "a", ifMatch }, []byte(content))
}

// signals are the recording signal's calls, and hups those whose same
// passed (a HUP, in test-cases.md's sense).
func (r *reloadRig) signals() []event { return r.line.of("signal", "") }

func (r *reloadRig) hups() []event {
	var out []event
	for _, e := range r.signals() {
		if e.same == nil {
			out = append(out, e)
		}
	}
	return out
}

// noEngineKill checks that the fake recorded no kill and denied nothing
// (CON-4 as amended, D-15).
func (r *reloadRig) noEngineKill(t *testing.T) {
	t.Helper()
	for _, c := range r.f.Calls() {
		if strings.HasSuffix(c.Path, "/kill") {
			t.Errorf("an Engine kill: %s?%s (D-15)", callLine(c), c.Query.Encode())
		}
	}
}

// verifyPolls counts the ProcReader's Snapshot reads after the last
// engine inspect: the Verify polls of a reload that was sent (and, on the
// not-sent paths, nothing).
func (r *reloadRig) readsAfterLastInspect() int {
	ev := r.line.events()
	last := -1
	for i, e := range ev {
		if e.kind == "engine" && e.name == "inspect" {
			last = i
		}
	}
	n := 0
	for _, e := range ev[last+1:] {
		if e.kind == "proc" && e.name == "Snapshot" {
			n++
		}
	}
	return n
}

// needLinux skips a case that renames or writes in includeDir: toggles
// and writes need Linux (RenameNoReplace, WriteAtomic).
func needLinux(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("toggles and writes need Linux")
	}
}

// gone fails the test when path exists.
func gone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s exists (lstat: %v); want absent", path, err)
	}
}

// entryNames is dir's entries, sorted.
func entryNames(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

// herrExt decodes extension key of a helper failure.
func herrExt[T any](t *testing.T, h *helperError, key string) T {
	t.Helper()
	var v T
	raw, ok := h.Ext[key]
	if !ok {
		t.Fatalf("%+v has no %s extension", h, key)
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%s %s: %v", key, raw, err)
	}
	return v
}

// fileMeta is a file's mode and owner.
func fileMeta(t *testing.T, path string) (fs.FileMode, uint32) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("%s: no stat_t", path)
	}
	return fi.Mode(), st.Uid
}

// nginx-docker-runtime TC-68: Reload in docker mode sends one SIGHUP by pidfd after identification
// and is confirmed
// Owner WI 4.2. Type: integration. Requirements: FR-9, FR-4, CON-4 (as amended), FR-15 (D-15).
func TestDockerReloadConfirmed(t *testing.T) {
	r := newReloadRig(t, capValid)
	mc := mobyClient(t, r.f.socket)
	before := inspectOf(t, mc, "nginx")
	h := r.run(actionReload, nil, nil)
	res := h.service(t)
	m := r.master

	// The order: the pin inspect, the namespace pin (its read, then its
	// inspect), exec -t, the pre-send inspect, one signal, then the polls.
	var seq []string
	for _, e := range r.line.events() {
		switch {
		case e.kind == "engine" && e.name != "exec-inspect":
			seq = append(seq, e.name)
		case e.kind == "signal":
			seq = append(seq, fmt.Sprintf("signal %d %s same=%v", e.pid, e.name, e.same))
		case e.kind == "proc" && e.name == "PIDNamespace" && !slices.Contains(seq, "pin-read"):
			seq = append(seq, "pin-read")
		}
	}
	want := []string{"inspect", "pin-read", "inspect", "exec-create", "exec-start", "inspect",
		fmt.Sprintf("signal %d %s same=<nil>", m, syscall.SIGHUP)}
	if !slices.Equal(seq, want) {
		t.Errorf("sequence %q; want %q", seq, want)
	}
	if n := r.readsAfterLastInspect(); n < 2 {
		t.Errorf("%d /proc snapshots after the pre-send inspect; want the same's read and the Verify polls", n)
	}
	r.noEngineKill(t)
	if m := lifecyclePosts(r.f); len(m) != 0 {
		t.Errorf("lifecycle calls %q; want none", m)
	}

	verdict, old, fresh := refVerify(loadCapture(t, capValid))
	obs := res.Reload
	switch {
	case obs == nil:
		t.Fatalf("no reload observation in %+v", res)
	case obs.Verdict != verdict || verdict != spec.VerdictConfirmed:
		t.Errorf("verdict %s; refVerify gives %s, want confirmed", obs.Verdict, verdict)
	case obs.InitExitCode != 0 || obs.MasterPID != m:
		t.Errorf("initExitCode %d, master %d; want 0 and %d", obs.InitExitCode, obs.MasterPID, m)
	case !slices.Equal(obs.OldWorkers, old) || !slices.Equal(obs.NewWorkers, fresh):
		t.Errorf("workers old %v new %v; refClassify gives %v and %v", obs.OldWorkers, obs.NewWorkers, old, fresh)
	}
	if line := fmt.Sprintf("SIGHUP sent to nginx master %d (container nginx) by pidfd", m); !strings.Contains(h.log,
		line) {
		t.Errorf("the log has no %q:\n%s", line, h.log)
	}
	if n := len(r.onHUPs()); n != 1 {
		t.Errorf("onHUP ran %d times; want once", n)
	}
	after := inspectOf(t, mc, "nginx")
	if after.State.Pid != before.State.Pid || after.State.StartedAt != before.State.StartedAt ||
		after.RestartCount != before.RestartCount {
		t.Errorf("after the reload pid %d started %s restarts %d; before %d, %s, %d: the container was restarted",
			after.State.Pid, after.State.StartedAt, after.RestartCount, before.State.Pid, before.State.StartedAt,
			before.RestartCount)
	}
	if res.MainPID == nil || *res.MainPID != before.State.Pid {
		t.Errorf("result mainPid %v; want %d", res.MainPID, before.State.Pid)
	}
}

// nginx-docker-runtime TC-69: Enable and disable with a reload in docker mode
// Owner WI 4.2. Type: integration (live-state). Requirements: FR-10, FR-9.
func TestDockerToggleWithReload(t *testing.T) {
	needLinux(t)
	r := newReloadRig(t, capValid)
	writeTree(t, r.inc, map[string]string{"b.conf.disabled": validSite})
	s := r.input(actionEnable).Settings.settings()
	listed := func() (enabled, disabled bool) {
		dir, c, err := lookup("b", s)
		if err != nil {
			t.Fatal(err)
		}
		_ = dir.Close()
		return c.Enabled != nil, c.Disabled != nil
	}
	for i, step := range []struct {
		action string
		enable bool
		file   string
	}{{actionEnable, true, "b.conf"}, {actionDisable, false, "b.conf.disabled"}} {
		calls := len(readFakeCalls(t, r.bin))
		h := r.run(step.action, func(in *helperInput) { in.Name = "b" }, nil)
		if h.res.Error != nil {
			t.Fatalf("%s: %+v\n%s", step.action, h.res.Error, h.log)
		}
		var res spec.SiteToggleResult
		if err := json.Unmarshal(h.res.Result, &res); err != nil {
			t.Fatal(err)
		}
		if !res.Changed || !res.Reloaded || res.Reload == nil || res.Reload.Verdict != spec.VerdictConfirmed ||
			res.FileName != step.file {
			t.Errorf("%s: result %+v (reload %+v); want changed, reloaded, confirmed, %s", step.action, res, res.Reload,
				step.file)
		}
		fc := readFakeCalls(t, r.bin)[calls:]
		if len(fc) != 1 || slices.ContainsFunc(fc[0].IncludedFiles, func(f string) bool {
			return strings.HasSuffix(f, "/b.conf")
		}) != step.enable {
			t.Errorf("%s: the exec -t saw %+v; want b.conf included only when enabled", step.action, fc)
		}
		if hups := r.hups(); len(hups) != i+1 || hups[i].pid != r.master {
			t.Errorf("%s: HUPs %+v; want one more, to %d", step.action, hups, r.master)
		}
		if en, dis := listed(); en != step.enable || dis == step.enable {
			t.Errorf("%s: listed enabled %v disabled %v", step.action, en, dis)
		}
	}
	r.noEngineKill(t)
}

// nginx-docker-runtime TC-70: An enabled-site write in docker mode is tested by exec and reloaded
// Owner WI 4.2. Type: integration. Requirements: FR-10.
func TestDockerEnabledWrite(t *testing.T) {
	needLinux(t)
	r := newReloadRig(t, capValid)
	b := validSite + "# b\n"
	h := r.update(b)
	if h.res.Error != nil {
		t.Fatalf("%+v\n%s", h.res.Error, h.log)
	}
	var res spec.WriteResult
	if err := json.Unmarshal(h.res.Result, &res); err != nil {
		t.Fatal(err)
	}
	if res.SHA256 != sha(b) || r.sum("a.conf") != sha(b) || !res.Reloaded || res.Reload == nil ||
		res.Reload.Verdict != spec.VerdictConfirmed {
		t.Errorf("result %+v (reload %+v), file sha %s; want sha256(B) %s, reloaded, confirmed", res, res.Reload,
			r.sum("a.conf"), sha(b))
	}
	if mode, uid := fileMeta(t, filepath.Join(r.inc, "a.conf")); mode.Perm() != writtenMode || uid != managedUID {
		t.Errorf("a.conf mode %v owner %d; want %o and %d", mode, uid, writtenMode, managedUID)
	}
	// The exec -t ran after the write and before the one HUP, which saw B.
	ev := r.line.events()
	exec, sig := -1, -1
	for i, e := range ev {
		if e.kind == "engine" && e.name == "exec-create" && exec < 0 {
			exec = i
		}
		if e.kind == "signal" {
			sig = i
		}
	}
	if exec < 0 || sig < exec || len(r.hups()) != 1 {
		t.Errorf("exec at %d, signal at %d, %d HUPs; want one HUP after the exec", exec, sig, len(r.hups()))
	}
	if sums := r.onHUPs(); len(sums) != 1 || sums[0] != sha(b) {
		t.Errorf("onHUP saw %q; want once, with sha256(B)", sums)
	}
	r.noEngineKill(t)
}

// nginx-docker-runtime TC-71: An Engine failure at the pre-send inspect sends no HUP
// Owner WI 4.2. Type: integration. Requirements: FR-4, FR-9 (D-14, D-15).
func TestDockerReloadPreSendInspectFails(t *testing.T) {
	path := "/containers/" + fakePlaceholderID + "/json"
	for _, tc := range []struct {
		name string
		arm  func(f *fakeEngine)
	}{
		{"fail5xx", func(f *fakeEngine) { f.failWith5xx(path, false) }},
		{"dropAfterEffect", func(f *fakeEngine) { f.dropAfterEffect(path) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReloadRig(t, capValid)
			r.execEnd = func(n int) {
				if n == 1 {
					tc.arm(r.f)
				}
			}
			h := r.run(actionReload, nil, nil)
			d := h.failed(t, problem.DependencyUnavailable)
			if !strings.Contains(d, "could not run") || !strings.Contains(d, "nothing was reloaded") ||
				!strings.Contains(d, "could not be inspected before the HUP: ") {
				t.Errorf("detail %q; want could not run, nothing was reloaded, and the inspect's error", d)
			}
			presend := r.line.of("engine", "inspect")
			if last := presend[len(presend)-1]; last.err == nil || !strings.Contains(d, last.err.Error()) {
				t.Errorf("the pre-send inspect's error %v is not quoted in %q", last.err, d)
			}
			if n := len(r.signals()); n != 0 {
				t.Errorf("%d signal calls; want none", n)
			}
			if n := r.readsAfterLastInspect(); n != 0 {
				t.Errorf("%d /proc reads after the pre-send inspect; want no Verify poll", n)
			}
			for _, s := range []string{"failed after it started", "verifying whether nginx reloaded"} {
				if strings.Contains(d, s) || strings.Contains(h.log, s) {
					t.Errorf("%q in the result or the log: a docker reload is never possibly delivered", s)
				}
			}
			r.noEngineKill(t)
		})
	}
}

// nginx-docker-runtime TC-E9: An idempotent toggle succeeds with the container stopped
// Owner WI 4.2. Type: integration. Requirements: OQ-1, FR-10.
func TestDockerIdempotentToggleWhileStopped(t *testing.T) {
	r := newReloadRig(t, capValid)
	r.f.stopFake()
	before := treeHashes(t, r.inc)
	calls := len(r.f.Calls())
	h := r.run(actionEnable, func(in *helperInput) { in.Name = "a" }, nil)
	if h.res.Error != nil {
		t.Fatalf("%+v\n%s", h.res.Error, h.log)
	}
	var res spec.SiteToggleResult
	if err := json.Unmarshal(h.res.Result, &res); err != nil {
		t.Fatal(err)
	}
	if res.Changed || res.Reloaded {
		t.Errorf("result %+v; want unchanged", res)
	}
	if after := treeHashes(t, r.inc); !maps.Equal(after, before) {
		t.Errorf("includeDir changed: %v, was %v", after, before)
	}
	if c := r.f.Calls()[calls:]; len(c) != 0 {
		t.Errorf("Engine calls %v; want none", c)
	}
	if n := len(r.signals()); n != 0 {
		t.Errorf("%d signal calls; want none", n)
	}
}

// nginx-docker-runtime TC-ERR24: A reload nginx rejects is nginx-reload-failed
// Owner WI 4.2. Type: integration. Requirements: FR-9.
func TestDockerReloadRejected(t *testing.T) {
	r := newReloadRig(t, capRejected)
	r.verify = 500 * time.Millisecond
	h := r.run(actionReload, nil, nil)
	h.failed(t, problem.NginxReloadFailed)
	obs := herrExt[spec.ReloadObservation](t, h.res.Error, "observed")
	verdict, old, fresh := refVerify(loadCapture(t, capRejected))
	if obs.Verdict != verdict || verdict != spec.VerdictRejected || !slices.Equal(obs.OldWorkers, old) ||
		!slices.Equal(obs.NewWorkers, fresh) {
		t.Errorf("observed %+v; refClassify gives %s, %v, %v", obs, verdict, old, fresh)
	}
	if obs.InitExitCode != 0 {
		t.Errorf("initExitCode %d; want 0: the kernel accepted the HUP", obs.InitExitCode)
	}
	if hups := r.hups(); len(hups) != 1 || len(r.signals()) != 1 {
		t.Errorf("%d HUPs of %d signal calls; want one", len(hups), len(r.signals()))
	}
	r.noEngineKill(t)
}

// nginx-docker-runtime TC-ERR25: A container that stops or restarts between identification and the
// HUP is not reloaded
// Owner WI 4.2. Type: integration. Requirements: FR-9, FR-4 (D-14).
func TestDockerReloadMasterGone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(f *fakeEngine)
	}{
		{"stopped", func(f *fakeEngine) { f.stopFake() }},
		{"restarted", func(f *fakeEngine) {
			defer f.lock()()
			f.settle()
			f.doStop(f.ctr)
			f.doStart(f.ctr)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReloadRig(t, capValid)
			r.execEnd = func(n int) {
				if n == 1 {
					tc.change(r.f)
				}
			}
			h := r.run(actionReload, nil, nil)
			d := h.failed(t, problem.DependencyUnavailable)
			now := inspectOf(t, mobyClient(t, r.f.socket), "nginx")
			want := fmt.Sprintf("container nginx is not running (docker: %s); no HUP was sent", rawRef(now))
			if tc.name == "restarted" {
				want = fmt.Sprintf("container nginx's main process is now %d, not the identified master %d; no HUP "+
					"was sent", now.State.Pid, r.master)
			}
			if !strings.Contains(d, want) || !strings.Contains(d, "could not run") ||
				!strings.Contains(d, "nothing was reloaded") {
				t.Errorf("detail %q; want could not run … %q … nothing was reloaded", d, want)
			}
			if n := len(r.signals()); n != 0 {
				t.Errorf("%d signal calls; want none", n)
			}
			if n := r.readsAfterLastInspect(); n != 0 {
				t.Errorf("%d /proc reads after the pre-send inspect; want no Verify poll", n)
			}
			r.noEngineKill(t)
		})
	}
}

// nginx-docker-runtime TC-ERR26: A bad enabled-site write is restored to the same SHA-256 with
// the generation unchanged
// Owner WI 4.2. Type: integration. Requirements: NFR-3, FR-10.
func TestDockerBadEnabledWriteRolledBack(t *testing.T) {
	needLinux(t)
	r := newReloadRig(t, capValid)
	a := r.sum("a.conf")
	mode, uid := fileMeta(t, filepath.Join(r.inc, "a.conf"))
	gen := r.proc.generation()
	h := r.update(invalidSite)
	h.failed(t, problem.NginxConfigInvalid)
	if r.sum("a.conf") != a {
		t.Errorf("a.conf sha %s; want sha256(A) %s", r.sum("a.conf"), a)
	}
	if m2, u2 := fileMeta(t, filepath.Join(r.inc, "a.conf")); m2 != mode || u2 != uid {
		t.Errorf("a.conf mode %v owner %d; was %v and %d", m2, u2, mode, uid)
	}
	if n := len(r.signals()); n != 0 {
		t.Errorf("%d signal calls; want no HUP", n)
	}
	if now := r.proc.generation(); !slices.Equal(now, gen) || len(r.onHUPs()) != 0 {
		t.Errorf("generation %v, %d onHUP runs; was %v", now, len(r.onHUPs()), gen)
	}
	// The base rules: the content goes, the backup stays outside includeDir,
	// and no temporary file is left.
	gone(t, filepath.Join(h.dir, contentFile))
	if b, err := os.ReadFile(PreviousContentPath(h.dir)); err != nil || string(b) != validSite {
		t.Errorf("previous content %q (%v); want A", b, err)
	}
	if names := entryNames(t, r.inc); !slices.Equal(names, []string{"a.conf"}) {
		t.Errorf("includeDir holds %q; want a.conf only", names)
	}
	r.noEngineKill(t)
}

// nginx-docker-runtime TC-ERR27: A write whose reload is rejected is rolled back and reloaded
// again
// Owner WI 4.2. Type: integration. Requirements: NFR-3, FR-10.
func TestDockerRejectedReloadRolledBack(t *testing.T) {
	needLinux(t)
	r := newReloadRig(t, capRejected, capValid)
	r.verify = 500 * time.Millisecond
	a := r.sum("a.conf")
	h := r.update(validSite + "# b\n")
	h.failed(t, problem.NginxReloadFailed)
	if r.sum("a.conf") != a {
		t.Errorf("a.conf sha %s; want sha256(A) %s", r.sum("a.conf"), a)
	}
	hups := r.hups()
	if len(hups) != 2 || len(r.signals()) != 2 || hups[0].pid != r.master || hups[1].pid != r.master {
		t.Errorf("HUPs %+v of %d signal calls; want two, to %d", hups, len(r.signals()), r.master)
	}
	if back := herrExt[spec.ReloadObservation](t, h.res.Error, "rollbackReload"); back.Verdict != spec.VerdictConfirmed {
		t.Errorf("rollbackReload %+v; want confirmed", back)
	}
	if !herrExt[bool](t, h.res.Error, "rolledBack") {
		t.Error("rolledBack false")
	}
	r.noEngineKill(t)
}

// nginx-docker-runtime TC-ERR28: A container replaced between the write and the reload is
// outcome-unknown, naming both IDs and the previous content
// Owner WI 4.2. Type: integration. Requirements: FR-5, NFR-3, ASM-5.
func TestDockerReplacedBeforeReload(t *testing.T) {
	needLinux(t)
	r := newReloadRig(t, capValid)
	a := r.sum("a.conf")
	r.execEnd = func(n int) {
		if n == 1 {
			r.f.replace()
		}
	}
	h := r.update(validSite + "# b\n")
	d := h.failed(t, problem.OutcomeUnknown)
	now := inspectOf(t, mobyClient(t, r.f.socket), "nginx")
	for _, s := range []string{shortID(fakePlaceholderID), shortID(now.ID), a, PreviousContentPath(h.dir)} {
		if !strings.Contains(d, s) {
			t.Errorf("detail %q does not name %s", d, s)
		}
	}
	if n := len(r.signals()); n != 0 {
		t.Errorf("%d signal calls; want no HUP to either container", n)
	}
	r.noEngineKill(t)
}

// nginx-docker-runtime TC-ERR29: A container restarted mid-operation fails the second
// identification
// Owner WI 4.2. Type: integration. Requirements: FR-9, FR-5.
func TestDockerRestartedMidOperation(t *testing.T) {
	needLinux(t)
	r := newReloadRig(t, capRejected)
	r.verify = 500 * time.Millisecond
	writeTree(t, r.inc, map[string]string{"b.conf.disabled": validSite})
	_, _, started := fakeState(r.f)
	var newPid int
	var newStart time.Time
	r.execEnd = func(n int) {
		if n != 2 {
			return
		}
		// The rollback's nginx -t has ended: the container restarts before
		// the rollback reload's identification, as the new master.
		func() {
			defer r.f.lock()()
			r.f.settle()
			r.f.doStop(r.f.ctr)
			r.f.doStart(r.f.ctr)
			newPid, newStart = r.f.ctr.pid, r.f.ctr.startedAt
		}()
		r.proc.set(func(p *dockerProc) {
			p.extra[newPid] = Proc{PID: newPid, PPID: 1, State: 'S', StartTicks: ctrMasterStart + 500, Title: p.title}
			p.exe[newPid] = p.exe[p.master]
			p.ns[newPid] = ctrOtherPIDNS
		})
	}
	h := r.run(actionEnable, func(in *helperInput) { in.Name = "b" }, nil)
	d := h.failed(t, problem.OutcomeUnknown)
	for _, s := range []string{fakeTime(started), fakeTime(newStart), "renamed back"} {
		if !strings.Contains(d, s) {
			t.Errorf("detail %q does not name %s", d, s)
		}
	}
	if _, err := os.Stat(filepath.Join(r.inc, "b.conf.disabled")); err != nil {
		t.Errorf("b.conf.disabled after the rollback: %v; want it renamed back", err)
	}
	if hups := r.hups(); len(hups) != 1 {
		t.Errorf("%d HUPs; want only the first reload's", len(hups))
	}
	r.noEngineKill(t)
}

// nginx-docker-runtime TC-ERR30: A pre-send inspect that hits its deadline sends no HUP
// Owner WI 4.2. Type: integration. Requirements: FR-4, FR-9, NFR-2 (D-14, D-15).
func TestDockerReloadPreSendInspectDeadline(t *testing.T) {
	r := newReloadRig(t, capValid)
	r.state = 500 * time.Millisecond
	path := "/containers/" + fakePlaceholderID + "/json"
	proxy := newConnProxy(t, r.f.socket, path)
	r.socket = proxy.socket
	armed := false
	r.eng.before = func(e event, p string) {
		ev := r.line.events()
		if !armed && e.name == "inspect" && len(ev) > 0 && ev[len(ev)-1].kind == "proc" &&
			len(r.line.of("engine", "exec-inspect")) > 0 {
			armed = true
			r.f.hangPath(p)
		}
	}
	h := r.run(actionReload, nil, nil)
	d := h.failed(t, problem.DependencyUnavailable)
	if !armed {
		t.Fatal("the pre-send inspect was never reached")
	}
	ins := r.line.of("engine", "inspect")
	last := ins[len(ins)-1]
	if !errors.Is(last.err, context.DeadlineExceeded) || !strings.Contains(d, last.err.Error()) ||
		!strings.Contains(d, "could not run") || !strings.Contains(d, "nothing was reloaded") {
		t.Errorf("detail %q, inspect error %v; want could not run, the deadline quoted, nothing was reloaded", d,
			last.err)
	}
	if took := last.answered.Sub(last.sent); took > r.state+boundSlack {
		t.Errorf("the pre-send inspect took %s; want at most %s", took, r.state+boundSlack)
	}
	if n := len(r.signals()); n != 0 {
		t.Errorf("%d signal calls; want none", n)
	}
	if n := r.readsAfterLastInspect(); n != 0 {
		t.Errorf("%d /proc reads after the pre-send inspect; want no Verify poll", n)
	}
	r.noEngineKill(t)
	deadline := time.Now().Add(time.Second)
	for {
		carried, open := proxy.carriedOpen()
		if carried > 0 && open == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("%d connections carried the inspect, %d still open: the client did not close the hung one",
				carried, open)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// nginx-docker-runtime TC-ERR31: With the container stopped, toggles and enabled-site writes refuse
// with nothing changed
// Owner WI 4.2. Type: integration. Requirements: OQ-1, A-20 (D-8).
func TestDockerChangesRefusedWhileStopped(t *testing.T) {
	r := newReloadRig(t, capValid)
	writeTree(t, r.inc, map[string]string{"b.conf.disabled": validSite})
	r.f.stopFake()
	before := treeHashes(t, r.inc)
	enabled := true
	const want = "a change is tested inside the running container, so it is not made while the container is " +
		"stopped; start nginx first; nothing was changed"
	for _, step := range []struct {
		name, action string
		edit         func(*helperInput)
		content      []byte
	}{
		{"1 enable", actionEnable, func(in *helperInput) { in.Name = "b" }, nil},
		{"2 disable", actionDisable, func(in *helperInput) { in.Name = "a" }, nil},
		{"3 update", actionUpdate, func(in *helperInput) { in.Name, in.IfMatch = "a", r.sum("a.conf") },
			[]byte(validSite + "# b\n")},
		{"4 add enabled", actionAdd, func(in *helperInput) { in.Name, in.Create, in.Enabled = "c", true, &enabled },
			[]byte(validSite)},
	} {
		t.Run(step.name, func(t *testing.T) {
			calls := len(r.f.Calls())
			h := r.run(step.action, step.edit, step.content)
			if d := h.failed(t, problem.DependencyUnavailable); !strings.HasSuffix(d, want) {
				t.Errorf("detail %q; want … %q", d, want)
			}
			if after := treeHashes(t, r.inc); !maps.Equal(after, before) {
				t.Errorf("includeDir changed: %v, was %v", after, before)
			}
			c := r.f.Calls()[calls:]
			if len(c) != 1 || c[0].Method != http.MethodGet || !strings.HasSuffix(c[0].Path, "/json") {
				t.Errorf("Engine calls %v; want exactly resolveMaster's one inspect", c)
			}
			gone(t, PreviousContentPath(h.dir))
		})
	}
	if n := len(r.signals()); n != 0 {
		t.Errorf("%d signal calls; want none", n)
	}
}

// nginx-docker-runtime TC-137: A container paused after identification is not signalled
// Owner WI 4.2. Type: integration. Requirements: FR-9, FR-4, FR-10, NFR-3 (D-14, D-15, A-52).
func TestDockerReloadPausedAfterIdentification(t *testing.T) {
	b := validSite + "# b\n"
	for _, tc := range []struct {
		name     string
		write    bool
		residual bool
	}{
		{"1 reload", false, false}, {"1 write", true, false}, {"2 reload", false, true}, {"2 write", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.write {
				needLinux(t)
			}
			r := newReloadRig(t, capValid)
			r.verify = 500 * time.Millisecond
			a := r.sum("a.conf")
			gen := r.proc.generation()
			if tc.residual {
				r.sig.beforeHUP = func(int) { r.f.pause() }
			} else {
				r.execEnd = func(n int) {
					if n == 1 {
						r.f.pause()
					}
				}
			}
			var h reloadRun
			if tc.write {
				h = r.update(b)
			} else {
				h = r.run(actionReload, nil, nil)
			}
			execs := len(posts(r.f, "/exec"))
			r.f.unpause()
			sums := r.onHUPs()
			switch tc.name {
			case "1 reload":
				d := h.failed(t, problem.DependencyUnavailable)
				if !strings.Contains(d, "could not run") || !strings.Contains(d, "nothing was reloaded") ||
					!strings.Contains(d, "container nginx is not running (docker: paused") ||
					!strings.Contains(d, "no HUP was sent") {
					t.Errorf("detail %q", d)
				}
				if n := r.readsAfterLastInspect(); n != 0 {
					t.Errorf("%d /proc reads after the pre-send inspect; want no Verify poll", n)
				}
			case "1 write":
				d := h.failed(t, problem.DependencyUnavailable)
				if !strings.Contains(d, "could not run") || !strings.Contains(d, "nothing was reloaded") {
					t.Errorf("detail %q", d)
				}
				if execs != 1 {
					t.Errorf("%d exec creates; want the one test, no second", execs)
				}
			case "2 reload":
				h.failed(t, problem.NginxReloadFailed)
				obs := herrExt[spec.ReloadObservation](t, h.res.Error, "observed")
				if obs.Verdict != spec.VerdictRejected || obs.InitExitCode != 0 {
					t.Errorf("observed %+v; want rejected, initExitCode 0", obs)
				}
			case "2 write":
				d := h.failed(t, problem.OutcomeUnknown)
				if !strings.Contains(d, "nginx -t could not run") || !strings.Contains(d, "not reloaded again") {
					t.Errorf("detail %q", d)
				}
				if !strings.Contains(d, "is paused") {
					t.Errorf("detail %q does not quote the Engine's 409 for a paused container", d)
				}
				if execs != 2 {
					t.Errorf("%d exec creates; want the test and the rollback's", execs)
				}
			}
			if tc.write && r.sum("a.conf") != a {
				t.Errorf("a.conf sha %s; want sha256(A) %s", r.sum("a.conf"), a)
			}
			if !tc.residual {
				if n := len(r.signals()); n != 0 || len(sums) != 0 {
					t.Errorf("%d signal calls, %d onHUP runs after the unpause; want none", n, len(sums))
				}
				if now := r.proc.generation(); tc.write && !slices.Equal(now, gen) {
					t.Errorf("generation %v; was %v", now, gen)
				}
			} else {
				sig := r.signals()
				if len(sig) != 1 || sig[0].same != nil || sig[0].err != nil {
					t.Errorf("signal calls %+v; want one, same passed and the HUP held", sig)
				}
				wantSum := sha(validSite)
				if tc.write {
					wantSum = a
				}
				if len(sums) != 1 || sums[0] != wantSum {
					t.Errorf("onHUP ran %d times, seeing %q; want once, with %s", len(sums), sums, wantSum)
				}
			}
			r.noEngineKill(t)
		})
	}
}

// nginx-docker-runtime TC-139: The fake's hupMaster behaves as the kernel does for a signal sent
// outside the Engine
// Owner WI 4.2. Type: integration. Requirements: NFR-4, FR-9 (A-52, D-15).
func TestFakeHupMasterFidelity(t *testing.T) {
	type look struct {
		status    string
		pid       int
		startedAt string
		restarts  int
	}
	read := func(t *testing.T, f *fakeEngine) look {
		r := inspectOf(t, mobyClient(t, f.socket), "nginx")
		return look{string(r.State.Status), r.State.Pid, r.State.StartedAt, r.RestartCount}
	}
	for _, tc := range []struct {
		name  string
		setup func(f *fakeEngine) int // the pid to signal
		esrch bool
	}{
		{"1 running", func(f *fakeEngine) int { _, p, _ := fakeState(f); return p }, false},
		{"2 another pid", func(f *fakeEngine) int { _, p, _ := fakeState(f); return p + 1 }, true},
		{"3 stopped", func(f *fakeEngine) int { _, p, _ := fakeState(f); f.stopFake(); return p }, true},
		{"4 restarting", func(f *fakeEngine) int {
			runFor, backoff := 200*time.Millisecond, 10*time.Second
			f.setModel(fakeCrashLoop(runFor, backoff))
			f.start()
			_, p, _ := fakeState(f)
			deadline := time.Now().Add(5 * time.Second)
			for {
				if s, _, _ := fakeState(f); s == "restarting" {
					return p
				}
				if time.Now().After(deadline) {
					t.Fatal("the crash loop never read restarting")
				}
				time.Sleep(20 * time.Millisecond)
			}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeEngine(t)
			var hups atomic.Int64
			f.setOnHUP(func() { hups.Add(1) })
			f.start()
			pid := tc.setup(f)
			was, calls := read(t, f), len(f.Calls())
			err := f.hupMaster(pid)
			if n := len(f.Calls()); n != calls {
				t.Errorf("hupMaster added %d Engine calls", n-calls)
			}
			if now := read(t, f); now != was {
				t.Errorf("state %+v after hupMaster; was %+v", now, was)
			}
			switch {
			case tc.esrch && (!errors.Is(err, syscall.ESRCH) || hups.Load() != 0):
				t.Errorf("hupMaster = %v with %d onHUP runs; want ESRCH and none", err, hups.Load())
			case !tc.esrch && (err != nil || hups.Load() != 1):
				t.Errorf("hupMaster = %v with %d onHUP runs; want nil and one, by its return", err, hups.Load())
			}
		})
	}
	t.Run("5 paused", func(t *testing.T) {
		f := newFakeEngine(t)
		var hups atomic.Int64
		f.setOnHUP(func() { hups.Add(1) })
		f.start()
		f.pause()
		_, pid, _ := fakeState(f)
		was, calls := read(t, f), len(f.Calls())
		if err := f.hupMaster(pid); err != nil || hups.Load() != 0 {
			t.Errorf("hupMaster while paused = %v with %d onHUP runs; want nil and none yet", err, hups.Load())
		}
		if n := len(f.Calls()); n != calls {
			t.Errorf("hupMaster added %d Engine calls", n-calls)
		}
		if now := read(t, f); now != was {
			t.Errorf("state %+v after hupMaster; was %+v", now, was)
		}
		f.unpause()
		if hups.Load() != 1 {
			t.Errorf("onHUP ran %d times on the unpause; want once", hups.Load())
		}
		f.pause()
		f.unpause()
		if hups.Load() != 1 {
			t.Errorf("onHUP ran %d times after a second pause and unpause; want still once", hups.Load())
		}
	})
	t.Run("6 paused, through the Engine", func(t *testing.T) {
		f := newFakeEngine(t)
		var hups atomic.Int64
		f.setOnHUP(func() { hups.Add(1) })
		f.start()
		f.pause()
		_, err := mobyClient(t, f.socket).ContainerKill(context.Background(), "nginx",
			client.ContainerKillOptions{Signal: "HUP"})
		if st := fixtureStatus(t, "kill-paused.txt").status; err != nil || st != http.StatusNoContent {
			t.Errorf("kill HUP while paused = %v; the capture answered %d", err, st)
		}
		if hups.Load() != 0 {
			t.Errorf("onHUP ran %d times while paused", hups.Load())
		}
		f.unpause()
		if hups.Load() != 1 {
			t.Errorf("onHUP ran %d times on the unpause; want once, as hupMaster holds it", hups.Load())
		}
	})
}

// nginx-docker-runtime TC-140: The identity re-check and ESRCH at the send leave the reload unsent
// Owner WI 4.2. Type: integration. Requirements: FR-9, FR-10, NFR-3 (D-15, A-54).
func TestDockerReloadIdentityRecheck(t *testing.T) {
	for _, cause := range []string{"exited", "start ticks", "exe"} {
		for _, write := range []bool{false, true} {
			name := cause + " reload"
			if write {
				name = cause + " write"
			}
			t.Run(name, func(t *testing.T) {
				if write {
					needLinux(t)
				}
				r := newReloadRig(t, capValid)
				a := r.sum("a.conf")
				m := r.master
				switch cause {
				case "exited":
					r.sig.beforeHUP = func(int) { r.f.stopFake() }
				case "start ticks":
					// The PID gets new start ticks once Observe has read the
					// generation, before the send: only the identity
					// re-check stands between them (A-54).
					r.eng.before = func(e event, _ string) {
						if e.name == "inspect" && len(r.line.of("engine", "exec-inspect")) > 0 {
							r.proc.set(func(p *dockerProc) { p.ticks[m] = ctrMasterStart + 1 })
						}
					}
				case "exe":
					r.execEnd = func(n int) {
						if n == 1 {
							r.proc.set(func(p *dockerProc) { p.exe[m] = "/bin/sh" })
						}
					}
				}
				var h reloadRun
				if write {
					h = r.update(validSite + "# b\n")
				} else {
					h = r.run(actionReload, nil, nil)
				}
				d := h.failed(t, problem.DependencyUnavailable)
				want := fmt.Sprintf("nginx master %d exited before the HUP; no HUP was sent", m)
				if cause != "exited" {
					want = fmt.Sprintf("nginx master %d is no longer the process identified (", m)
				}
				if !strings.Contains(d, want) || !strings.Contains(d, "could not run") ||
					!strings.Contains(d, "nothing was reloaded") {
					t.Errorf("detail %q; want could not run … %q … nothing was reloaded", d, want)
				}
				sig := r.signals()
				switch {
				case len(sig) != 1:
					t.Errorf("%d signal calls; want one", len(sig))
				case cause == "exited" && (sig[0].same != nil || !errors.Is(sig[0].err, syscall.ESRCH)):
					t.Errorf("signal %+v; want same passed and hupMaster ESRCH", sig[0])
				case cause != "exited" && sig[0].same == nil:
					t.Errorf("signal %+v; want same to fail", sig[0])
				}
				if n := len(r.onHUPs()); n != 0 {
					t.Errorf("onHUP ran %d times", n)
				}
				if n := r.readsAfterSignal(); n != 0 {
					t.Errorf("%d /proc snapshots after the signal call; want no Verify poll", n)
				}
				if write {
					if r.sum("a.conf") != a {
						t.Errorf("a.conf sha %s; want sha256(A) %s", r.sum("a.conf"), a)
					}
					if n := len(posts(r.f, "/exec")); n != 1 {
						t.Errorf("%d exec creates; want the one test", n)
					}
				}
				r.noEngineKill(t)
			})
		}
	}
}

// readsAfterSignal counts the Snapshot reads after the last signal call
// returned, apart from same's own.
func (r *reloadRig) readsAfterSignal() int {
	ev := r.line.events()
	last := -1
	for i, e := range ev {
		if e.kind == "signal" {
			last = i
		}
	}
	if last < 0 {
		return 0
	}
	n := 0
	for _, e := range ev[last+1:] {
		if e.kind == "proc" && e.name == "Snapshot" && e.sent.After(ev[last].answered) {
			n++
		}
	}
	return n
}

// budgetGroup is one step of TC-59's call budget: the Engine calls of one
// identification, test or pre-send check, which share one deadline.
type budgetGroup struct {
	calls []event
}

// callBudget checks TC-59's call budget on a timeline: the Engine calls,
// grouped by their shared deadline and cut at each signal call, must be
// exactly identification 1 (2 inspects), test 1 (exec calls), the first
// pre-send inspect, a signal, test 2, identification 2 (1 inspect), the
// second pre-send inspect and a signal, each group within its bound of
// its first call, with no other Engine call and no kill.
func callBudget(ev []event, s, tt time.Duration) error {
	var groups []any // budgetGroup or "signal"
	var cur *budgetGroup
	for _, e := range ev {
		switch e.kind {
		case "signal":
			cur = nil
			groups = append(groups, "signal")
		case "engine":
			if cur == nil || !cur.calls[0].deadline.Equal(e.deadline) {
				groups = append(groups, &budgetGroup{})
				cur = groups[len(groups)-1].(*budgetGroup)
			}
			cur.calls = append(cur.calls, e)
		}
	}
	type want struct {
		what     string
		inspects int // -1: exec calls only
		bound    time.Duration
	}
	plan := []want{{"identification 1", 2, s}, {"test 1", -1, tt}, {"pre-send 1", 1, s}, {"signal", 0, 0},
		{"test 2", -1, tt}, {"identification 2", 1, s}, {"pre-send 2", 1, s}, {"signal", 0, 0}}
	describe := func(g any) string {
		if g == "signal" {
			return "a signal call"
		}
		var names []string
		for _, c := range g.(*budgetGroup).calls {
			n := c.name
			if c.extra {
				n += " (extra)"
			}
			names = append(names, n)
		}
		return fmt.Sprintf("%d calls sharing one deadline: %v", len(names), names)
	}
	for i, w := range plan {
		if i >= len(groups) {
			return fmt.Errorf("step %d (%s) is missing: the path made only %d groups", i+1, w.what, len(groups))
		}
		g := groups[i]
		if w.what == "signal" {
			if g != "signal" {
				return fmt.Errorf("step %d: %s; want a signal call", i+1, describe(g))
			}
			continue
		}
		bg, ok := g.(*budgetGroup)
		if !ok {
			return fmt.Errorf("step %d (%s): a signal call; want Engine calls", i+1, w.what)
		}
		first := bg.calls[0]
		if first.deadline.IsZero() || first.deadline.Sub(first.sent) > w.bound {
			return fmt.Errorf("step %d (%s): deadline %s after its first call; want at most %s", i+1, w.what,
				first.deadline.Sub(first.sent), w.bound)
		}
		inspects, execs := 0, 0
		for _, c := range bg.calls {
			switch {
			case c.name == "inspect":
				inspects++
			case strings.HasPrefix(c.name, "exec-"):
				execs++
			default:
				return fmt.Errorf("step %d (%s): an Engine %s call", i+1, w.what, c.name)
			}
		}
		switch {
		case w.inspects < 0 && (inspects != 0 || execs < 3):
			return fmt.Errorf("step %d (%s): %s; want exec create, start and inspect only", i+1, w.what, describe(g))
		case w.inspects >= 0 && (inspects != w.inspects || execs != 0):
			return fmt.Errorf("step %d (%s): %s; want %d inspects", i+1, w.what, describe(g), w.inspects)
		}
	}
	if len(groups) != len(plan) {
		return fmt.Errorf("%d more groups after the path: %s", len(groups)-len(plan), describe(groups[len(plan)]))
	}
	return nil
}

// nginx-docker-runtime TC-59: The longest docker path stays within the supervisor's bound
// Owner WI 4.2. Type: integration. Requirements: NFR-2, NFR-3, A-26 (review F10).
func TestDockerLongestPathWithinBound(t *testing.T) {
	const k = 0.05
	defaults := config.Default().Providers.Nginx
	scale := func(d time.Duration) time.Duration { return time.Duration(k * float64(d)) }
	dockerDefaults := defaults
	dockerDefaults.Settings.Runtime = RuntimeDocker
	d := effectiveSettings(dockerDefaults.Settings, alpine.OS)
	bound := time.Duration(k * float64(maxRuntime(d)-helperSlack))
	s, tt, rv := scale(d.StateTimeout), scale(d.TestTimeout), scale(d.ReloadVerifyTimeout)

	t.Run("3 docker adds no time", func(t *testing.T) {
		scaled := d
		scaled.StateTimeout, scaled.TestTimeout, scaled.ReloadVerifyTimeout = s, tt, rv
		host := effectiveSettings(defaults.Settings, alpine.OS)
		host.StateTimeout, host.TestTimeout, host.ReloadVerifyTimeout = s, tt, rv
		if maxRuntime(scaled) != maxRuntime(host) {
			t.Errorf("maxRuntime docker %s, host %s; want equal (A-26)", maxRuntime(scaled), maxRuntime(host))
		}
	})

	// path runs step 1's write on a fresh rig, with the fake delaying each
	// step's Engine calls to 90% of the step's bound.
	path := func(t *testing.T, inject map[int]bool) (reloadRun, *reloadRig, time.Duration) {
		r := newReloadRig(t, capRejected, capValid)
		r.state, r.test, r.verify = s, tt, rv
		r.eng.state, r.eng.inject = s, inject
		r.eng.delay = func(e event, n int) time.Duration {
			switch {
			case e.name == "inspect" && e.extra:
				return s * 9 / 10
			case e.name == "inspect" && n <= 2:
				return s * 9 / 20 // identification 1: 0.9 S over its two inspects
			case e.name == "inspect":
				return s * 9 / 10 // a pre-send inspect, or identification 2's one
			case e.name == "exec-create" || e.name == "exec-start":
				return tt * 9 / 20 // each test: 0.9 T over its sub-calls
			}
			return 0
		}
		began := time.Now()
		h := r.update(validSite + "# b\n")
		return h, r, time.Since(began)
	}

	t.Run("1 the longest path", func(t *testing.T) {
		needLinux(t)
		h, r, took := path(t, nil)
		h.failed(t, problem.NginxReloadFailed)
		if back := herrExt[spec.ReloadObservation](t, h.res.Error, "rollbackReload"); back.Verdict !=
			spec.VerdictConfirmed {
			t.Errorf("rollbackReload %+v; want confirmed", back)
		}
		if r.sum("a.conf") != sha(validSite) {
			t.Errorf("a.conf is not sha256(A) again")
		}
		if err := callBudget(r.line.events(), s, tt); err != nil {
			t.Errorf("call budget: %v", err)
		}
		if n := len(r.line.of("engine", "inspect")); n != 5 {
			t.Errorf("%d inspects; want 5", n)
		}
		if took > bound {
			t.Errorf("the path took %s; the bound is %s", took, bound)
		}
		r.noEngineKill(t)
		t.Logf("the path took %s of %s", took, bound)
	})
	t.Run("4 stopped", func(t *testing.T) {
		r := newReloadRig(t, capValid)
		r.state, r.test, r.verify = s, tt, rv
		r.f.stopFake()
		before := treeHashes(t, r.inc)
		h := r.update(validSite + "# b\n")
		h.failed(t, problem.DependencyUnavailable)
		if after := treeHashes(t, r.inc); !maps.Equal(after, before) {
			t.Errorf("includeDir changed")
		}
		if ev := r.line.of("engine", ""); len(ev) != 1 || ev[0].name != "inspect" {
			t.Errorf("Engine calls %+v; want resolveMaster's one inspect", ev)
		}
	})
	t.Run("5 control A: one stray inspect fails the call budget", func(t *testing.T) {
		needLinux(t)
		_, r, took := path(t, map[int]bool{1: true})
		err := callBudget(r.line.events(), s, tt)
		if err == nil || !strings.Contains(err.Error(), "identification 1") {
			t.Errorf("call budget = %v; want it to fail at identification 1", err)
		}
		t.Logf("control A: %v; took %s", err, took)
	})
	t.Run("6 control B: one extra inspect per identification exceeds the bound", func(t *testing.T) {
		needLinux(t)
		_, r, took := path(t, map[int]bool{1: true, 2: true})
		if took <= bound {
			t.Errorf("control B took %s; want more than the bound %s", took, bound)
		}
		if err := callBudget(r.line.events(), s, tt); err == nil {
			t.Error("the call budget passed control B")
		}
	})
}
