// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Tests of planning/nginx-docker-runtime/test-cases.md TC-37 to TC-44,
// TC-E6, TC-E7, TC-ERR14 and TC-ERR15 (WI 3.1): the nexusd side of docker
// mode, the capability check, the status read and the reload admission,
// against the fake Engine of WI 2.1 driven through the real moby client.

package nginx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"

	"github.com/mauktik/nexus/internal/apitypes"
	"github.com/mauktik/nexus/internal/config"
	"github.com/mauktik/nexus/internal/detach"
	"github.com/mauktik/nexus/internal/problem"
	"github.com/mauktik/nexus/internal/providers/nginx/spec"
	"github.com/mauktik/nexus/internal/svcctl"
)

// dockerRig is a docker-mode provider over the fake Engine. The container
// nginx runs with the captured parent bind (inspect-running.json) whose
// source is rewritten to <tmp>/srv/nginx, and the host includeDir is
// <tmp>/srv/nginx/conf.d, trusted through the includeDirUID seam. The exec
// hook answers `nginx -v` with the captured output (exec-version.json).
type dockerRig struct {
	f       *fakeEngine
	p       *Provider
	opsDir  string
	srv     string // the bind's host source
	inc     string // the host includeDir
	version string // the version exec-version.json's output names

	mu     sync.Mutex
	socket string // what Options.DockerSocket returns
}

func (r *dockerRig) setSocket(s string) { r.mu.Lock(); r.socket = s; r.mu.Unlock() }

func (r *dockerRig) sock() string { r.mu.Lock(); defer r.mu.Unlock(); return r.socket }

