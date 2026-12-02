// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Tests of planning/nginx-docker-runtime/test-cases.md TC-64 to TC-67,
// TC-113 and TC-ERR20 to TC-ERR23 (WI 4.1): container master
// identification. The host policy keeps ValidateMaster's behaviour byte for
// byte; the docker policy pins the container's PID namespace once per
// operation, against the fake Engine of WI 2.1 driven through the real moby
// client, and a fake ProcReader whose master values come from WI 1.4's
// proc-master.txt readback.

package nginx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/mauktik/nexus/internal/svcctl"
)

// TC-64: ValidateMaster's signature is unchanged (D-5).
var _ func(ProcReader, int, string) (Master, error) = ValidateMaster

// The PID namespaces of TC-65's setup: PID 1's (the host's) and the
// container master's.
const (
	ctrHostPIDNS   = "pid:[4026531836]"
	ctrMasterPIDNS = "pid:[4026532501]"
	ctrOtherPIDNS  = "pid:[4026532777]"
	// ctrMasterStart is the fake ProcReader's start ticks of the master.
	ctrMasterStart = 912345
)

// procMaster is the container master as WI 1.4 read it on a real container
// (testdata/docker/spike/proc-master.txt): its exe link and its title.
func procMaster(t *testing.T) (exe, title string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "docker", "spike", "proc-master.txt"))
	if err != nil {
		t.Fatal(err)
	}
	f := parseSpikeFile(b)
	exe, title = f.kv["exe"], f.kv["cmdline"]
	if exe == "" || !strings.HasPrefix(title, masterTitlePrefix) {
		t.Fatalf("proc-master.txt: exe %q, cmdline %q", exe, title)
	}
	return exe, title
}

// ctrProc is the fake ProcReader of the docker master cases. It records
// every read, in order, as "<method> <pid>". onNS, when set, runs after a
// PIDNamespace read, outside the lock.
type ctrProc struct {
	mu    sync.Mutex
	procs map[int]Proc
	exe   map[int]string
	uid   map[int]uint32
	ns    map[int]string
	reads []string
	onNS  func(pid int)
}

func (r *ctrProc) note(method string, pid int) {
	r.reads = append(r.reads, fmt.Sprintf("%s %d", method, pid))
}

func (r *ctrProc) Snapshot() (map[int]Proc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.note("Snapshot", 0)
	out := make(map[int]Proc, len(r.procs))
	for k, v := range r.procs {
		out[k] = v
	}
	return out, nil
}

func (r *ctrProc) Exe(pid int) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.note("Exe", pid)
	if e, ok := r.exe[pid]; ok {
		return e, nil
	}
	return "", fs.ErrNotExist
}

func (r *ctrProc) RealUID(pid int) (uint32, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.note("RealUID", pid)
	if u, ok := r.uid[pid]; ok {
		return u, nil
	}
	return 0, fs.ErrNotExist
}

func (r *ctrProc) PIDNamespace(pid int) (string, error) {
	r.mu.Lock()
	r.note("PIDNamespace", pid)
	ns, ok := r.ns[pid]
	hook := r.onNS
	r.mu.Unlock()
	if hook != nil {
		hook(pid)
	}
	if !ok {
		return "", fs.ErrNotExist
	}
	return ns, nil
}

func (r *ctrProc) Reads() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reads)
}

func (r *ctrProc) set(edit func(*ctrProc)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	edit(r)
}

// ctxKey marks the caller's context, so the engine probe can tell that an
// inspect was made with it (F7).
type ctxKey struct{}

// ctxProbe wraps the env's Engine handle and records, per inspect, whether
// its context descends from the caller's.
type ctxProbe struct {
	engineAPI
	mu      sync.Mutex
	callers []bool
}

func (p *ctxProbe) ContainerInspect(ctx context.Context, id string, o client.ContainerInspectOptions) (
	client.ContainerInspectResult, error) {
	p.mu.Lock()
	p.callers = append(p.callers, ctx.Value(ctxKey{}) != nil)
	p.mu.Unlock()
	return p.engineAPI.ContainerInspect(ctx, id, o)
}

func (p *ctxProbe) Callers() []bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.callers)
}

// connProxy is a unix-socket proxy in front of the fake Engine. It marks a
// connection that carried a request for path, and records when the client
// closed it, which is what the fake sees of a cancelled request (TC-113).
type connProxy struct {
	socket string
	path   string
	mu     sync.Mutex
	conns  map[int]*proxied
	next   int
}

type proxied struct {
	carried bool // a request for the proxy's path went through it
	closed  bool // the client closed it
}

func newConnProxy(t *testing.T, upstream, path string) *connProxy {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ngp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	p := &connProxy{socket: filepath.Join(dir, "p.sock"), path: path, conns: map[int]*proxied{}}
	ln, err := net.Listen("unix", p.socket)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var live []net.Conn // every connection of the proxy, closed if one outlives the test
	t.Cleanup(func() {
		_ = ln.Close()
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			// A client left a connection open (CR-19): fail the test now,
			// not at the test binary's timeout, and unblock the copiers.
			p.mu.Lock()
			for _, c := range live {
				_ = c.Close()
			}
			p.mu.Unlock()
			<-done
			t.Error("the proxy's connection outlived the test by 5s: the code under test leaked it")
		}
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("unix", upstream)
			if err != nil {
				_ = c.Close()
				continue
			}
			p.mu.Lock()
			id := p.next
			p.next++
			p.conns[id] = &proxied{}
			live = append(live, c, up)
			p.mu.Unlock()
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _ = io.Copy(c, up)
				_ = c.Close()
			}()
			go func() {
				defer wg.Done()
				buf := make([]byte, 32<<10)
				for {
					n, err := c.Read(buf)
					if n > 0 {
						if bytes.Contains(buf[:n], []byte(p.path)) {
							p.mu.Lock()
							p.conns[id].carried = true
							p.mu.Unlock()
						}
						if _, werr := up.Write(buf[:n]); werr != nil {
							break
						}
					}
					if err != nil {
						p.mu.Lock()
						p.conns[id].closed = true
						p.mu.Unlock()
						break
					}
				}
				_ = up.Close()
			}()
		}
	}()
	return p
}

// carriedOpen counts the connections that carried the path, and of those
// the ones the client has not closed.
func (p *connProxy) carriedOpen() (carried, open int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		if c.carried {
			carried++
			if !c.closed {
				open++
			}
		}
	}
	return carried, open
}

// masterRig is TC-65's setup: the fake Engine running the container, a
// docker env built by newDockerEnv on it and pinned by a first Status, and
// the fake ProcReader with the master in its own PID namespace.
type masterRig struct {
	f     *fakeEngine
	e     env
	d     *dockerEnv
	r     *ctrProc
	probe *ctxProbe
	pid   int
	exe   string
	title string
	log   *syncBuffer
}

func newMasterRig(t *testing.T, socket func(*fakeEngine) string) *masterRig {
	t.Helper()
	f := newFakeEngine(t)
	f.start()
	sock := f.socket
	if socket != nil {
		sock = socket(f)
	}
	log := &syncBuffer{}
	e, err := newDockerEnv(helperInput{Runtime: RuntimeDocker, DockerSocket: sock, Nginx: DefaultNginx,
		Settings:  settingsSnapshot{Service: "nginx", StateTimeout: 10 * time.Second, TestTimeout: 10 * time.Second},
		Container: &containerInput{Name: "nginx", IncludeDir: "/etc/nginx/conf.d", Nginx: DefaultNginx}}, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.docker.close)
	probe := &ctxProbe{engineAPI: e.docker.target.eng}
	e.docker.target.eng = probe
	st, err := e.svc.Status(context.Background(), "nginx")
	if err != nil || st.State != svcctl.Running || st.MainPID <= 0 {
		t.Fatalf("pinning Status: %+v, %v", st, err)
	}
	exe, title := procMaster(t)
	pid := st.MainPID
	r := &ctrProc{
		procs: map[int]Proc{
			1:   {PID: 1, State: 'S', StartTicks: 1, Title: "/sbin/init"},
			pid: {PID: pid, PPID: pid - 21, State: 'S', StartTicks: ctrMasterStart, Title: title},
		},
		exe: map[int]string{1: "/usr/lib/systemd/systemd", pid: exe},
		uid: map[int]uint32{1: 0, pid: 0},
		ns:  map[int]string{1: ctrHostPIDNS, pid: ctrMasterPIDNS},
	}
	return &masterRig{f: f, e: e, d: e.docker, r: r, probe: probe, pid: pid, exe: exe, title: title, log: log}
}