// newDockerRig builds the rig with the container running. opts, when set,
// edits the provider's Options, and edit the decoded nginx section.
func newDockerRig(t *testing.T, opts func(*Options), edit func(*config.NginxConfig)) *dockerRig {
	t.Helper()
	stderr := textOf(fixtureExec(t, "exec-version.json").Start.Frames)
	m := versionRE.FindStringSubmatch(stderr)
	if m == nil {
		t.Fatalf("exec-version.json has no version: %q", stderr)
	}
	f := newFakeEngine(t)
	root := t.TempDir()
	r := &dockerRig{f: f, srv: filepath.Join(root, "srv", "nginx"), version: m[1], socket: f.socket}
	r.inc = filepath.Join(r.srv, "conf.d")
	if err := os.MkdirAll(r.inc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(r.inc, 0o755); err != nil {
		t.Fatal(err)
	}
	setIncludeDirUID(t, uint32(os.Getuid()))
	f.setMounts(capturedMounts(t, r.srv))
	f.setExecHook(writeHook("", stderr, 0))
	f.start()

	plat := alpine
	o := Options{Host: "h1", Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Platform: &plat,
		Detach: detachAvailable, Nginx: filepath.Join(root, "host", "nginx"), DockerSocket: r.sock}
	if opts != nil {
		opts(&o)
	}
	r.p = New(o)
	if err := r.p.Configure(func(into any) error {
		if err := dockerSection("nginx", DefaultNginx, r.inc)(into); err != nil {
			return err
		}
		if edit != nil {
			edit(into.(*config.NginxConfig))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.opsDir = t.TempDir()
	r.p.UseOpsDir(r.opsDir)
	r.p.executable = func() (string, error) { return "/usr/sbin/nexusd", nil }
	return r
}

// capturedMounts is inspect-running.json's Mounts, with the bind's source
// /srv/nginx rewritten to srv.
func capturedMounts(t *testing.T, srv string) []container.MountPoint {
	t.Helper()
	ms := fixtureInspect(t, "inspect-running.json").Mounts
	if len(ms) != 1 || ms[0].Type != mount.TypeBind || ms[0].Source != "/srv/nginx" || ms[0].Destination != "/etc/nginx" {
		t.Fatalf("inspect-running.json Mounts = %+v; want the parent bind /srv/nginx -> /etc/nginx", ms)
	}
	ms[0].Source = srv
	return ms
}

// stopFake stops the container as `docker stop` does: exited 0 at a new
// FinishedAt.
func (f *fakeEngine) stopFake() { defer f.lock()(); f.settle(); f.doStop(f.ctr) }

// fakeEdit runs edit on the container under the fake's lock.
func (f *fakeEngine) fakeEdit(edit func(c *fakeCtr)) { defer f.lock()(); edit(f.ctr) }

// statCalls counts the fake's ContainerStatPath calls.
func statCalls(f *fakeEngine) int {
	n := 0
	for _, c := range f.Calls() {
		if c.Method == http.MethodHead && strings.HasSuffix(c.Path, "/archive") {
			n++
		}
	}
	return n
}

// callLine is a call as "METHOD path".
func callLine(c fakeEngineCall) string { return c.Method + " " + c.Path }

// statusOf reads the status and returns its one resource.
func statusOf(t *testing.T, p *Provider) spec.Service {
	t.Helper()
	l, err := p.status(context.Background(), spec.StatusInput{})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if len(l.Items) != 1 {
		t.Fatalf("status items = %d; want 1", len(l.Items))
	}
	return l.Items[0]
}

// wantProblem checks that err is a problem of slug whose detail holds every
// fragment, and returns it.
func wantProblem(t *testing.T, what string, err error, slug problem.Slug, fragments ...string) *problem.Error {
	t.Helper()
	var pe *problem.Error
	if !errors.As(err, &pe) || pe.Slug() != slug {
		t.Fatalf("%s = %v; want %s", what, err, slug)
	}
	for _, fr := range fragments {
		if !strings.Contains(pe.Detail, fr) {
			t.Errorf("%s detail %q does not contain %q", what, pe.Detail, fr)
		}
	}
	return pe
}

// hostDetailKeys are the keys of host mode's preflight details.
var hostDetailKeys = []string{DetailInitSystem, DetailService, DetailIncludeDir, DetailIncludeSuffix,
	DetailDisabledSuffix, DetailVersion}

// nginx-docker-runtime TC-37: Preflight is available for a correctly mounted running container,
// with docker details
// Owner WI 3.1. Type: integration. Requirements: FR-13, FR-7 (OQ-4), D-1.
func TestDockerPreflightAvailable(t *testing.T) {
	r := newDockerRig(t, nil, nil)
	st := r.p.Preflight(context.Background())
	if st.State != apitypes.ProviderEnabled {
		t.Fatalf("Preflight = %s %q; want available", st.State, st.Reason)
	}
	s := r.p.Settings()
	want := map[string]any{DetailInitSystem: "docker", DetailService: "nginx", DetailIncludeDir: r.inc,
		DetailIncludeSuffix: s.IncludeSuffix, DetailDisabledSuffix: s.DisabledSuffix, DetailVersion: ""}
	if !maps.Equal(st.Details, want) {
		t.Errorf("details = %v; want %v", st.Details, want)
	}
	if got := slices.Sorted(maps.Keys(st.Details)); !slices.Equal(got, slices.Sorted(slices.Values(hostDetailKeys))) {
		t.Errorf("detail keys = %v; want the host keys %v", got, hostDetailKeys)
	}
	if r.f.Pings() == 0 {
		t.Error("no Ping reached the fake")
	}
	var got []string
	for _, c := range r.f.Calls() {
		got = append(got, callLine(c))
	}
	wantCalls := []string{"GET /info", "GET /containers/nginx/json", "HEAD /containers/" + fakePlaceholderID + "/archive"}
	if !slices.Equal(got, wantCalls) {
		t.Errorf("calls = %q; want %q", got, wantCalls)
	}
	if cs := r.f.Calls(); len(cs) == 3 && cs[2].Query.Get("path") != DefaultNginx {
		t.Errorf("ContainerStatPath path = %q; want %s", cs[2].Query.Get("path"), DefaultNginx)
	}
	if m := r.f.mutating(); len(m) != 0 {
		t.Errorf("mutating calls %+v; want none", m)
	}
	// nexusd's side has no ProcReader at all: its source reads no /proc
	// path and names no ProcReader (D-1, A-16).
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "dockerprovider.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BasicLit:
			if strings.Contains(x.Value, "/proc") {
				t.Errorf("%s: dockerprovider.go has the literal %s", fset.Position(x.Pos()), x.Value)
			}
		case *ast.Ident:
			if strings.Contains(x.Name, "ProcReader") {
				t.Errorf("%s: dockerprovider.go names %s", fset.Position(x.Pos()), x.Name)
			}
		}
		return true
	})
}

// nginx-docker-runtime TC-38: Each FR-13 item fails alone with its own reason
// Owner WI 3.1. Type: integration. Requirements: FR-13, CON-5, A-17, A-19.
func TestDockerPreflightEachItemFails(t *testing.T) {
	const con5 = "rootless Docker and user-namespace remapping are not supported"
	securityOf := func(t *testing.T, name string) []string {
		var info struct{ SecurityOptions []string }
		if err := json.Unmarshal(fixtureBytes(t, name), &info); err != nil || len(info.SecurityOptions) == 0 {
			t.Fatalf("%s: %+v, %v", name, info, err)
		}
		return info.SecurityOptions
	}
	statOf := func(r *dockerRig) container.PathStat {
		var st container.PathStat
		r.f.fakeEdit(func(c *fakeCtr) { st = c.stats[DefaultNginx] })
		return st
	}
	type row struct {
		name      string
		change    func(t *testing.T, r *dockerRig) (fragments []string, revert func())
		hostEqual bool // the reason is byte-identical to host mode's for the same directory
	}
	rows := []row{
		{name: "1 socket absent", change: func(t *testing.T, r *dockerRig) ([]string, func()) {
			s := filepath.Join(t.TempDir(), "absent.sock")
			r.setSocket(s)
			return []string{s}, func() { r.setSocket(r.f.socket) }
		}},
		{name: "2 socket refused", change: func(t *testing.T, r *dockerRig) ([]string, func()) {
			s := refusedSocket(t)
			r.setSocket(s)
			return []string{s}, func() { r.setSocket(r.f.socket) }
		}},
		{name: "3 rootless", change: func(t *testing.T, r *dockerRig) ([]string, func()) {
			r.f.setSecurityOptions(securityOf(t, "info-rootless.json"))
			return []string{con5}, func() { r.f.setSecurityOptions(securityOf(t, "info-rootful.json")) }
		}},
		{name: "4 userns", change: func(t *testing.T, r *dockerRig) ([]string, func()) {
			r.f.setSecurityOptions(securityOf(t, "info-userns.json"))
			return []string{con5}, func() { r.f.setSecurityOptions(securityOf(t, "info-rootful.json")) }
		}},
		{name: "5 UsernsMode private", change: func(t *testing.T, r *dockerRig) ([]string, func()) {
			r.f.fakeEdit(func(c *fakeCtr) { c.usernsMode = "private" })
			return []string{con5}, func() { r.f.fakeEdit(func(c *fakeCtr) { c.usernsMode = "" }) }
		}},
		{name: "6 inspect 404", change: func(t *testing.T, r *dockerRig) ([]string, func()) {
			r.f.removeContainer()
			return []string{"container nginx does not exist"}, func() {
				defer r.f.lock()()
				r.f.ctr, r.f.gone = r.f.gone[len(r.f.gone)-1], r.f.gone[:len(r.f.gone)-1]
			}
		}},
		{name: "7 frozen", change: func(t *testing.T, r *dockerRig) ([]string, func()) {
			r.f.setStatus("frozen")
			return []string{"container nginx", "frozen"}, r.f.start
		}},
		{name: "8 no covering bind", change: func(t *testing.T, r *dockerRig) ([]string, func()) {
			other := filepath.Join(filepath.Dir(r.srv), "other")
			r.f.setMounts([]container.MountPoint{
				{Type: mount.TypeBind, Source: other, Destination: "/etc/other", RW: true},
				{Type: mount.TypeVolume, Name: "cache", Source: "/var/lib/docker/volumes/cache/_data",
					Destination: "/var/cache/nginx", RW: true},
				{Type: mount.TypeBind, Source: r.srv + "/certs", Destination: "/etc/certs"},
			})
			return []string{fmt.Sprintf("no mount of container nginx covers includeDir %s at /etc/nginx/conf.d; "+
					"its bind mounts: %s -> /etc/other, %s/certs -> /etc/certs", r.inc, other, r.srv)},
				func() { r.f.setMounts(capturedMounts(t, r.srv)) }
		}},
		{name: "9 includeDir group-writable", hostEqual: true, change: func(t *testing.T, r *dockerRig) ([]string, func()) {
			if err := os.Chmod(r.inc, 0o775); err != nil {
				t.Fatal(err)
			}
			return []string{r.inc, "writable by its group or by others"}, func() {
				if err := os.Chmod(r.inc, 0o755); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{name: "10 detach unavailable", change: func(t *testing.T, r *dockerRig) ([]string, func()) {
			r.p.detach = func() detach.Availability {
				return detach.Availability{Reason: "no supervisor can start a detached operation here"}
			}
			return []string{"nginx changes run only as detached operations: no supervisor can start a detached " +
				"operation here"}, func() { r.p.detach = detachAvailable }
		}},
		{name: "11 stat symlink", change: func(t *testing.T, r *dockerRig) ([]string, func()) {
			old := statOf(r)
			r.f.setStat(DefaultNginx, container.PathStat{Name: "nginx", Size: 12, Mode: os.ModeSymlink | 0o777,
				LinkTarget: "/usr/sbin/nginx-debug"})
			return []string{DefaultNginx, "not a regular file"}, func() { r.f.setStat(DefaultNginx, old) }
		}},
		{name: "12 stat 0644", change: func(t *testing.T, r *dockerRig) ([]string, func()) {
			old := statOf(r)
			st := old
			st.Mode = 0o644
			r.f.setStat(DefaultNginx, st)
			return []string{DefaultNginx, "not executable"}, func() { r.f.setStat(DefaultNginx, old) }
		}},
		{name: "13 stat 404", change: func(t *testing.T, r *dockerRig) ([]string, func()) {
			old := statOf(r)
			r.f.fakeEdit(func(c *fakeCtr) { delete(c.stats, DefaultNginx) })
			return []string{DefaultNginx, "does not exist in container nginx"}, func() { r.f.setStat(DefaultNginx, old) }
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newDockerRig(t, nil, nil)
			ctx := context.Background()
			if st := r.p.Preflight(ctx); st.State != apitypes.ProviderEnabled {
				t.Fatalf("before the change: %s %q; want available", st.State, st.Reason)
			}
			fragments, revert := row.change(t, r)
			st := r.p.Preflight(ctx)
			if st.State != apitypes.ProviderUnavailable {
				t.Fatalf("Preflight = %s; want unavailable", st.State)
			}
			for _, fr := range fragments {
				if !strings.Contains(st.Reason, fr) {
					t.Errorf("reason %q does not contain %q", st.Reason, fr)
				}
			}
			if row.hostEqual {
				if host := hostPreflightReason(t, r.inc); st.Reason != host {
					t.Errorf("reason %q; want host mode's %q byte for byte", st.Reason, host)
				}
			}
			revert()
			if st := r.p.Preflight(ctx); st.State != apitypes.ProviderEnabled {
				t.Errorf("after the revert: %s %q; want available", st.State, st.Reason)
			}
		})
	}
}

// hostPreflightReason is host mode's preflight reason for includeDir inc,
// with every earlier host item passing: an executable nginx, detach, and a
// known running service.
func hostPreflightReason(t *testing.T, inc string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "nginx")
	writeFakeNginx(t, bin, "1.26.3", false, "")
	var calls atomic.Int64
	plat := alpine
	p := New(Options{Host: "h1", Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Platform: &plat,
		Services: countingController{&calls}, Detach: detachAvailable, Nginx: bin})
	if err := p.Configure(func(into any) error {
		into.(*config.NginxConfig).IncludeDir = inc
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	st := p.Preflight(context.Background())
	if st.State != apitypes.ProviderUnavailable {
		t.Fatalf("host Preflight = %s; want unavailable", st.State)
	}
	return st.Reason
}

// nginx-docker-runtime TC-39: mountCoverage accepts a parent-directory bind and refuses every
// shadowing or non-bind layout
// Owner WI 3.1. Type: unit. Requirements: FR-13 (item 4), ASM-2, OOS-7, A-18.
func TestMountCoverage(t *testing.T) {
	const host, ctr = "/srv/nginx/conf.d", "/etc/nginx/conf.d"
	bind := func(src, dst string) container.MountPoint {
		return container.MountPoint{Type: mount.TypeBind, Source: src, Destination: dst, RW: true}
	}
	volume := func(name, dst string) container.MountPoint {
		return container.MountPoint{Type: mount.TypeVolume, Name: name, Source: "/var/lib/docker/volumes/" + name +
			"/_data", Destination: dst, RW: true}
	}
	tmpfs := func(dst string) container.MountPoint {
		return container.MountPoint{Type: mount.TypeTmpfs, Destination: dst, RW: true}
	}
	parent := bind("/srv/nginx", "/etc/nginx")
	ro := parent
	ro.RW = false
	for _, row := range []struct {
		n            int
		mounts       []container.MountPoint
		ctr          string
		ok, notABind bool
	}{
		{n: 1, mounts: []container.MountPoint{parent}, ok: true},
		{n: 2, mounts: []container.MountPoint{bind(host, ctr)}, ok: true},
		{n: 3, mounts: []container.MountPoint{parent, volume("vol", ctr)}},
		{n: 4, mounts: []container.MountPoint{parent, bind("/srv/other", ctr)}},
		{n: 5, mounts: []container.MountPoint{parent, bind(host, ctr)}, ok: true},
		{n: 6, mounts: []container.MountPoint{volume("nginxconf", ctr)}, notABind: true},
		{n: 7, mounts: []container.MountPoint{tmpfs(ctr)}, notABind: true},
		{n: 8, mounts: []container.MountPoint{parent}, ctr: "/etc/nginx/sites"},
		{n: 9, mounts: []container.MountPoint{bind("/", "/host")}, ctr: "/host/srv/nginx/conf.d", ok: true},
		{n: 10, mounts: []container.MountPoint{bind("/srv/nginx-old", "/etc/nginx")}},
		{n: 11, mounts: []container.MountPoint{parent, tmpfs(ctr + "/cache")}, ok: true},
		{n: 12, mounts: []container.MountPoint{ro}, ok: true},
		{n: 13},
	} {
		t.Run(fmt.Sprint(row.n), func(t *testing.T) {
			hostDir, ctrDir := host, ctr
			if row.ctr != "" {
				ctrDir = row.ctr
			}
			ok, reason := mountCoverage(row.mounts, hostDir, ctrDir)
			if ok != row.ok {
				t.Fatalf("mountCoverage = %v, %q; want %v", ok, reason, row.ok)
			}
			if ok {
				if reason != "" {
					t.Errorf("reason %q for a covering layout; want none", reason)
				}
				return
			}
			for _, s := range []string{hostDir, ctrDir} {
				if !strings.Contains(reason, s) {
					t.Errorf("reason %q does not name %s", reason, s)
				}
			}
			for _, m := range row.mounts {
				listed := strings.Contains(reason, m.Source+" -> "+m.Destination)
				if m.Type == mount.TypeBind && !listed {
					t.Errorf("reason %q does not list the bind %s -> %s", reason, m.Source, m.Destination)
				}
				if m.Type != mount.TypeBind && (listed || (m.Source != "" && strings.Contains(reason, m.Source))) {
					t.Errorf("reason %q lists the %s mount at %s; want only the binds", reason, m.Type, m.Destination)
				}
			}
			if row.notABind && !strings.Contains(reason, "not a bind") {
				t.Errorf("reason %q does not say the mount is not a bind", reason)
			}
		})
	}
}

// nginx-docker-runtime TC-40: Preflight follows the container's state and mounts on each call
// Owner WI 3.1. Type: integration (live-state). Requirements: FR-13.
func TestDockerPreflightFollowsChanges(t *testing.T) {
	r := newDockerRig(t, nil, nil)
	ctx := context.Background()
	if st := r.p.Preflight(ctx); st.State != apitypes.ProviderEnabled {
		t.Fatalf("step 1: %s %q; want available", st.State, st.Reason)
	}
	r.f.stopFake()
	var old container.PathStat
	r.f.fakeEdit(func(c *fakeCtr) { old = c.stats[DefaultNginx]; delete(c.stats, DefaultNginx) })
	stats := statCalls(r.f)
	if st := r.p.Preflight(ctx); st.State != apitypes.ProviderEnabled {
		t.Errorf("step 3 (stopped): %s %q; want available", st.State, st.Reason)
	}
	if n := statCalls(r.f) - stats; n != 0 {
		t.Errorf("step 3 made %d ContainerStatPath calls; want none for a stopped container", n)
	}
	r.f.setMounts([]container.MountPoint{{Type: mount.TypeVolume, Name: "nginxconf",
		Source: "/var/lib/docker/volumes/nginxconf/_data", Destination: "/etc/nginx/conf.d", RW: true}})
	st := r.p.Preflight(ctx)
	if st.State != apitypes.ProviderUnavailable || !strings.Contains(st.Reason, "no mount of container nginx covers") {
		t.Errorf("step 5: %s %q; want unavailable with the coverage reason", st.State, st.Reason)
	}
	r.f.setMounts(capturedMounts(t, r.srv))
	r.f.setStat(DefaultNginx, old)
	if st := r.p.Preflight(ctx); st.State != apitypes.ProviderEnabled {
		t.Errorf("step 7: %s %q; want available", st.State, st.Reason)
	}
}

// nginx-docker-runtime TC-41: Status reports the container's state, since and main PID, and
// follows changes
// Owner WI 3.1. Type: integration (live-state). Requirements: FR-7, FR-4, OQ-4.
func TestDockerStatusFollowsContainer(t *testing.T) {
	r := newDockerRig(t, nil, nil)
	mc := mobyClient(t, r.f.socket)
	versionExecs := func() int {
		n := 0
		for _, c := range execCreates(t, r.f) {
			if slices.Equal(c.Cmd, []string{DefaultNginx, "-v"}) {
				n++
			}
		}
		return n
	}
	check := func(step string, svc spec.Service, in container.InspectResponse, state string, pid bool,
		since string) {
		t.Helper()
		p := svc.Properties
		if p.State != state {
			t.Errorf("%s: state %q; want %q", step, p.State, state)
		}
		if want := dockerTime(since); p.Since == nil || want == nil || !p.Since.Equal(*want) {
			t.Errorf("%s: since %v; want %s", step, p.Since, since)
		}
		switch {
		case pid && (p.MainPID == nil || *p.MainPID != in.State.Pid || in.State.Pid == 0):
			t.Errorf("%s: mainPid %v; want State.Pid %d", step, p.MainPID, in.State.Pid)
		case !pid && p.MainPID != nil:
			t.Errorf("%s: mainPid %d; want null", step, *p.MainPID)
		}
		if p.InitSystem != "docker" || p.Service != "nginx" || p.IncludeDir != r.inc {
			t.Errorf("%s: initSystem %q, service %q, includeDir %q; want docker, nginx, %s", step, p.InitSystem,
				p.Service, p.IncludeDir, r.inc)
		}
		if p.Version != r.version {
			t.Errorf("%s: version %q; want %q", step, p.Version, r.version)
		}
	}

	in1 := inspectOf(t, mc, "nginx")
	check("step 1", statusOf(t, r.p), in1, "running", true, in1.State.StartedAt)
	if n := versionExecs(); n != 1 {
		t.Errorf("step 1: %d exec -v; want 1", n)
	}

	r.f.stopFake()
	in2 := inspectOf(t, mc, "nginx")
	check("step 3", statusOf(t, r.p), in2, "stopped", false, in2.State.FinishedAt)
	if n := versionExecs(); n != 1 {
		t.Errorf("step 3: %d exec -v; want still 1 (the cached version, A-21)", n)
	}

	r.f.start()
	in3 := inspectOf(t, mc, "nginx")
	if in3.State.Pid == in1.State.Pid {
		t.Fatalf("the restarted fake kept Pid %d", in1.State.Pid)
	}
	check("step 5", statusOf(t, r.p), in3, "running", true, in3.State.StartedAt)
}

// nginx-docker-runtime TC-42: A stopped container with nothing cached reports an empty version
// without an exec
// Owner WI 3.1. Type: integration. Requirements: FR-7, A-21 (D-2).
func TestDockerStatusStoppedNoVersion(t *testing.T) {
	r := newDockerRig(t, nil, nil)
	r.f.stopFake()
	svc := statusOf(t, r.p)
	b, err := json.Marshal(svc.Properties)
	if err != nil {
		t.Fatal(err)
	}
	var props map[string]any
	if err := json.Unmarshal(b, &props); err != nil {
		t.Fatal(err)
	}
	if v, ok := props["version"]; !ok || v != "" {
		t.Errorf("version = %#v (present %v); want the string \"\"", v, ok)
	}
	if v, ok := props["mainPid"]; !ok || v != nil {
		t.Errorf("mainPid = %#v (present %v); want null", v, ok)
	}
	if n := len(execCreates(t, r.f)); n != 0 {
		t.Errorf("%d ExecCreate calls; want none", n)
	}
}

// nginx-docker-runtime TC-43: admitReload uses the container state
// Owner WI 3.1. Type: integration. Requirements: FR-9, FR-4 (D-14, A-52).
func TestDockerAdmitReload(t *testing.T) {
	for _, row := range []struct {
		name  string
		set   func(f *fakeEngine)
		state string // "" admits
	}{
		{"running", func(*fakeEngine) {}, ""},
		{"exited 0", (*fakeEngine).stopFake, "stopped"},
		{"exited 1", func(f *fakeEngine) {
			f.stopFake()
			f.fakeEdit(func(c *fakeCtr) { c.exitCode = 1 })
		}, "failed"},
		{"restarting", func(f *fakeEngine) { f.setStatus("restarting") }, "starting"},
		{"paused", (*fakeEngine).pause, "unknown"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newDockerRig(t, nil, nil)
			row.set(r.f)
			err := r.p.admitReload(context.Background(), spec.ServiceActionInput{})
			if row.state == "" {
				if err != nil {
					t.Errorf("admitReload = %v; want admitted", err)
				}
			} else {
				pe := wantProblem(t, "admitReload", err, problem.NginxNotRunning, "container nginx")
				if got := pe.Extensions["state"]; got != row.state {
					t.Errorf("state extension %v; want %q", got, row.state)
				}
			}
			if m := r.f.mutating(); len(m) != 0 {
				t.Errorf("mutating calls %+v; want none", m)
			}
			if ents, err := os.ReadDir(r.opsDir); err != nil || len(ents) != 0 {
				t.Errorf("operations directory: %v, %v; want empty (no operation)", ents, err)
			}
		})
	}
}

// connCounter serves the fake's handler on its own socket and counts the
// connections open on it (http.Server.ConnState).
type connCounter struct {
	socket string
	open   atomic.Int64
}

func countConns(t *testing.T, f *fakeEngine) *connCounter {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ng")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	c := &connCounter{socket: filepath.Join(dir, "c.sock")}
	ln, err := net.Listen("unix", c.socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(f.serve), ReadHeaderTimeout: 5 * time.Second,
		ConnState: func(_ net.Conn, s http.ConnState) {
			switch s {
			case http.StateNew:
				c.open.Add(1)
			case http.StateClosed, http.StateHijacked:
				c.open.Add(-1)
			}
		}}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return c
}

// nginx-docker-runtime TC-44: nexusd-side docker reads open a client per read, close it, and
// leave nothing running
// Owner WI 3.1. Type: integration. Requirements: NFR-6.
func TestDockerReadsLeaveNothingBehind(t *testing.T) {
	r := newDockerRig(t, nil, nil)
	cc := countConns(t, r.f)
	r.setSocket(cc.socket)
	ctx := context.Background()
	// One read before the baseline, so the goroutines the runtime starts
	// once (the netpoller's) are in it.
	if st := r.p.Preflight(ctx); st.State != apitypes.ProviderEnabled {
		t.Fatalf("Preflight = %s %q; want available", st.State, st.Reason)
	}
	// settle polls, for at most 2 s, until no connection is open and the
	// goroutine count is at most base, and returns the count.
	settle := func(base int) int {
		deadline := time.Now().Add(2 * time.Second)
		for {
			n := runtime.NumGoroutine()
			if (n <= base && cc.open.Load() == 0) || time.Now().After(deadline) {
				return n
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	settle(0) // the warm-up's connections close
	time.Sleep(50 * time.Millisecond)
	base := runtime.NumGoroutine()

	for range 10 {
		if st := r.p.Preflight(ctx); st.State != apitypes.ProviderEnabled {
			t.Fatalf("Preflight = %s %q", st.State, st.Reason)
		}
		statusOf(t, r.p)
		if err := r.p.admitReload(ctx, spec.ServiceActionInput{}); err != nil {
			t.Fatalf("admitReload = %v", err)
		}
	}
	n := settle(base)
	if o := cc.open.Load(); o != 0 {
		t.Errorf("%d connections to the Engine still open; want 0", o)
	}
	if n > base {
		t.Errorf("%d goroutines; want at most the %d before the reads", n, base)
	}
	buf := make([]byte, 1<<20)
	if stacks := string(buf[:runtime.Stack(buf, true)]); strings.Contains(stacks, "moby/moby/client") {
		t.Errorf("a goroutine of the moby client is still running:\n%s", stacks)
	}

	calls, pings := len(r.f.Calls()), r.f.Pings()
	time.Sleep(2 * time.Second)
	if c, p := len(r.f.Calls()), r.f.Pings(); c != calls || p != pings {
		t.Errorf("the Engine got %d calls and %d pings while idle; want none (no background polling)",
			c-calls, p-pings)
	}
}

// nginx-docker-runtime TC-E6: A dead container in preflight
// Owner WI 3.1. Type: integration. Requirements: FR-13 (item 3), FR-4.
func TestDockerPreflightDead(t *testing.T) {
	var fx struct{ Message string }
	if err := json.Unmarshal(fixtureBytes(t, "start-dead.json"), &fx); err != nil || fx.Message == "" {
		t.Fatalf("start-dead.json: %+v, %v", fx, err)
	}
	r := newDockerRig(t, nil, nil)
	r.f.setStatus("dead")
	if st := r.p.Preflight(context.Background()); st.State != apitypes.ProviderEnabled {
		t.Errorf("Preflight of a dead container = %s %q; want available", st.State, st.Reason)
	}
	if n := statCalls(r.f); n != 0 {
		t.Errorf("%d ContainerStatPath calls; want none for a container that is not running", n)
	}
	c := testController(t, r.f, 30*time.Second, nil)
	if st, err := c.Status(context.Background(), "nginx"); err != nil || st.State != svcctl.Failed {
		t.Fatalf("Status of dead = %+v, %v; want failed", st, err)
	}
	_, err := c.Do(context.Background(), svcctl.Start, "nginx")
	if !errors.Is(err, svcctl.ErrNotStarted) || !strings.Contains(fmt.Sprint(err), fx.Message) {
		t.Errorf("Do(Start) of dead = %v; want ErrNotStarted quoting %q", err, fx.Message)
	}
}

// nginx-docker-runtime TC-E7: A container named with a leading slash, or by ID, gives a clean
// service and resource ID
// Owner WI 3.1. Type: integration. Requirements: FR-2, OQ-4, A-22.
func TestDockerContainerNameForms(t *testing.T) {
	for _, row := range []struct{ name, service, inspect string }{
		{"/nginx", "nginx", "/containers/nginx/json"},
		{fakePlaceholderID, fakePlaceholderID, "/containers/" + fakePlaceholderID + "/json"},
	} {
		t.Run(row.service[:5], func(t *testing.T) {
			r := newDockerRig(t, nil, func(c *config.NginxConfig) { c.Container.Name = row.name })
			svc := statusOf(t, r.p)
			st := r.p.Preflight(context.Background())
			if st.State != apitypes.ProviderEnabled {
				t.Fatalf("Preflight = %s %q; want available", st.State, st.Reason)
			}
			if svc.Properties.Service != row.service || st.Details[DetailService] != row.service {
				t.Errorf("service %q, detail %v; want %q", svc.Properties.Service, st.Details[DetailService],
					row.service)
			}
			if strings.Contains(svc.ID, "//") || svc.Name != row.service {
				t.Errorf("resource ID %q, name %q; want no // and the name %q", svc.ID, svc.Name, row.service)
			}
			for k, v := range st.Details {
				if strings.Contains(fmt.Sprint(v), "//") {
					t.Errorf("detail %s = %v contains //", k, v)
				}
			}
			for _, c := range r.f.Calls() {
				if c.Method == http.MethodGet && strings.HasPrefix(c.Path, "/containers/") && strings.HasSuffix(c.Path, "/json") &&
					c.Path != row.inspect {
					t.Errorf("inspect %s; want %s", c.Path, row.inspect)
				}
			}
		})
	}
}

// nginx-docker-runtime TC-ERR14: Status with an unreachable socket or a missing container is
// dependency-unavailable
// Owner WI 3.1. Type: integration. Requirements: FR-7.
func TestDockerStatusUnavailable(t *testing.T) {
	t.Run("absent socket", func(t *testing.T) {
		r := newDockerRig(t, nil, nil)
		s := filepath.Join(t.TempDir(), "absent.sock")
		r.setSocket(s)
		_, err := r.p.status(context.Background(), spec.StatusInput{})
		wantProblem(t, "status", err, problem.DependencyUnavailable, s)
	})
	t.Run("no container", func(t *testing.T) {
		r := newDockerRig(t, nil, nil)
		cc := countConns(t, r.f)
		r.setSocket(cc.socket)
		r.f.removeContainer()
		_, err := r.p.status(context.Background(), spec.StatusInput{})
		wantProblem(t, "status", err, problem.DependencyUnavailable, "container nginx")
		deadline := time.Now().Add(2 * time.Second)
		for cc.open.Load() != 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if o := cc.open.Load(); o != 0 {
			t.Errorf("%d connections still open; want 0: the client was not closed", o)
		}
	})
}

// nginx-docker-runtime TC-ERR15: A hung Engine never holds status or preflight past the read
// bound
// Owner WI 3.1. Type: integration. Requirements: NFR-2, FR-13 (item 1).
func TestDockerReadsHungBounded(t *testing.T) {
	const S = 500 * time.Millisecond
	r := newDockerRig(t, nil, func(c *config.NginxConfig) { c.StateTimeout = S })
	r.f.setHang(true)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			_, err := r.p.status(context.Background(), spec.StatusInput{})
			if el := time.Since(start); el > S+boundSlack {
				t.Errorf("caller %d: status took %s; want at most %s", i, el, S+boundSlack)
			}
			var pe *problem.Error
			if !errors.As(err, &pe) || pe.Slug() != problem.DependencyUnavailable ||
				!strings.Contains(pe.Detail, r.f.socket) || !strings.Contains(pe.Detail, S.String()) {
				t.Errorf("caller %d: status = %v; want dependency-unavailable naming %s and %s", i, err, r.f.socket, S)
			}
			start = time.Now()
			st := r.p.Preflight(context.Background())
			if el := time.Since(start); el > S+boundSlack {
				t.Errorf("caller %d: Preflight took %s; want at most %s", i, el, S+boundSlack)
			}
			if st.State != apitypes.ProviderUnavailable || !strings.Contains(st.Reason, r.f.socket) ||
				!strings.Contains(st.Reason, S.String()) {
				t.Errorf("caller %d: Preflight = %s %q; want unavailable naming %s and %s", i, st.State, st.Reason,
					r.f.socket, S)
			}
		}()
	}
	wg.Wait()
}