func (m *masterRig) validate(ctx context.Context) (Master, error) {
	return m.d.validate(ctx, m.r, m.pid, DefaultNginx)
}

// inspects counts the fake's inspect requests.
func (m *masterRig) inspects() int {
	n := 0
	for _, c := range m.f.Calls() {
		if strings.HasSuffix(c.Path, "/json") && strings.HasPrefix(c.Path, "/containers/") {
			n++
		}
	}
	return n
}

// noSignal checks that nothing but inspects reached the fake: no kill, no
// exec and no lifecycle call (TC-ERR20: no HUP is sent).
func (m *masterRig) noSignal(t *testing.T) {
	t.Helper()
	for _, c := range m.f.Calls() {
		if c.Method != "GET" {
			t.Errorf("the fake recorded %s %s; identification sends nothing", c.Method, c.Path)
		}
	}
}

// liveCtx is the caller's context, marked for the probe.
func liveCtx() context.Context { return context.WithValue(context.Background(), ctxKey{}, true) }

// TC-64 golden texts: the base ValidateMaster's messages, typed from the
// code before WI 4.1.
func hostTexts(pid int) map[string]string {
	return map[string]string{
		"exe":    "the exe of main pid %d is %q, not \"/usr/sbin/nginx\"",
		"title":  "the title of main pid %d is %q, not an nginx master process",
		"gone":   fmt.Sprintf("main pid %d is gone", pid),
		"pid0":   "the init system reports no main pid (0)",
		"uid":    fmt.Sprintf("main pid %d runs as uid 101, not uid %d (root): it is not the master the init system started", pid, managedUID),
		"ns":     fmt.Sprintf("main pid %d is in PID namespace %s, not pid 1's %s: it is not the master the init system started", pid, containerPIDNS, hostPIDNS),
		"initns": fmt.Sprintf("main pid %d is in PID namespace %s, not pid 1's %s: it is not the master the init system started", pid, hostPIDNS, containerPIDNS),
	}
}

// nginx-docker-runtime TC-64: ValidateMaster keeps its host behaviour through the shared
// validateMaster
// Owner WI 4.1. Type: unit. Requirements: NFR-1, FR-9 (D-5).
func TestValidateMasterHostPolicyUnchanged(t *testing.T) {
	ownedByTester(t)
	fx := loadCapture(t, "ubuntu-valid.jsonl")
	var masterStat string
	for _, p := range fx.pre[0].Procs {
		if p.PID == fx.header.MasterPID {
			masterStat = strings.TrimPrefix(p.Stat, strconv.Itoa(p.PID))
		}
	}
	const masterTitle = "nginx: master process /usr/sbin/nginx"
	pad := strings.Repeat("\x00", 40)
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "1"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeProcNS(t, filepath.Join(root, "1"), hostPIDNS)
	type row struct {
		name    string
		pid     int
		exe     string // "" for no entry at all
		cmdline string
		want    string // "" for accepted, else the exact base text
	}
	// The rows of TestValidateMasterRefuses, with the base texts.
	rows := []row{
		{"0 exact path", 100, "/usr/sbin/nginx", masterTitle + pad, ""},
		{"1 other exe", 101, "/usr/bin/sleep", masterTitle + pad,
			fmt.Sprintf(hostTexts(101)["exe"], 101, "/usr/bin/sleep")},
		{"2 worker title", 102, "/usr/sbin/nginx", "nginx: worker process" + pad,
			fmt.Sprintf(hostTexts(102)["title"], 102, "nginx: worker process")},
		{"3 dead pid", 103, "", "", hostTexts(103)["gone"]},
		{"3a pid 0", 0, "", "", hostTexts(0)["pid0"]},
		{"4 upgraded binary", 104, "/usr/sbin/nginx (deleted)", masterTitle + pad, ""},
		{"5 other exe deleted", 105, "/usr/bin/sleep (deleted)", masterTitle + pad,
			fmt.Sprintf(hostTexts(105)["exe"], 105, "/usr/bin/sleep (deleted)")},
		{"6 other path deleted", 106, "/usr/sbin/nginx.new (deleted)", masterTitle + pad,
			fmt.Sprintf(hostTexts(106)["exe"], 106, "/usr/sbin/nginx.new (deleted)")},
		{"7 deleted twice", 107, "/usr/sbin/nginx (deleted) (deleted)", masterTitle + pad,
			fmt.Sprintf(hostTexts(107)["exe"], 107, "/usr/sbin/nginx (deleted) (deleted)")},
	}
	for _, rw := range rows {
		if rw.exe == "" {
			continue
		}
		dir := filepath.Join(root, strconv.Itoa(rw.pid))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(strconv.Itoa(rw.pid)+masterStat+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(rw.cmdline), 0o644); err != nil {
			t.Fatal(err)
		}
		writeProcStatus(t, dir, managedUID)
		writeProcNS(t, dir, hostPIDNS)
		if err := os.Symlink(rw.exe, filepath.Join(dir, "exe")); err != nil {
			t.Fatal(err)
		}
	}
	same := func(name string, r ProcReader, pid int, want string) {
		t.Helper()
		m1, e1 := ValidateMaster(r, pid, testNginxPath)
		m2, e2 := validateMaster(context.Background(), r, pid, testNginxPath, hostMasterPolicy)
		if m1 != m2 || (e1 == nil) != (e2 == nil) || (e1 != nil && e1.Error() != e2.Error()) {
			t.Errorf("%s: ValidateMaster %+v, %v; validateMaster(host) %+v, %v", name, m1, e1, m2, e2)
		}
		switch {
		case want == "" && e1 != nil:
			t.Errorf("%s: refused: %v", name, e1)
		case want == "" && m1.PID != pid:
			t.Errorf("%s: master %+v, want pid %d", name, m1, pid)
		case want != "" && (e1 == nil || e1.Error() != want):
			t.Errorf("%s: error %v, want the base text %q", name, e1, want)
		}
	}
	r := procDir(root)
	for _, rw := range rows {
		same(rw.name, r, rw.pid, rw.want)
	}

	// The uid and PID-namespace refusals (SEC-2 B, CR-B28) and the
	// accepted master on the captured snapshot.
	last := fx.pre[len(fx.pre)-1]
	pid := fx.header.MasterPID
	base := &replayReader{snaps: []map[int]Proc{snapshotOf(t, last)}, exe: map[int]string{pid: testNginxPath}}
	denied := errors.New("permission denied")
	texts := hostTexts(pid)
	for _, c := range []struct {
		name string
		r    ProcReader
		want string
	}{
		{"accepted host master", nsProc{base, nil, nil}, ""},
		{"another container's namespace", nsProc{base, map[int]string{pid: containerPIDNS}, nil}, texts["ns"]},
		{"init in another namespace", nsProc{base, map[int]string{1: containerPIDNS}, nil}, texts["initns"]},
		{"master link unreadable", nsProc{base, nil, map[int]error{pid: denied}},
			fmt.Sprintf("cannot read the PID namespace of main pid %d: permission denied", pid)},
		{"init link unreadable", nsProc{base, nil, map[int]error{1: denied}},
			"cannot read the PID namespace of pid 1: permission denied"},
		{"master gone while reading", nsProc{base, nil, map[int]error{pid: fs.ErrNotExist}}, texts["gone"]},
		{"uid 101", uidProc{base, 101}, texts["uid"]},
	} {
		same(c.name, c.r, pid, c.want)
	}

	t.Run("TestValidateMasterRefuses", TestValidateMasterRefuses)
}

// uidProc is a replayReader whose processes all run as uid.
type uidProc struct {
	*replayReader
	uid uint32
}

func (u uidProc) RealUID(pid int) (uint32, error) {
	if _, err := u.replayReader.RealUID(pid); err != nil {
		return 0, err
	}
	return u.uid, nil
}

// nginx-docker-runtime TC-65: The docker policy accepts the container's nginx master in its own PID
// namespace
// Owner WI 4.1. Type: unit. Requirements: FR-9, ASM-1, CON-8.
func TestDockerMasterAccepted(t *testing.T) {
	m := newMasterRig(t, nil)
	want := Master{PID: m.pid, StartTicks: ctrMasterStart}
	before := m.inspects()

	// Step 1: the pin.
	got1, err := m.validate(liveCtx())
	if err != nil || got1 != want {
		t.Fatalf("first validate: %+v, %v; want %+v", got1, err, want)
	}
	if n := m.inspects() - before; n != 1 {
		t.Errorf("the first validate made %d inspects, want 1 (the pin's re-inspect)", n)
	}
	if c := m.probe.Callers(); len(c) != 2 || !c[1] {
		t.Errorf("the pin's inspect did not use the caller's context (inspects with it: %v)", c)
	}
	reads := m.r.Reads()
	if len(reads) == 0 || reads[0] != fmt.Sprintf("PIDNamespace %d", m.pid) {
		t.Errorf("the pin did not start with the namespace read of State.Pid: %v", reads)
	}
	if slices.Contains(reads, "PIDNamespace 1") {
		t.Errorf("the docker policy read PID 1's namespace: %v", reads)
	}
	if m.d.pidNS != ctrMasterPIDNS {
		t.Errorf("pinned namespace %q, want %q", m.d.pidNS, ctrMasterPIDNS)
	}
	if !strings.Contains(m.log.String(), ctrMasterPIDNS) {
		t.Errorf("the pin is not in the operation log:\n%s", m.log.String())
	}

	// Step 2: the same operation, no inspect and no read of a new PID.
	calls, nreads := len(m.f.Calls()), len(m.r.Reads())
	got2, err := m.validate(liveCtx())
	if err != nil || got2 != want {
		t.Fatalf("second validate: %+v, %v; want %+v", got2, err, want)
	}
	if n := len(m.f.Calls()); n != calls {
		t.Errorf("the second validate made %d Engine requests: %v", n-calls, m.f.Calls()[calls:])
	}
	for _, rd := range m.r.Reads()[nreads:] {
		if strings.HasPrefix(rd, "PIDNamespace") && rd != fmt.Sprintf("PIDNamespace %d", m.pid) {
			t.Errorf("the second validate read a new PID's namespace: %s", rd)
		}
	}

	// Step 3: WI 4.2's identity re-check (A-54) gets an equal Master with
	// no Engine call.
	calls = len(m.f.Calls())
	got3, err := m.validate(liveCtx())
	if err != nil || got3 != got1 {
		t.Errorf("the re-check: %+v, %v; want %+v (==)", got3, err, got1)
	}
	if n := len(m.f.Calls()); n != calls {
		t.Errorf("the re-check made %d Engine requests", n-calls)
	}

	// Step 4: the PID reused by another process (other start ticks).
	m.r.set(func(r *ctrProc) {
		p := r.procs[m.pid]
		p.StartTicks = ctrMasterStart + 777
		r.procs[m.pid] = p
	})
	calls = len(m.f.Calls())
	got4, err := m.validate(liveCtx())
	if err == nil && got4 == got1 {
		t.Errorf("a reused PID returned a Master equal to the first: %+v", got4)
	}
	if n := len(m.f.Calls()); n != calls {
		t.Errorf("the reused-PID call made %d Engine requests", n-calls)
	}
	m.noSignal(t)
}

// nginx-docker-runtime TC-66: A container sharing the host PID namespace is accepted
// Owner WI 4.1. Type: unit. Requirements: FR-9.
func TestDockerMasterPidHost(t *testing.T) {
	m := newMasterRig(t, nil)
	m.r.set(func(r *ctrProc) { r.ns[m.pid] = ctrHostPIDNS })
	got, err := m.validate(liveCtx())
	if err != nil || got != (Master{PID: m.pid, StartTicks: ctrMasterStart}) {
		t.Fatalf("validate with --pid=host: %+v, %v", got, err)
	}
	if m.d.pidNS != ctrHostPIDNS {
		t.Errorf("pinned namespace %q, want the master's %q", m.d.pidNS, ctrHostPIDNS)
	}
}

// nginx-docker-runtime TC-67: An upgraded image binary's ` (deleted)` exe form is accepted
// Owner WI 4.1. Type: unit. Requirements: FR-9, ASM-3.
func TestDockerMasterDeletedExe(t *testing.T) {
	m := newMasterRig(t, nil)
	m.r.set(func(r *ctrProc) { r.exe[m.pid] = m.exe + exeDeletedSuffix })
	if got, err := m.validate(liveCtx()); err != nil || got.PID != m.pid {
		t.Fatalf("exe %q: %+v, %v; want accepted", m.exe+exeDeletedSuffix, got, err)
	}
	other := "/usr/sbin/nginx.old (deleted)"
	m.r.set(func(r *ctrProc) { r.exe[m.pid] = other })
	_, err := m.validate(liveCtx())
	want := fmt.Sprintf("the exe of main pid %d is %q, not %q", m.pid, other, DefaultNginx)
	if err == nil || err.Error() != want {
		t.Errorf("exe %q: %v, want %q", other, err, want)
	}
	// Only the ProcReader's link reads: no /proc/<pid>/root inode
	// fallback, and nothing of another process.
	for _, rd := range m.r.Reads() {
		method, pid, _ := strings.Cut(rd, " ")
		if !slices.Contains([]string{"Snapshot", "Exe", "RealUID", "PIDNamespace"}, method) ||
			(pid != "0" && pid != strconv.Itoa(m.pid)) {
			t.Errorf("unexpected read %q", rd)
		}
	}
}

// nginx-docker-runtime TC-ERR20: The docker master policy refuses a wrong exe, a wrong title, or
// a non-root master
// Owner WI 4.1. Type: unit. Requirements: FR-9, CON-5, OOS-3, OOS-4.
func TestDockerMasterRefused(t *testing.T) {
	const remap = "not uid 0 (root): rootless Docker and user-namespace remapping are not supported"
	for _, c := range []struct {
		name string
		edit func(r *ctrProc, pid int)
		want string
	}{
		{"init wrapper", func(r *ctrProc, pid int) { r.exe[pid] = "/sbin/tini" }, "exe"},
		{"shell", func(r *ctrProc, pid int) { r.exe[pid] = "/bin/sh" }, "exe"},
		{"title", func(r *ctrProc, pid int) {
			p := r.procs[pid]
			p.Title = "sh -c nginx"
			r.procs[pid] = p
		}, "title"},
		{"uid 101", func(r *ctrProc, pid int) { r.uid[pid] = 101 }, "runs as uid 101, " + remap},
		{"userns-remap", func(r *ctrProc, pid int) { r.uid[pid] = 100000 }, "runs as uid 100000, " + remap},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMasterRig(t, nil)
			m.r.set(func(r *ctrProc) { c.edit(r, m.pid) })
			got, err := m.validate(liveCtx())
			if err == nil {
				t.Fatalf("accepted: %+v", got)
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
				errors.Is(err, svcctl.ErrNotStarted) {
				t.Errorf("refusal %v is not a definite refusal", err)
			}
			if strings.HasPrefix(c.want, "runs as") {
				if !strings.HasSuffix(err.Error(), c.want) {
					t.Errorf("error %q does not end with %q", err, c.want)
				}
			} else if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %q does not name the %s", err, c.want)
			}
			if strings.Contains(err.Error(), "init system") {
				t.Errorf("error %q has the host wording", err)
			}
			m.noSignal(t)
		})
	}
}

// nginx-docker-runtime TC-ERR21: A PID namespace that changed after the pin is refused as a
// container restart
// Owner WI 4.1. Type: unit. Requirements: FR-9, FR-5.
func TestDockerMasterNamespaceChanged(t *testing.T) {
	m := newMasterRig(t, nil)
	if _, err := m.validate(liveCtx()); err != nil {
		t.Fatalf("pin: %v", err)
	}
	m.r.set(func(r *ctrProc) { r.ns[m.pid] = ctrOtherPIDNS })
	calls := len(m.f.Calls())
	_, err := m.validate(liveCtx())
	want := fmt.Sprintf("main pid %d is in PID namespace %s, not container nginx's %s: the container restarted "+
		"during the operation", m.pid, ctrOtherPIDNS, ctrMasterPIDNS)
	if err == nil || err.Error() != want {
		t.Errorf("validate after the change: %v, want %q", err, want)
	}
	if n := len(m.f.Calls()); n != calls {
		t.Errorf("the second validate made %d Engine requests", n-calls)
	}
}

// nginx-docker-runtime TC-ERR22: A reused PID during the pin is refused
// Owner WI 4.1. Type: unit. Requirements: FR-9, ASM-4 (D-4).
func TestDockerMasterPinPIDReuse(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(ctr *fakeCtr)
	}{
		{"StartedAt changed, same Pid", func(ctr *fakeCtr) { ctr.startedAt = ctr.startedAt.Add(3 * time.Second) }},
		{"Pid changed", func(ctr *fakeCtr) {
			ctr.pid += 7
			ctr.startedAt = ctr.startedAt.Add(3 * time.Second)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMasterRig(t, nil)
			last, _ := m.d.target.lastInspect()
			var once sync.Once
			m.r.set(func(r *ctrProc) {
				r.onNS = func(int) {
					once.Do(func() {
						defer m.f.lock()()
						c.change(m.f.ctr)
					})
				}
			})
			_, err := m.validate(liveCtx())
			if err == nil {
				t.Fatal("accepted a container that started again during the pin")
			}
			for _, rd := range m.r.Reads() {
				if !strings.HasPrefix(rd, "PIDNamespace") {
					t.Errorf("a validateMaster check ran before the refusal: %s", rd)
				}
			}
			now, _ := m.d.target.lastInspect()
			msg := err.Error()
			if !strings.Contains(msg, "started again") || !strings.Contains(msg, last.State.StartedAt) ||
				!strings.Contains(msg, now.State.StartedAt) {
				t.Errorf("error %q does not name the start change (%s → %s)", msg, last.State.StartedAt,
					now.State.StartedAt)
			}
			if m.d.pidNS != "" {
				t.Errorf("a namespace was pinned: %q", m.d.pidNS)
			}
		})
	}
}

// nginx-docker-runtime TC-ERR23: A running container with no main PID is a definite refusal
// naming the container
// Owner WI 4.1. Type: unit. Requirements: FR-9.
func TestDockerMasterNoPID(t *testing.T) {
	m := newMasterRig(t, nil)
	calls := len(m.f.Calls())
	_, err := m.d.validate(liveCtx(), m.r, 0, DefaultNginx)
	const want = "the container nginx reports no main pid (0)"
	if err == nil || err.Error() != want {
		t.Errorf("validate(0): %v, want %q", err, want)
	}
	if err != nil && (strings.Contains(err.Error(), "the init system reports no main pid") ||
		errors.Is(err, svcctl.ErrNotStarted) || errors.Is(err, context.Canceled)) {
		t.Errorf("validate(0): %v is not the docker policy's definite refusal", err)
	}
	if n := len(m.f.Calls()); n != calls {
		t.Errorf("validate(0) made %d Engine requests", n-calls)
	}
	if len(m.r.Reads()) != 0 {
		t.Errorf("validate(0) read /proc: %v", m.r.Reads())
	}
}

// nginx-docker-runtime TC-113: The namespace pin's inspect honours the caller's context
// Owner WI 4.1. Type: integration. Requirements: FR-9, NFR-2 (F7).
func TestDockerMasterPinHonoursContext(t *testing.T) {
	byID := "/containers/" + fakePlaceholderID + "/json"
	var proxy *connProxy
	m := newMasterRig(t, func(f *fakeEngine) string {
		proxy = newConnProxy(t, f.socket, byID)
		return proxy.socket
	})
	m.f.hangPath(byID)

	// Step 1: cancelled 100 ms after the call starts.
	ctx, cancel := context.WithCancel(liveCtx())
	timer := time.AfterFunc(100*time.Millisecond, cancel)
	began := time.Now()
	_, err := m.validate(ctx)
	elapsed := time.Since(began)
	timer.Stop()
	cancel()
	if !errors.Is(err, context.Canceled) {
		t.Errorf("step 1: %v, want context.Canceled", err)
	}
	if limit := 100*time.Millisecond + boundSlack; elapsed > limit {
		t.Errorf("step 1 took %s, want at most %s (stateTimeout 10s)", elapsed, limit)
	}
	if m.d.pidNS != "" {
		t.Errorf("step 1 pinned %q", m.d.pidNS)
	}
	waitClosed := func(step string) {
		t.Helper()
		deadline := time.Now().Add(boundSlack)
		for {
			carried, open := proxy.carriedOpen()
			if carried > 0 && open == 0 {
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("%s: %d connections carried the hung inspect, %d not closed by the client", step,
					carried, open)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitClosed("step 1")

	// Step 2: already cancelled.
	ctx2, cancel2 := context.WithCancel(liveCtx())
	cancel2()
	calls := len(m.f.Calls())
	began = time.Now()
	_, err = m.validate(ctx2)
	if el := time.Since(began); el > boundSlack {
		t.Errorf("step 2 took %s", el)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("step 2: %v, want context.Canceled", err)
	}
	if m.d.pidNS != "" {
		t.Errorf("step 2 pinned %q", m.d.pidNS)
	}
	if n := len(m.f.Calls()); n != calls {
		t.Errorf("step 2 sent %d requests with a cancelled context", n-calls)
	}
	waitClosed("step 2")

	// A later call with a live context pins afresh.
	func() { defer m.f.lock()(); m.f.hangPaths = nil }()
	before := m.inspects()
	if _, err := m.validate(liveCtx()); err != nil {
		t.Fatalf("a live call after the cancelled pins: %v", err)
	}
	if m.inspects() != before+1 || m.d.pidNS != ctrMasterPIDNS {
		t.Errorf("the live call did not pin afresh: %d inspects, pinned %q", m.inspects()-before, m.d.pidNS)
	}

	// Step 3: the host policy ignores the context.
	ns, whose, err := hostMasterPolicy.wantNS(ctx2, m.r)
	if err != nil || ns != ctrHostPIDNS || whose != "pid 1's" {
		t.Errorf("host wantNS with a cancelled context: %q, %q, %v; want %q", ns, whose, err, ctrHostPIDNS)
	}
}
