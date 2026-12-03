// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Tests of planning/nginx-docker-runtime/test-cases.md TC-18, TC-19, TC-20,
// TC-21, TC-22 and TC-E1 (WI 2.1): the Engine access in engine.go, and the
// fake Engine of fakeengine_test.go pinned to the captures in
// testdata/docker.

package nginx

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/mauktik/nexus/internal/config"
	"github.com/mauktik/nexus/internal/dockerengine"
	"github.com/mauktik/nexus/internal/providers/docker"
	"github.com/mauktik/nexus/internal/svcctl"
)

const dockerFixtures = "testdata/docker"

// fakeExecPlaceholder is the exec ID of every exec fixture.
const fakeExecPlaceholder = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

func fixtureBytes(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dockerFixtures, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func fixtureInspect(t testing.TB, name string) container.InspectResponse {
	t.Helper()
	var r container.InspectResponse
	if err := json.Unmarshal(fixtureBytes(t, name), &r); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return r
}

func fixtureMessage(t testing.TB, name string) string {
	t.Helper()
	var m struct{ Message string }
	if err := json.Unmarshal(fixtureBytes(t, name), &m); err != nil || m.Message == "" {
		t.Fatalf("%s: no message (%v)", name, err)
	}
	return m.Message
}

// statusFixture is a .txt fixture: a status line and headers.
type statusFixture struct {
	status int
	header http.Header
}

func fixtureStatus(t testing.TB, name string) statusFixture {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(string(fixtureBytes(t, name))), "\n")
	f := strings.Fields(lines[0])
	if len(f) < 2 || f[0] != "HTTP/1.1" {
		t.Fatalf("%s: status line %q", name, lines[0])
	}
	code, err := strconv.Atoi(f[1])
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	for _, l := range lines[1:] {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			t.Fatalf("%s: header %q", name, l)
		}
		h.Add(k, strings.TrimSpace(v))
	}
	return statusFixture{code, h}
}

type execFrame struct {
	Stream byte
	Text   string
}

type execFixture struct {
	Create struct {
		Status  int
		Request container.ExecCreateRequest
		Body    struct {
			ID string `json:"Id"`
		}
	}
	Start struct {
		Status      int
		ContentType string
		Frames      []execFrame
	}
	Inspect struct {
		Status int
		Body   container.ExecInspectResponse
	}
}

func fixtureExec(t testing.TB, name string) execFixture {
	t.Helper()
	var x execFixture
	if err := json.Unmarshal(fixtureBytes(t, name), &x); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return x
}

// engineFixtureRow is one row of testdata/docker/README.md's table.
type engineFixtureRow struct {
	file, engine, digest, command, date, status, synthetic string
}

func engineFixtureRows(t testing.TB) map[string]engineFixtureRow {
	t.Helper()
	rows := map[string]engineFixtureRow{}
	for line := range strings.Lines(string(fixtureBytes(t, "README.md"))) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		c := strings.Split(strings.Trim(line, "|"), " | ")
		if len(c) != 7 {
			t.Fatalf("README row with %d columns: %s", len(c), line)
		}
		for i := range c {
			c[i] = strings.TrimSpace(c[i])
		}
		r := engineFixtureRow{strings.Trim(c[0], "`"), c[1], c[2], c[3], c[4], c[5], c[6]}
		if _, dup := rows[r.file]; dup {
			t.Errorf("README: two rows for %s", r.file)
		}
		rows[r.file] = r
	}
	return rows
}

// mobyClient is a real moby client of the fake.
func mobyClient(t testing.TB, socket string) *client.Client {
	t.Helper()
	c, err := dockerengine.NewClient(socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func inspectOf(t testing.TB, c *client.Client, ref string) container.InspectResponse {
	t.Helper()
	r, err := c.ContainerInspect(context.Background(), ref, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatalf("inspect %s: %v", ref, err)
	}
	return r.Container
}

const zeroTime = "0001-01-01T00:00:00Z"

// sameInspect compares every field the production code reads. PIDs and
// times are capture-time values, so for those the class is compared: a
// zero Pid, an unset (zero) time, and that a set time parses.
func sameInspect(t testing.TB, label string, got, want container.InspectResponse) {
	t.Helper()
	gs, ws := got.State, want.State
	if gs == nil || ws == nil {
		t.Fatalf("%s: State %v / %v", label, gs, ws)
	}
	type st struct {
		Status                                       container.ContainerState
		Running, Paused, Restarting, OOMKilled, Dead bool
		ExitCode                                     int
		PidZero, StartedUnset, FinishedUnset         bool
	}
	cls := func(s *container.State) st {
		return st{s.Status, s.Running, s.Paused, s.Restarting, s.OOMKilled, s.Dead, s.ExitCode, s.Pid == 0,
			s.StartedAt == zeroTime, s.FinishedAt == zeroTime}
	}
	if cls(gs) != cls(ws) {
		t.Errorf("%s: State %+v; the capture's %+v", label, cls(gs), cls(ws))
	}
	for _, ts := range []string{gs.StartedAt, gs.FinishedAt} {
		if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
			t.Errorf("%s: time %q: %v", label, ts, err)
		}
	}
	if got.RestartCount != want.RestartCount || got.Name != want.Name || got.ID != want.ID {
		t.Errorf("%s: RestartCount, Name, Id %d %q %q; the capture's %d %q %q", label, got.RestartCount, got.Name,
			got.ID, want.RestartCount, want.Name, want.ID)
	}
	gc, wc := got.Config, want.Config
	if !slices.Equal(gc.Env, wc.Env) || gc.Tty != wc.Tty || gc.Hostname != wc.Hostname ||
		!reflect.DeepEqual(gc.StopTimeout, wc.StopTimeout) {
		t.Errorf("%s: Config {Env %q Tty %v Hostname %q StopTimeout %v}; the capture's {%q %v %q %v}", label, gc.Env,
			gc.Tty, gc.Hostname, gc.StopTimeout, wc.Env, wc.Tty, wc.Hostname, wc.StopTimeout)
	}
	if got.HostConfig.UsernsMode != want.HostConfig.UsernsMode {
		t.Errorf("%s: UsernsMode %q; the capture's %q", label, got.HostConfig.UsernsMode, want.HostConfig.UsernsMode)
	}
	type mnt struct {
		Type        string
		Source, Dst string
		RW          bool
	}
	ms := func(m []container.MountPoint) []mnt {
		var r []mnt
		for _, x := range m {
			r = append(r, mnt{string(x.Type), x.Source, x.Destination, x.RW})
		}
		return r
	}
	if !slices.Equal(ms(got.Mounts), ms(want.Mounts)) {
		t.Errorf("%s: Mounts %+v; the capture's %+v", label, ms(got.Mounts), ms(want.Mounts))
	}
}

// rawStatus is the status of one raw request to the fake.
func rawStatus(t testing.TB, f *fakeEngine, method, path string, body string) int {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	resp, _ := fakeRaw(t, f.socket, method, "/v"+fakeAPIVersion+path, r)
	return resp.StatusCode
}

// demux splits a multiplexed stream into its frames.
func demux(t testing.TB, b []byte) []execFrame {
	t.Helper()
	var fr []execFrame
	for len(b) > 0 {
		if len(b) < 8 {
			t.Fatalf("a %d-byte tail is not a frame", len(b))
		}
		n := binary.BigEndian.Uint32(b[4:8])
		if b[0] != 1 && b[0] != 2 || uint32(len(b)-8) < n {
			t.Fatalf("bad frame header % x", b[:8])
		}
		fr = append(fr, execFrame{b[0], string(b[8 : 8+n])})
		b = b[8+n:]
	}
	return fr
}

func streamsOf(fr []execFrame) []byte {
	var s []byte
	for _, f := range fr {
		if !slices.Contains(s, f.Stream) {
			s = append(s, f.Stream)
		}
	}
	slices.Sort(s)
	return s
}

func textOf(fr []execFrame) string {
	var b strings.Builder
	for _, f := range fr {
		b.WriteString(f.Text)
	}
	return b.String()
}

// fakeNginxFor installs fakenginx with an includeDir holding files, and
// makes the fake's exec hook run it.
func fakeNginxFor(t *testing.T, f *fakeEngine, files map[string]string) {
	t.Helper()
	root := t.TempDir()
	inc := filepath.Join(root, "conf.d")
	if err := os.MkdirAll(inc, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTree(t, inc, files)
	bin := filepath.Join(root, "nginx")
	installFakeNginx(t, bin, fakeDirs(t, root, inc))
	f.useFakeNginx(bin)
}

// rawExec creates and starts an exec without the moby client, as the
// capture's curl did (start without the upgrade), and inspects it.
func rawExec(t *testing.T, f *fakeEngine, req container.ExecCreateRequest) (int, int, []execFrame, string, int,
	container.ExecInspectResponse) {
	t.Helper()
	b, _ := json.Marshal(req)
	resp, body := fakeRaw(t, f.socket, http.MethodPost, "/v"+fakeAPIVersion+"/containers/nginx/exec", bytes.NewReader(b))
	var created struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
		t.Fatalf("exec create %d %s", resp.StatusCode, body)
	}
	sresp, sbody := fakeRaw(t, f.socket, http.MethodPost, "/v"+fakeAPIVersion+"/exec/"+created.ID+"/start",
		strings.NewReader(`{"Detach":false,"Tty":false}`))
	iresp, ibody := fakeRaw(t, f.socket, http.MethodGet, "/v"+fakeAPIVersion+"/exec/"+created.ID+"/json", nil)
	var ins container.ExecInspectResponse
	if err := json.Unmarshal(ibody, &ins); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, sresp.StatusCode, demux(t, sbody), sresp.Header.Get("Content-Type"), iresp.StatusCode, ins
}

// nginx-docker-runtime TC-18: newEngine wraps the shared dockerengine.NewClient, socket check
// included, and never returns a typed nil
// Owner WI 2.1. Type: unit. Requirements: FR-3, CON-3, OOS-2 (D-11, review F1 and F8).
func TestNewEngineUsesSharedConstruction(t *testing.T) {
	sockets := []string{"", "run/docker.sock", "unix:///run/docker.sock", "tcp://127.0.0.1:2375", "/run/do\x00cker.sock"}
	for _, s := range sockets {
		var eng engineAPI
		eng, err := newEngine(s)
		if err == nil || !strings.Contains(err.Error(), "providers.docker.socket") {
			t.Errorf("newEngine(%q): %v; want an error naming providers.docker.socket", s, err)
		}
		if eng != nil || reflect.ValueOf(eng).IsValid() {
			t.Errorf("newEngine(%q) returned a non-nil engineAPI %#v (a typed nil, F8)", s, eng)
		}
		c, cerr := dockerengine.NewClient(s)
		if c != nil || cerr == nil {
			t.Errorf("dockerengine.NewClient(%q) = %v, %v", s, c, cerr)
		}
		dk := docker.New(docker.Options{Host: "h"})
		derr := dk.Configure(func(into any) error {
			into.(*config.DockerConfig).Socket = s
			return nil
		})
		if err == nil || cerr == nil || derr == nil || err.Error() != cerr.Error() || err.Error() != derr.Error() {
			t.Errorf("socket %q: texts differ, so the construction is not single (CON-3):\n newEngine %v\n "+
				"dockerengine %v\n docker.Configure %v", s, err, cerr, derr)
		}
	}

	// Step 4: the env's close path, with whatever newDockerEnv returned.
	for _, s := range sockets[:3] {
		t.Run("newDockerEnv "+strconv.Quote(s), func(t *testing.T) {
			e, err := func() (e env, err error) {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("newDockerEnv panicked: %v", r)
					}
				}()
				return newDockerEnv(helperInput{Runtime: RuntimeDocker, DockerSocket: s}, io.Discard)
			}()
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("the close path panicked: %v", r)
					}
				}()
				if e.docker != nil && e.docker.close != nil {
					e.docker.close()
				}
			}()
			if err == nil {
				t.Fatalf("newDockerEnv(%q) built an env; want newEngine's error", s)
			}
			_, want := newEngine(s)
			if err.Error() != want.Error() {
				t.Errorf("newDockerEnv: %v; want newEngine's %v", err, want)
			}
		})
	}

	// A valid socket gives a client without connecting.
	f := newFakeEngine(t)
	eng, err := newEngine(f.socket)
	if err != nil || eng == nil {
		t.Fatalf("newEngine(%q) = %v, %v", f.socket, eng, err)
	}
	if err := eng.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if n := len(f.Calls()) + f.Pings(); n != 0 {
		t.Errorf("newEngine and Close made %d requests; want none", n)
	}

	// engine.go's imports, and no net/http in any production file.
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, "engine.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range af.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		first, _, _ := strings.Cut(p, "/")
		ok := !strings.Contains(first, ".") ||
			strings.HasPrefix(p, "github.com/moby/moby/client") || strings.HasPrefix(p, "github.com/moby/moby/api") ||
			strings.HasPrefix(p, "github.com/containerd/errdefs") ||
			p == "github.com/mauktik/nexus/internal/dockerengine" || p == "github.com/mauktik/nexus/internal/svcctl"
		if !ok || p == "net/http" || strings.HasPrefix(p, "net/http/") {
			t.Errorf("engine.go imports %s", p)
		}
	}
	err = filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		pf, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range pf.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == "net/http" || strings.HasPrefix(p, "net/http/") {
				t.Errorf("production file %s imports %s", path, p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// refusedSocket is a socket file whose listener was closed.
func refusedSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ng")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	p := filepath.Join(dir, "r.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: p, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}

// trackedCall makes call through engineCall and keeps the call's own
// Delivery and raw error too.
func trackedCall[T any](ctx context.Context, call func(context.Context) (T, error)) (raw, classified error,
	d *dockerengine.Delivery) {
	_, classified = engineCall(ctx, func(ctx context.Context) (T, error) {
		var tctx context.Context
		tctx, d = dockerengine.Track(ctx)
		v, err := call(tctx)
		raw = err
		return v, err
	})
	return raw, classified, d
}

// nginx-docker-runtime TC-19: engineErr classifies real moby client errors by delivery, as FR-4
// requires
// Owner WI 2.1. Type: integration. Requirements: FR-4, NFR-4 (review F6, A-39).
func TestEngineErrClassification(t *testing.T) {
	const timeout = 200 * time.Millisecond
	inspect := func(eng engineAPI, ref string) func(context.Context) (client.ContainerInspectResult, error) {
		return func(ctx context.Context) (client.ContainerInspectResult, error) {
			return eng.ContainerInspect(ctx, ref, client.ContainerInspectOptions{})
		}
	}
	type row struct {
		name, socket      string
		raw, err          error
		d                 *dockerengine.Delivery
		notStarted, ctxEr bool
	}
	var rows []row
	add := func(name, socket string, raw, err error, d *dockerengine.Delivery) {
		rows = append(rows, row{name: name, socket: socket, raw: raw, err: err, d: d})
	}

	absent := absentSocket(t)
	eng, err := newEngine(absent)
	if err != nil {
		t.Fatal(err)
	}
	closeLater(t, eng)
	raw, cl, d := trackedCall(context.Background(), inspect(eng, "nginx"))
	add("absent", absent, raw, cl, d)

	refused := refusedSocket(t)
	eng, err = newEngine(refused)
	if err != nil {
		t.Fatal(err)
	}
	closeLater(t, eng)
	raw, cl, d = trackedCall(context.Background(), inspect(eng, "nginx"))
	add("refused", refused, raw, cl, d)

	hung := newFakeEngine(t)
	hung.setHang(true)
	eng, _ = newEngine(hung.socket)
	closeLater(t, eng)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	raw, cl, d = trackedCall(ctx, inspect(eng, "nginx"))
	cancel()
	add("hung", hung.socket, raw, cl, d)

	f := newFakeEngine(t)
	eng, _ = newEngine(f.socket)
	closeLater(t, eng)
	raw, cl, d = trackedCall(context.Background(), inspect(eng, "nope"))
	add("404", f.socket, raw, cl, d)
	// engineAPI has no ContainerKill (D-15), so the 409 row's kill goes
	// through the raw moby client, with the same tracked context.
	fc := mobyClient(t, f.socket)
	raw, cl, d = trackedCall(context.Background(), func(ctx context.Context) (client.ContainerKillResult, error) {
		return fc.ContainerKill(ctx, "nginx", client.ContainerKillOptions{Signal: "HUP"})
	})
	add("409", f.socket, raw, cl, d)
	f.start()
	f.failWith5xx("/restart", false)
	raw, cl, d = trackedCall(context.Background(), func(ctx context.Context) (client.ContainerRestartResult, error) {
		return eng.ContainerRestart(ctx, "nginx", client.ContainerRestartOptions{})
	})
	add("500", f.socket, raw, cl, d)

	g := newFakeEngine(t)
	g.start()
	gc := mobyClient(t, g.socket)
	before := inspectOf(t, gc, "nginx")
	g.dropAfterEffect("/restart")
	geng, _ := newEngine(g.socket)
	closeLater(t, geng)
	raw, cl, d = trackedCall(context.Background(), func(ctx context.Context) (client.ContainerRestartResult, error) {
		return geng.ContainerRestart(ctx, "nginx", client.ContainerRestartOptions{})
	})
	add("dropped", g.socket, raw, cl, d)

	for _, r := range rows {
		notStarted := errors.Is(r.err, svcctl.ErrNotStarted)
		ctxErr := errors.Is(r.err, context.DeadlineExceeded) || errors.Is(r.err, context.Canceled)
		if r.raw == nil || r.err == nil {
			t.Errorf("%s: no error (%v)", r.name, r.raw)
			continue
		}
		switch r.name {
		case "absent", "refused", "404", "409":
			if !notStarted {
				t.Errorf("%s: %v is not ErrNotStarted", r.name, r.err)
			}
		case "hung":
			if !errors.Is(r.err, context.DeadlineExceeded) || notStarted {
				t.Errorf("hung: %v; want a deadline, not ErrNotStarted", r.err)
			}
		case "500", "dropped":
			if notStarted || ctxErr {
				t.Errorf("%s: %v; want neither ErrNotStarted nor a context error", r.name, r.err)
			}
		}
		if (r.name == "absent" || r.name == "refused") && r.d.Connected() {
			t.Errorf("%s: Connected() true", r.name)
		}
		reason := engineReason(r.socket, r.err, timeout)
		// CR-14, CR-18: each row's reason says what it is, and the absent and
		// refused rows fail as ENOENT and ECONNREFUSED, not as a socket path
		// too long for sun_path (EINVAL).
		// moby wraps the dial error as text, so the premise is checked with
		// a dial of the same path.
		switch r.name {
		case "absent", "refused":
			want := syscall.ENOENT
			if r.name == "refused" {
				want = syscall.ECONNREFUSED
			}
			if c, err := net.Dial("unix", r.socket); !errors.Is(err, want) {
				if c != nil {
					_ = c.Close()
				}
				t.Errorf("%s: a dial of %s fails with %v; want %v", r.name, r.socket, err, want)
			}
		}
		for name, want := range map[string]string{
			"absent":  "the Docker Engine is not reachable at " + r.socket,
			"refused": "the Docker Engine is not reachable at " + r.socket,
			"404":     "refused the request: Error response from daemon: No such container: nope",
			"409":     "refused the request: Error response from daemon: cannot kill container: nginx: ",
			"500":     "failed the request",
			"dropped": "ended before it answered",
		} {
			if r.name == name && !strings.Contains(reason, want) {
				t.Errorf("%s: engineReason %q does not say %q", name, reason, want)
			}
		}
		if r.name != "404" && r.name != "409" && r.name != "500" && !strings.Contains(reason, r.socket) {
			t.Errorf("%s: engineReason %q does not name the socket", r.name, reason)
		}
		if r.name == "hung" && !strings.Contains(reason, timeout.String()) {
			t.Errorf("hung: engineReason %q does not name the bound", reason)
		}
		if r.name == "500" && strings.Contains(reason, "injected failure") {
			t.Errorf("500: engineReason %q carries the Engine's body", reason)
		}
		t.Logf("%s: %s", r.name, reason)
	}

	// dropped: possibly delivered, and the restart took effect.
	drop := rows[len(rows)-1]
	if !client.IsErrConnectionFailed(drop.raw) {
		t.Errorf("dropped: moby's raw error %v is not errConnectionFailed: A-39's premise changed", drop.raw)
	}
	if !drop.d.Connected() {
		t.Error("dropped: Connected() false for a request the fake read in full")
	}
	if err := engineErr(drop.raw, nil); errors.Is(err, svcctl.ErrNotStarted) {
		t.Errorf("engineErr(dropped, nil) = %v: a nil Delivery must never read as not started", err)
	}
	after := inspectOf(t, gc, "nginx")
	if after.State.Pid == 0 || after.State.Pid == before.State.Pid || after.State.StartedAt <= before.State.StartedAt {
		t.Errorf("dropped: Pid %d -> %d, StartedAt %s -> %s; want the restart applied", before.State.Pid,
			after.State.Pid, before.State.StartedAt, after.State.StartedAt)
	}

	// Step 5: engine.go never decides delivery from moby's connection
	// predicate, and uses no net/http status.
	src, err := os.ReadFile("engine.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"IsErrConnectionFailed", "http.Status"} {
		if bytes.Contains(src, []byte(bad)) {
			t.Errorf("engine.go contains %s", bad)
		}
	}
	af, err := parser.ParseFile(token.NewFileSet(), "engine.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(af, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && (id.Name == "IsErrConnectionFailed" || strings.HasPrefix(id.Name, "Status")) {
			t.Errorf("engine.go uses the identifier %s", id.Name)
		}
		return true
	})
}

// fixtureCheck puts the fake in the state a row describes, makes its
// request and compares the answer with the fixture. It returns the HTTP
// statuses it observed, in the README's form.
type fixtureCheck func(t *testing.T) string

// nginx-docker-runtime TC-20: The fake Engine returns what the captured Engine returned for every
// fixture
// Owner WI 2.1. Type: integration. Requirements: NFR-4.
func TestFakeEngineMatchesCapturedFixtures(t *testing.T) {
	ctx := context.Background()
	inspectRow := func(name string, prepare func(f *fakeEngine, c *client.Client)) fixtureCheck {
		return func(t *testing.T) string {
			f := newFakeEngine(t)
			c := mobyClient(t, f.socket)
			want := fixtureInspect(t, name)
			if want.Config.StopTimeout != nil {
				f.setStopTimeout(want.Config.StopTimeout) // the knob is set from the fixture (A-11)
			}
			prepare(f, c)
			sameInspect(t, name, inspectOf(t, c, "nginx"), want)
			resp, raw := fakeRaw(t, f.socket, http.MethodGet, "/v"+fakeAPIVersion+"/containers/nginx/json", nil)
			// Config.StopTimeout: present in the fake's answer exactly when
			// it is in the capture.
			has := func(b []byte) bool {
				var m struct{ Config map[string]json.RawMessage }
				if err := json.Unmarshal(b, &m); err != nil {
					t.Fatal(err)
				}
				_, ok := m.Config["StopTimeout"]
				return ok
			}
			if has(raw) != has(fixtureBytes(t, name)) {
				t.Errorf("%s: StopTimeout key in the fake's answer %v, in the capture %v", name, has(raw),
					has(fixtureBytes(t, name)))
			}
			return strconv.Itoa(resp.StatusCode)
		}
	}
	errorRow := func(name string, prepare func(f *fakeEngine), call func(c *client.Client) error,
		method, path, body string) fixtureCheck {
		return func(t *testing.T) string {
			f := newFakeEngine(t)
			c := mobyClient(t, f.socket)
			prepare(f)
			err := call(c)
			if err == nil {
				t.Fatalf("%s: no error", name)
			}
			if want := fixtureMessage(t, name); !strings.HasSuffix(err.Error(), want) {
				t.Errorf("%s: %q; the capture's message %q", name, err, want)
			}
			return strconv.Itoa(rawStatus(t, f, method, path, body))
		}
	}
	execReq := func(t *testing.T) string {
		b, _ := json.Marshal(fixtureExec(t, "exec-t-valid.json").Create.Request)
		return string(b)
	}
	execCreate := func(c *client.Client) error {
		_, err := c.ExecCreate(ctx, "nginx", client.ExecCreateOptions{User: "0", WorkingDir: "/", AttachStdout: true,
			AttachStderr: true, Cmd: []string{"/usr/sbin/nginx", "-t"}})
		return err
	}
	kill := func(c *client.Client) error {
		_, err := c.ContainerKill(ctx, "nginx", client.ContainerKillOptions{Signal: "HUP"})
		return err
	}
	stopped := func(f *fakeEngine) {
		f.start()
		f.mu.Lock()
		f.doStop(f.ctr)
		f.mu.Unlock()
	}
	paused := func(f *fakeEngine) { f.start(); f.pause() }
	statusRow := func(name, method, path string, prepare func(f *fakeEngine)) fixtureCheck {
		return func(t *testing.T) string {
			f := newFakeEngine(t)
			prepare(f)
			c := mobyClient(t, f.socket)
			was := inspectOf(t, c, "nginx")
			got := rawStatus(t, f, method, path, "")
			if want := fixtureStatus(t, name).status; got != want {
				t.Errorf("%s: %d; the capture's %d", name, got, want)
			}
			if now := inspectOf(t, c, "nginx"); now.State.Status != was.State.Status || now.State.Pid != was.State.Pid {
				t.Errorf("%s: the answer changed the state: %s/%d -> %s/%d", name, was.State.Status, was.State.Pid,
					now.State.Status, now.State.Pid)
			}
			return strconv.Itoa(got)
		}
	}
	execRow := func(name string, files map[string]string) fixtureCheck {
		return func(t *testing.T) string {
			want := fixtureExec(t, name)
			f := newFakeEngine(t)
			f.start()
			fakeNginxFor(t, f, files)
			cs, ss, frames, ctype, is, ins := rawExec(t, f, want.Create.Request)
			if !slices.Equal(streamsOf(frames), streamsOf(want.Start.Frames)) {
				t.Errorf("%s: streams %v; the capture's %v (%q)", name, streamsOf(frames), streamsOf(want.Start.Frames),
					textOf(frames))
			}
			if ctype != want.Start.ContentType {
				t.Errorf("%s: start Content-Type %q; the capture's %q", name, ctype, want.Start.ContentType)
			}
			wi := want.Inspect.Body
			if ins.Running != wi.Running || ins.ExitCode == nil || *ins.ExitCode != *wi.ExitCode ||
				(ins.Pid == 0) != (wi.Pid == 0) {
				t.Errorf("%s: ExecInspect Running %v ExitCode %v Pid %d; the capture's %v %d %d", name, ins.Running,
					ins.ExitCode, ins.Pid, wi.Running, *wi.ExitCode, wi.Pid)
			}
			// The texts are fakenginx's (testdata/fakenginx) and the image's
			// nginx; they agree on the verdict.
			for _, s := range []string{textOf(frames), textOf(want.Start.Frames)} {
				switch name {
				case "exec-t-valid.json":
					if !strings.Contains(s, "test is successful") {
						t.Errorf("%s: %q", name, s)
					}
				case "exec-t-invalid.json":
					if !strings.Contains(s, "test failed") {
						t.Errorf("%s: %q", name, s)
					}
				case "exec-version.json":
					if !regexp.MustCompile(`^nginx version: nginx/[0-9]+\.[0-9]+\.[0-9]+\n$`).MatchString(s) {
						t.Errorf("%s: %q", name, s)
					}
				}
			}
			return fmt.Sprintf("%d, %d, %d", cs, ss, is)
		}
	}

	checks := map[string]fixtureCheck{
		"inspect-created.json": inspectRow("inspect-created.json", func(*fakeEngine, *client.Client) {}),
		"inspect-running.json": inspectRow("inspect-running.json", func(f *fakeEngine, _ *client.Client) { f.start() }),
		"inspect-paused.json":  inspectRow("inspect-paused.json", func(f *fakeEngine, _ *client.Client) { paused(f) }),
		"inspect-exited-0.json": inspectRow("inspect-exited-0.json", func(f *fakeEngine, c *client.Client) {
			f.start()
			if _, err := c.ContainerStop(ctx, "nginx", client.ContainerStopOptions{}); err != nil {
				t.Fatal(err)
			}
		}),
		"inspect-exited-1.json": inspectRow("inspect-exited-1.json", func(f *fakeEngine, c *client.Client) {
			f.setModel(fakeExitsOnStart(1, 0, "nginx: [emerg] unknown directive \"INVALID\""))
			if _, err := c.ContainerStart(ctx, "nginx", client.ContainerStartOptions{}); err != nil {
				t.Fatal(err)
			}
		}),
		"inspect-running-stoptimeout.json": inspectRow("inspect-running-stoptimeout.json",
			func(f *fakeEngine, _ *client.Client) { f.start() }),
		"inspect-404.json": errorRow("inspect-404.json", func(*fakeEngine) {}, func(c *client.Client) error {
			_, err := c.ContainerInspect(ctx, "nope", client.ContainerInspectOptions{})
			if !cerrdefs.IsNotFound(err) {
				t.Errorf("inspect nope: %v is not a not-found", err)
			}
			return err
		}, http.MethodGet, "/containers/nope/json", ""),
		"kill-409-stopped.json": errorRow("kill-409-stopped.json", stopped, kill, http.MethodPost,
			"/containers/nginx/kill?signal=HUP", ""),
		"exec-409-stopped.json": func(t *testing.T) string {
			return errorRow("exec-409-stopped.json", stopped, execCreate, http.MethodPost, "/containers/nginx/exec",
				execReq(t))(t)
		},
		"exec-409-paused.json": func(t *testing.T) string {
			return errorRow("exec-409-paused.json", paused, execCreate, http.MethodPost, "/containers/nginx/exec",
				execReq(t))(t)
		},
		"start-dead.json": errorRow("start-dead.json", func(f *fakeEngine) { f.start(); f.setStatus("dead") },
			func(c *client.Client) error {
				_, err := c.ContainerStart(ctx, "nginx", client.ContainerStartOptions{})
				return err
			}, http.MethodPost, "/containers/nginx/start", ""),
		"kill-paused.txt": func(t *testing.T) string {
			f := newFakeEngine(t)
			paused(f)
			hups := 0
			f.setOnHUP(func() { hups++ })
			if err := kill(mobyClient(t, f.socket)); err != nil {
				t.Errorf("kill HUP while paused: %v; the capture accepted it", err)
			}
			got := rawStatus(t, f, http.MethodPost, "/containers/nginx/kill?signal=HUP", "")
			if hups != 0 {
				t.Errorf("onHUP ran %d times while paused", hups)
			}
			f.unpause()
			if hups != 1 {
				t.Errorf("onHUP ran %d times on unpause; want the one pending HUP", hups)
			}
			return strconv.Itoa(got)
		},
		"stop-304.txt":  statusRow("stop-304.txt", http.MethodPost, "/containers/nginx/stop", stopped),
		"start-304.txt": statusRow("start-304.txt", http.MethodPost, "/containers/nginx/start", (*fakeEngine).start),
		"start-restarting.txt": func(t *testing.T) string {
			return "see TestFakeCrashLoopMatchesCapture"
		},
		"inspect-crashloop.jsonl": func(t *testing.T) string {
			return "see TestFakeCrashLoopMatchesCapture"
		},
		"exec-t-valid.json":   execRow("exec-t-valid.json", map[string]string{"default.conf": "server {}\n"}),
		"exec-t-invalid.json": execRow("exec-t-invalid.json", map[string]string{"x.conf": "INVALID;\n"}),
		"exec-version.json": func(t *testing.T) string {
			x := fixtureExec(t, "exec-version.json")
			if !slices.Equal(x.Create.Request.Cmd, []string{"/usr/sbin/nginx", "-v"}) {
				t.Fatalf("exec-version.json: Cmd %q", x.Create.Request.Cmd)
			}
			return execRow("exec-version.json", nil)(t)
		},
		"exec-env-bare-names.json": func(t *testing.T) string {
			x := fixtureExec(t, "exec-env-bare-names.json")
			readback := strings.Split(strings.TrimSuffix(textOf(x.Start.Frames), "\n"), "\n")
			f := newFakeEngine(t)
			f.start()
			var got []string
			f.setExecHook(func(r *fakeExecRun) int { got = slices.Clone(r.Env); return 0 })
			req := x.Create.Request
			req.Cmd = []string{"/usr/sbin/nginx", "-v"} // the fake runs only nginx (CON-4)
			cs, ss, _, _, is, _ := rawExec(t, f, req)
			if !slices.Equal(got, readback) {
				t.Errorf("the fake's exec environment %q; the captured readback %q (A-8)", got, readback)
			}
			return fmt.Sprintf("%d, %d, %d", cs, ss, is)
		},
		"exec-start-upgrade.txt": func(t *testing.T) string {
			want := fixtureStatus(t, "exec-start-upgrade.txt")
			f := newFakeEngine(t)
			f.start()
			f.setExecHook(func(r *fakeExecRun) int { _, _ = io.WriteString(r.Stderr, "nginx version: x\n"); return 0 })
			c := mobyClient(t, f.socket)
			x, err := c.ExecCreate(ctx, "nginx", client.ExecCreateOptions{User: "0", WorkingDir: "/",
				AttachStdout: true, AttachStderr: true, Cmd: []string{"/usr/sbin/nginx", "-v"}})
			if err != nil {
				t.Fatal(err)
			}
			conn, err := net.Dial("unix", f.socket)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			body := `{"Detach":false,"Tty":false}`
			fmt.Fprintf(conn, "POST /v%s/exec/%s/start HTTP/1.1\r\nHost: example.com\r\nConnection: Upgrade\r\n"+
				"Upgrade: tcp\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", fakeAPIVersion, x.ID,
				len(body), body)
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, k := range []string{"Content-Type", "Connection", "Upgrade"} {
				if resp.Header.Get(k) != want.header.Get(k) {
					t.Errorf("101 header %s %q; the capture's %q", k, resp.Header.Get(k), want.header.Get(k))
				}
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			return strconv.Itoa(resp.StatusCode)
		},
		"stat-nginx.txt":    statRow("stat-nginx.txt", "/usr/sbin/nginx"),
		"stat-errorlog.txt": statRow("stat-errorlog.txt", "/var/log/nginx/error.log"),
		"stat-missing.txt": func(t *testing.T) string {
			f := newFakeEngine(t)
			f.start()
			return strconv.Itoa(rawStatus(t, f, http.MethodHead, "/containers/nginx/archive?path=/etc/nginx/nope", ""))
		},
		"info-rootful.json":  infoRow("info-rootful.json", false),
		"info-rootless.json": infoRow("info-rootless.json", true),
		"info-userns.json":   infoRow("info-userns.json", true),
		"logs-emerg.bin": func(t *testing.T) string {
			want := fixtureBytes(t, "logs-emerg.bin")
			var lines []fakeLogLine
			for _, fr := range demux(t, want) {
				lines = append(lines, fakeLogLine{fr.Stream, fr.Text})
			}
			f := newFakeEngine(t)
			f.setLogs(lines)
			c := mobyClient(t, f.socket)
			read := func(tail string) []byte {
				rc, err := c.ContainerLogs(ctx, "nginx", client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true,
					Tail: tail})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = rc.Close() }()
				b, err := io.ReadAll(rc)
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			if got := read("50"); !bytes.Equal(got, want) {
				t.Errorf("logs: the fake's framed stream differs from the capture (%d vs %d bytes)", len(got), len(want))
			}
			if got := demux(t, read("2")); !slices.Equal(got, demux(t, want)[len(lines)-2:]) {
				t.Errorf("tail 2: %q", got)
			}
			var out, errb bytes.Buffer
			if _, err := stdcopy.StdCopy(&out, &errb, bytes.NewReader(want)); err != nil {
				t.Errorf("stdcopy of the capture: %v", err)
			}
			resp, _ := fakeRaw(t, f.socket, http.MethodGet, "/v"+fakeAPIVersion+"/containers/nginx/logs?stdout=1&stderr=1&tail=50", nil)
			return strconv.Itoa(resp.StatusCode)
		},
	}

	rows := engineFixtureRows(t)
	entries, err := os.ReadDir(dockerFixtures)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || name == "README.md" {
			continue
		}
		check, ok := checks[name]
		if !ok {
			t.Errorf("%s: no fidelity check", name)
			continue
		}
		t.Run(name, func(t *testing.T) {
			got := check(t)
			if strings.HasPrefix(got, "see ") {
				return
			}
			if want := rows[name].status; got != want {
				t.Errorf("status %s; the README row's %s", got, want)
			}
		})
	}
}

func statRow(name, path string) fixtureCheck {
	return func(t *testing.T) string {
		want := fixtureStatus(t, name)
		b, err := base64.StdEncoding.DecodeString(want.header.Get("X-Docker-Container-Path-Stat"))
		if err != nil {
			t.Fatal(err)
		}
		var ws container.PathStat
		if err := json.Unmarshal(b, &ws); err != nil {
			t.Fatal(err)
		}
		f := newFakeEngine(t)
		f.start()
		r, err := mobyClient(t, f.socket).ContainerStatPath(context.Background(), "nginx",
			client.ContainerStatPathOptions{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		if r.Stat.Mode != ws.Mode || r.Stat.LinkTarget != ws.LinkTarget || r.Stat.Name != ws.Name {
			t.Errorf("%s: %+v; the capture's %+v", name, r.Stat, ws)
		}
		return strconv.Itoa(rawStatus(t, f, http.MethodHead, "/containers/nginx/archive?path="+path, ""))
	}
}

func infoRow(name string, knob bool) fixtureCheck {
	return func(t *testing.T) string {
		var want struct{ SecurityOptions []string }
		if err := json.Unmarshal(fixtureBytes(t, name), &want); err != nil {
			t.Fatal(err)
		}
		f := newFakeEngine(t)
		if knob {
			f.setSecurityOptions(want.SecurityOptions) // a synthetic row: the knob is the fixture
		}
		r, err := mobyClient(t, f.socket).Info(context.Background(), client.InfoOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(r.Info.SecurityOptions, want.SecurityOptions) {
			t.Errorf("%s: SecurityOptions %q; the capture's %q", name, r.Info.SecurityOptions, want.SecurityOptions)
		}
		return strconv.Itoa(rawStatus(t, f, http.MethodGet, "/info", ""))
	}
}

// nginx-docker-runtime TC-21: Every Engine fixture has provenance and is scrubbed
// Owner WI 2.1. Type: unit. Requirements: NFR-4, CON-1.
func TestDockerFixtureProvenanceAndScrub(t *testing.T) {
	rows := engineFixtureRows(t)
	entries, err := os.ReadDir(dockerFixtures)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() && e.Name() != "README.md" {
			files[e.Name()] = true
			if _, ok := rows[e.Name()]; !ok {
				t.Errorf("%s has no README row", e.Name())
			}
		}
	}
	readme := string(fixtureBytes(t, "README.md"))
	if strings.Contains(readme, "UNCONFIRMED") {
		t.Error("README: a row is still UNCONFIRMED")
	}
	for name, r := range rows {
		if !files[name] {
			t.Errorf("README row %s names no file", name)
		}
		for i, v := range []string{r.engine, r.digest, r.command, r.date, r.status, r.synthetic} {
			if v == "" {
				t.Errorf("README row %s: column %d is empty", name, i+2)
			}
		}
		synthetic := strings.HasPrefix(r.synthetic, "yes")
		switch name {
		case "info-rootless.json", "info-userns.json":
			if !synthetic || !strings.Contains(r.synthetic, "edited from info-rootful.json") {
				t.Errorf("%s: synthetic %q; want edited from info-rootful.json", name, r.synthetic)
			}
		case "start-dead.json":
			if !synthetic || !strings.Contains(r.synthetic, "daemon/start.go validateState") || r.status != "409" {
				t.Errorf("start-dead.json: synthetic %q, status %s", r.synthetic, r.status)
			}
			if m := fixtureMessage(t, name); m != "container is marked for removal and cannot be started" {
				t.Errorf("start-dead.json: message %q", m)
			}
		default:
			if synthetic {
				t.Errorf("%s is marked synthetic: only the info variants and start-dead.json are", name)
			}
		}
	}

	ipv4 := regexp.MustCompile(`\b[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\b`)
	ipv6 := regexp.MustCompile(`[0-9A-Fa-f]{0,4}(?::[0-9A-Fa-f]{0,4}){2,7}`)
	absPath := regexp.MustCompile(`(?:^|[\s"'=:(\[,])(/[A-Za-z0-9._/*~-]*)`)
	hex64 := regexp.MustCompile(`[0-9a-f]{64}`)
	allowedPath := []string{"/srv/nginx", "/etc/nginx", "/usr/sbin", "/usr/bin", "/sbin", "/bin", "/var/log/nginx",
		"/var/cache/nginx", "/run", "/proc", "/dev", "/docker-entrypoint", "/Users/devuser",
		// Beyond TC-21's list: the official image's own PATH entries and
		// runc's HOME for user 0, as the captures show them.
		"/usr/local/sbin", "/usr/local/bin", "/root"}
	docRanges := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("2001:db8::/32")}
	for name := range files {
		b := fixtureBytes(t, name)
		text := string(b)
		for _, m := range ipv4.FindAllString(text, -1) {
			a, err := netip.ParseAddr(m)
			if err != nil {
				continue
			}
			if !a.IsUnspecified() && !slices.ContainsFunc(docRanges, func(p netip.Prefix) bool { return p.Contains(a) }) {
				t.Errorf("%s: IPv4 literal %s", name, m)
			}
		}
		for _, m := range ipv6.FindAllString(text, -1) {
			a, err := netip.ParseAddr(m)
			if err != nil || a.Is4() {
				continue
			}
			if m != "::" && m != "::1" && !docRanges[4].Contains(a) {
				t.Errorf("%s: IPv6 literal %s", name, m)
			}
		}
		for _, m := range absPath.FindAllStringSubmatch(text, -1) {
			p := m[1]
			if p == "/" || p == "/nginx" || strings.HasPrefix(p, "/nginx-old-") {
				continue // the root, and the container's Name
			}
			if !slices.ContainsFunc(allowedPath, func(a string) bool {
				return p == a || strings.HasPrefix(p, a+"/") || (a == "/docker-entrypoint" && strings.HasPrefix(p, a))
			}) {
				t.Errorf("%s: path %s", name, p)
			}
		}
		if regexp.MustCompile(`\w@\w`).MatchString(text) {
			t.Errorf("%s: an email address", name)
		}
		for _, loc := range hex64.FindAllStringIndex(text, -1) {
			h := text[loc[0]:loc[1]]
			if h != fakePlaceholderID && h != fakeExecPlaceholder && !strings.HasSuffix(text[:loc[0]], "sha256:") {
				t.Errorf("%s: a 64-hex ID %s that is not a placeholder", name, h[:12])
			}
		}
		if !strings.HasSuffix(name, ".json") && !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		var docs []map[string]any
		for line := range strings.Lines(text) {
			if !strings.HasSuffix(name, ".jsonl") {
				line = text
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			docs = append(docs, m)
			if !strings.HasSuffix(name, ".jsonl") {
				break
			}
		}
		for _, d := range docs {
			for _, k := range []string{"NetworkSettings", "GraphDriver", "LogPath", "ResolvConfPath", "HostsPath",
				"HostnamePath"} {
				if _, ok := d[k]; ok {
					t.Errorf("%s: key %s", name, k)
				}
			}
			if hc, ok := d["HostConfig"].(map[string]any); ok {
				if _, ok := hc["LogConfig"]; ok {
					t.Errorf("%s: HostConfig.LogConfig", name)
				}
			}
			if n, ok := d["Name"].(string); ok && n != "/nginx" && !strings.HasPrefix(n, "/nginx-old-") {
				t.Errorf("%s: Name %q", name, n)
			}
			cfg, ok := d["Config"].(map[string]any)
			if !ok {
				continue
			}
			if _, ok := cfg["Labels"]; ok {
				t.Errorf("%s: Config.Labels", name)
			}
			if h, ok := cfg["Hostname"]; ok && h != fakePlaceholderID[:12] {
				t.Errorf("%s: Config.Hostname %v", name, h)
			}
			env, _ := cfg["Env"].([]any)
			for _, e := range env {
				k, _, _ := strings.Cut(e.(string), "=")
				if k != "PATH" && k != "PKG_RELEASE" && k != "DYNPKG_RELEASE" && !strings.HasPrefix(k, "NGINX_") &&
					!strings.HasPrefix(k, "NJS_") && !strings.HasPrefix(k, "ACME_") {
					t.Errorf("%s: Config.Env key %s is not the official image's own", name, k)
				}
			}
		}
	}
}

// probeTB stands in for a testing.T to observe what the fake's cleanups
// report: it collects Cleanup functions and Errorf calls, and passes
// everything else to the real test.
type probeTB struct {
	testing.TB
	mu       sync.Mutex
	errs     []string
	cleanups []func()
}

func (p *probeTB) Cleanup(fn func()) { p.mu.Lock(); p.cleanups = append(p.cleanups, fn); p.mu.Unlock() }

func (p *probeTB) Errorf(format string, a ...any) {
	p.mu.Lock()
	p.errs = append(p.errs, fmt.Sprintf(format, a...))
	p.mu.Unlock()
}

func (p *probeTB) Error(a ...any) { p.Errorf("%s", fmt.Sprint(a...)) }

func (p *probeTB) runCleanups() []string {
	for i := len(p.cleanups) - 1; i >= 0; i-- {
		p.cleanups[i]()
	}
	p.cleanups = nil
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.errs)
}

// nginx-docker-runtime TC-22: The fake Engine encodes the NFR-4 constraints
// Owner WI 2.1. Type: integration. Requirements: NFR-4, OOS-1, CON-4.
func TestFakeEngineEncodesConstraints(t *testing.T) {
	ctx := context.Background()
	kill := func(c *client.Client, sig string) error {
		_, err := c.ContainerKill(ctx, "nginx", client.ContainerKillOptions{Signal: sig})
		return err
	}
	execT := client.ExecCreateOptions{User: "0", WorkingDir: "/", AttachStdout: true, AttachStderr: true,
		Cmd: []string{"/usr/sbin/nginx", "-t"}}
	stop := func(t *testing.T, c *client.Client) {
		if _, err := c.ContainerStop(ctx, "nginx", client.ContainerStopOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("1 inspect of an unknown name is 404", func(t *testing.T) {
		f := newFakeEngine(t)
		_, err := mobyClient(t, f.socket).ContainerInspect(ctx, "nope", client.ContainerInspectOptions{})
		if !cerrdefs.IsNotFound(err) || rawStatus(t, f, http.MethodGet, "/containers/nope/json", "") != 404 {
			t.Errorf("inspect nope: %v", err)
		}
	})
	t.Run("2 kill HUP: 409 when stopped, accepted when paused", func(t *testing.T) {
		f := newFakeEngine(t)
		c := mobyClient(t, f.socket)
		f.start()
		stop(t, c)
		err := kill(c, "HUP")
		if !cerrdefs.IsConflict(err) || !strings.HasSuffix(err.Error(), fixtureMessage(t, "kill-409-stopped.json")) {
			t.Errorf("kill while stopped: %v", err)
		}
		// The capture (kill-paused.txt) accepts a HUP to a paused container:
		// nginx gets it when thawed.
		hups := 0
		f.setOnHUP(func() { hups++ })
		f.start()
		f.pause()
		if err := kill(c, "HUP"); err != nil {
			t.Errorf("kill while paused: %v; the capture answered %d", err, fixtureStatus(t, "kill-paused.txt").status)
		}
		f.unpause()
		if hups != 1 {
			t.Errorf("onHUP ran %d times; want once, on unpause", hups)
		}
	})
	t.Run("3 exec create is 409 when stopped or paused", func(t *testing.T) {
		f := newFakeEngine(t)
		c := mobyClient(t, f.socket)
		f.start()
		f.pause()
		_, err := c.ExecCreate(ctx, "nginx", execT)
		if !cerrdefs.IsConflict(err) || !strings.HasSuffix(err.Error(), fixtureMessage(t, "exec-409-paused.json")) {
			t.Errorf("exec while paused: %v", err)
		}
		f.unpause()
		stop(t, c)
		_, err = c.ExecCreate(ctx, "nginx", execT)
		if !cerrdefs.IsConflict(err) || !strings.HasSuffix(err.Error(), fixtureMessage(t, "exec-409-stopped.json")) {
			t.Errorf("exec while stopped: %v", err)
		}
	})
	t.Run("4 stop when stopped and start when running are 304", func(t *testing.T) {
		f := newFakeEngine(t)
		c := mobyClient(t, f.socket)
		f.start()
		stop(t, c)
		was := inspectOf(t, c, "nginx")
		if _, err := c.ContainerStop(ctx, "nginx", client.ContainerStopOptions{}); err != nil {
			t.Errorf("stop while stopped: %v; moby returns nil for a 304", err)
		}
		if got := rawStatus(t, f, http.MethodPost, "/containers/nginx/stop", ""); got != 304 {
			t.Errorf("stop while stopped: %d", got)
		}
		if now := inspectOf(t, c, "nginx"); !reflect.DeepEqual(now.State, was.State) {
			t.Errorf("stop while stopped changed the state: %+v -> %+v", was.State, now.State)
		}
		f.start()
		was = inspectOf(t, c, "nginx")
		if _, err := c.ContainerStart(ctx, "nginx", client.ContainerStartOptions{}); err != nil {
			t.Errorf("start while running: %v", err)
		}
		if got := rawStatus(t, f, http.MethodPost, "/containers/nginx/start", ""); got != 304 {
			t.Errorf("start while running: %d", got)
		}
		if now := inspectOf(t, c, "nginx"); !reflect.DeepEqual(now.State, was.State) {
			t.Errorf("start while running changed the state: %+v -> %+v", was.State, now.State)
		}
	})
	t.Run("5 restart answers after the new Pid", func(t *testing.T) {
		f := newFakeEngine(t)
		c := mobyClient(t, f.socket)
		f.start()
		was := inspectOf(t, c, "nginx")
		got := make(chan container.InspectResponse, 1)
		if _, err := c.ContainerRestart(ctx, "nginx", client.ContainerRestartOptions{}); err != nil {
			t.Fatal(err)
		}
		go func() {
			r, err := c.ContainerInspect(ctx, "nginx", client.ContainerInspectOptions{})
			if err != nil {
				t.Error(err)
			}
			got <- r.Container
		}()
		now := <-got
		if now.State.Pid == 0 || now.State.Pid == was.State.Pid || now.State.StartedAt <= was.State.StartedAt {
			t.Errorf("after restart: Pid %d -> %d, StartedAt %s -> %s", was.State.Pid, now.State.Pid,
				was.State.StartedAt, now.State.StartedAt)
		}
		stop(t, c)
		if _, err := c.ContainerRestart(ctx, "nginx", client.ContainerRestartOptions{}); err != nil {
			t.Fatal(err)
		}
		if s := inspectOf(t, c, "nginx").State; s.Status != "running" || s.Pid == 0 {
			t.Errorf("restart while stopped: %s, Pid %d; want it started", s.Status, s.Pid)
		}
	})
	t.Run("6 not running means Pid 0 and unset times", func(t *testing.T) {
		f := newFakeEngine(t)
		c := mobyClient(t, f.socket)
		if s := inspectOf(t, c, "nginx").State; s.Pid != 0 || s.StartedAt != zeroTime || s.FinishedAt != zeroTime {
			t.Errorf("never started: Pid %d StartedAt %s FinishedAt %s", s.Pid, s.StartedAt, s.FinishedAt)
		}
		f.start()
		stop(t, c)
		if s := inspectOf(t, c, "nginx").State; s.Pid != 0 || s.Running {
			t.Errorf("stopped: Pid %d Running %v", s.Pid, s.Running)
		}
	})
	t.Run("7 the exit code is only in ExecInspect", func(t *testing.T) {
		f := newFakeEngine(t)
		f.start()
		fakeNginxFor(t, f, map[string]string{"x.conf": "INVALID;\n"})
		f.inspectRunningOnce()
		c := mobyClient(t, f.socket)
		x, err := c.ExecCreate(ctx, "nginx", execT)
		if err != nil {
			t.Fatal(err)
		}
		a, err := c.ExecAttach(ctx, x.ID, client.ExecAttachOptions{})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(a.Reader)
		a.Close()
		if err != nil {
			t.Fatal(err)
		}
		frames := demux(t, raw)
		// demux accepts only stdout and stderr frames: the stream carries
		// nginx's output and nothing else, no exit status.
		if !strings.Contains(textOf(frames), "test failed") || !slices.Equal(streamsOf(frames), []byte{2}) {
			t.Errorf("stream %v %q", streamsOf(frames), textOf(frames))
		}
		first, err := c.ExecInspect(ctx, x.ID, client.ExecInspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		second, err := c.ExecInspect(ctx, x.ID, client.ExecInspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !first.Running || second.Running || second.ExitCode != 1 {
			t.Errorf("inspects after EOF: Running %v then %v, ExitCode %d; want true, false, 1", first.Running,
				second.Running, second.ExitCode)
		}
	})
	t.Run("8 the strictness cleanup reports a denied exec or kill", func(t *testing.T) {
		probe := &probeTB{TB: t}
		f := newFakeEngine(probe)
		defer probe.runCleanups()
		f.start()
		c := mobyClient(t, f.socket)
		for _, o := range []client.ExecCreateOptions{
			{User: "0", WorkingDir: "/", Cmd: []string{"/bin/sh", "-c", "id"}},
			{User: "0", WorkingDir: "/", TTY: true, Cmd: []string{"/usr/sbin/nginx", "-t"}},
			{User: "101", WorkingDir: "/", Cmd: []string{"/usr/sbin/nginx", "-t"}},
		} {
			if _, err := c.ExecCreate(ctx, "nginx", o); err == nil {
				t.Errorf("exec %+v was accepted", o)
			}
		}
		if err := kill(c, "KILL"); err == nil {
			t.Error("kill KILL was accepted")
		}
		if n := len(f.Denied()); n != 4 {
			t.Errorf("denied %d; want 4", n)
		}
		errs := probe.runCleanups()
		if len(errs) != 1 || !strings.Contains(errs[0], "4 strictness denials, 0 declared") {
			t.Errorf("the cleanup reported %q", errs)
		}
		// Declared, the same denials pass.
		p2 := &probeTB{TB: t}
		g := newFakeEngine(p2)
		g.start()
		g.declareDenied(1)
		_ = kill(mobyClient(t, g.socket), "KILL")
		if errs := p2.runCleanups(); len(errs) != 0 {
			t.Errorf("a declared denial was reported: %q", errs)
		}
	})
	t.Run("9 endpoints outside engineAPI are 501", func(t *testing.T) {
		f := newFakeEngine(t)
		f.declareDenied(4)
		for _, r := range [][2]string{{http.MethodPost, "/containers/create"}, {http.MethodDelete, "/containers/nginx"},
			{http.MethodPost, "/containers/nginx/rename?name=x"}, {http.MethodPost, "/images/create?fromImage=nginx"}} {
			if got := rawStatus(t, f, r[0], r[1], ""); got != http.StatusNotImplemented {
				t.Errorf("%s %s: %d", r[0], r[1], got)
			}
		}
		if n := len(f.Denied()); n != 4 {
			t.Errorf("denied %d; want 4", n)
		}
	})
	t.Run("10 the healthy model never changes on its own", func(t *testing.T) {
		f := newFakeEngine(t)
		base := time.Now()
		now := base
		f.setClock(func() time.Time { return now })
		f.start()
		c := mobyClient(t, f.socket)
		a := inspectOf(t, c, "nginx")
		now = base.Add(time.Second)
		b := inspectOf(t, c, "nginx")
		if !reflect.DeepEqual(a.State, b.State) || a.RestartCount != b.RestartCount {
			t.Errorf("state at 0 s %+v, at 1 s %+v", a.State, b.State)
		}
	})
}

// crashSample is one line of inspect-crashloop.jsonl.
type crashSample struct {
	TMs          int64 `json:"t_ms"`
	RestartCount int
	State        container.State
}

type crashKey struct {
	Status container.ContainerState
	RC     int
}

func median(v []time.Duration) time.Duration {
	s := slices.Clone(v)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// changes is the sequence of (Status, RestartCount) changes. It also
// checks the Engine's encoding of a crash loop: RestartCount counts up on
// entering restarting, and StartedAt changes on entering running. A 100 ms
// poll can miss a whole run, so with strict false a step that skipped one
// may change both at once.
func changes(t *testing.T, label string, s []crashSample, strict bool) []crashKey {
	t.Helper()
	var seq []crashKey
	for i, x := range s {
		k := crashKey{x.State.Status, x.RestartCount}
		if len(seq) == 0 || seq[len(seq)-1] != k {
			seq = append(seq, k)
		}
		if i == 0 {
			continue
		}
		p := s[i-1]
		rc, st := x.RestartCount != p.RestartCount, x.State.StartedAt != p.State.StartedAt
		skipped := !strict && rc && st
		if rc && x.State.Status != "restarting" && !skipped {
			t.Errorf("%s at %d ms: RestartCount %d -> %d while %s, not on entering restarting", label, x.TMs,
				p.RestartCount, x.RestartCount, x.State.Status)
		}
		if st && x.State.Status != "running" && !skipped {
			t.Errorf("%s at %d ms: StartedAt changed while %s, not on entering running", label, x.TMs, x.State.Status)
		}
		if strict && (rc || st) && x.State.Status == p.State.Status {
			t.Errorf("%s at %d ms: RestartCount or StartedAt changed with no change of status", label, x.TMs)
		}
	}
	return seq
}

// isSubsequence reports whether sub appears in seq in order.
func isSubsequence(sub, seq []crashKey) bool {
	i := 0
	for _, k := range seq {
		if i < len(sub) && sub[i] == k {
			i++
		}
	}
	return i == len(sub)
}

// nginx-docker-runtime TC-E1: The fake's crash-loop model and its start-while-restarting answer
// match the captured Engine
// Owner WI 2.1. Type: integration. Requirements: NFR-4, ASM-7, A-33.
func TestFakeCrashLoopMatchesCapture(t *testing.T) {
	var capture []crashSample
	for line := range strings.Lines(string(fixtureBytes(t, "inspect-crashloop.jsonl"))) {
		var s crashSample
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			t.Fatal(err)
		}
		capture = append(capture, s)
	}
	if len(capture) < 40 {
		t.Fatalf("%d samples", len(capture))
	}
	// Step 1: the model's timings from the capture. Each run is
	// StartedAt..FinishedAt; each restart's wait is FinishedAt..the next
	// StartedAt, which doubles, so its base is wait_k / 2^k.
	parse := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	var starts, ends []time.Time
	for _, s := range capture {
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
		t.Fatalf("runs %v, waits %v: the capture is too short", runs, bases)
	}
	runFor, backoff := median(runs), median(bases)
	t.Logf("from the capture: runFor %s, backoff %s (runs %v, bases %v)", runFor, backoff, runs, bases)

	f := newFakeEngine(t)
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	now := t0
	at := func(ms int64) { mu.Lock(); now = t0.Add(time.Duration(ms) * time.Millisecond); mu.Unlock() }
	f.setClock(func() time.Time { mu.Lock(); defer mu.Unlock(); return now })
	f.setModel(fakeCrashLoop(runFor, backoff))
	f.start()
	c := mobyClient(t, f.socket)
	sample := func(ms int64) crashSample {
		at(ms)
		r := inspectOf(t, c, "nginx")
		return crashSample{TMs: ms, RestartCount: r.RestartCount, State: *r.State}
	}

	// The model's boundaries, for the tolerance below.
	var bounds []int64
	s := time.Duration(0)
	for k := 0; s < 6*time.Second; k++ {
		e := s + runFor
		bounds = append(bounds, s.Milliseconds(), e.Milliseconds())
		s = e + backoff<<k
	}

	// Step 2: polled at the capture's own poll times, the fake answers as
	// the Engine did, except within 30 ms of one of its own transitions,
	// where the medians and the capture's jitter may differ.
	const tolerance = 30
	var fake []crashSample
	compared := 0
	for _, cs := range capture {
		fs := sample(cs.TMs)
		fake = append(fake, fs)
		near := slices.ContainsFunc(bounds, func(b int64) bool { return b-tolerance <= cs.TMs && cs.TMs <= b+tolerance })
		if near {
			continue
		}
		compared++
		if fs.State.Status != cs.State.Status || fs.RestartCount != cs.RestartCount ||
			(fs.State.Pid == 0) != (cs.State.Pid == 0) || fs.State.ExitCode != cs.State.ExitCode ||
			fs.State.Running != cs.State.Running || fs.State.Restarting != cs.State.Restarting {
			t.Errorf("at %d ms: the fake %s/%d (Pid %d, exit %d), the capture %s/%d (Pid %d, exit %d)", cs.TMs,
				fs.State.Status, fs.RestartCount, fs.State.Pid, fs.State.ExitCode, cs.State.Status, cs.RestartCount,
				cs.State.Pid, cs.State.ExitCode)
		}
	}
	if compared < len(capture)*3/4 {
		t.Errorf("only %d of %d samples were away from a transition", compared, len(capture))
	}
	capSeq := changes(t, "capture", capture, false)
	changes(t, "fake at the capture's times", fake, false)
	// The fake polled densely shows every transition; the capture's
	// sequence, which a 100 ms poll can skip runs in, is a subsequence of it.
	var dense []crashSample
	last := capture[len(capture)-1].TMs
	for ms := int64(0); ms <= last; ms += 5 {
		dense = append(dense, sample(ms))
	}
	denseSeq := changes(t, "fake, dense", dense, true)
	if !isSubsequence(capSeq, denseSeq) {
		t.Errorf("the capture's changes %v are not a subsequence of the fake's %v", capSeq, denseSeq)
	}
	if got, want := dense[len(dense)-1].RestartCount, capture[len(capture)-1].RestartCount; got != want {
		t.Errorf("RestartCount at %d ms: the fake %d, the capture %d", last, got, want)
	}

	// Step 3: a start while restarting.
	want := fixtureStatus(t, "start-restarting.txt")
	var ms int64 = -1
	for _, x := range dense {
		if x.State.Status == "restarting" {
			ms = x.TMs
			break
		}
	}
	if ms < 0 {
		t.Fatal("the fake never restarted")
	}
	at(ms)
	resp, body := fakeRaw(t, f.socket, http.MethodPost, "/v"+fakeAPIVersion+"/containers/nginx/start", nil)
	if resp.StatusCode != want.status || len(body) != 0 {
		t.Errorf("start while restarting: %d %q; the capture's %d with no body", resp.StatusCode, body, want.status)
	}
	if s := sample(ms); s.State.Status != "restarting" {
		t.Errorf("after the start: %s; the capture stayed restarting", s.State.Status)
	}
}

// nginx-docker-runtime TC-E2: The nginx package's module allowlist gains exactly the moby
// client's modules
// Owner WI 2.1. Type: unit. Requirements: CON-3, CON-7. The existing
// TestNoNetworkClientOrNewDeps (imports_test.go, unedited) is the guard;
// this checks the allowlist's edit against the base commit.
func TestAllowlistGainsMobyClosure(t *testing.T) {
	const base = "7484c04a14c857115a306e81d3ba3e1fd8ef489d"
	const comment = "# The moby/moby/client v0.6.2 closure: the docker runtime's Engine client " +
		"(nginx-docker-runtime CON-3, WI 2.1). Not a new dependency of the module: the docker provider already requires it."
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		skipUnlessRequired(t, requireGitBaseEnv, "needs git: %v", err)
	}
	show := exec.Command(git, "show", base+":internal/providers/nginx/testdata/allowed-modules.txt")
	show.Dir = root
	was, err := show.Output()
	if err != nil {
		skipUnlessRequired(t, requireGitBaseEnv, "needs the base commit %s: %v", base, err)
	}
	diff := exec.Command(git, "diff", "--exit-code", base, "--", "internal/providers/nginx/imports_test.go")
	diff.Dir = root
	if out, err := diff.CombinedOutput(); err != nil || len(out) != 0 {
		t.Errorf("imports_test.go differs from the base: %v\n%s", err, out)
	}
	now, err := os.ReadFile(filepath.Join("testdata", "allowed-modules.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(now, was) {
		t.Fatal("the allowlist's base lines changed: only lines may be appended")
	}
	added := strings.Split(strings.TrimSpace(string(now[len(was):])), "\n")
	if len(added) == 0 || added[0] != comment {
		t.Fatalf("the added lines do not start with the WI 2.1 comment: %q", added)
	}
	added = added[1:]

	deps := exec.Command("go", "list", "-deps", "-test", "-f", "{{if and .Module (not .Standard)}}{{.Module.Path}}{{end}}",
		"./internal/providers/nginx/...", "./internal/svcctl/...")
	deps.Dir = root
	out, err := deps.Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	baseSet := map[string]bool{}
	for l := range strings.Lines(string(was)) {
		baseSet[strings.TrimSpace(l)] = true
	}
	var want []string
	for l := range strings.Lines(string(out)) {
		if l = strings.TrimSpace(l); l != "" && !baseSet[l] && !slices.Contains(want, l) {
			want = append(want, l)
		}
	}
	slices.Sort(want)
	got := slices.Sorted(slices.Values(added))
	if !slices.Equal(got, want) {
		t.Errorf("added modules %q; go list -deps -test reaches %q beyond the base list", got, want)
	}
	if len(got) != 18 {
		t.Errorf("%d modules added; the architecture counted the moby client's closure as 18 (update it with the list)",
			len(got))
	}
	for _, m := range got {
		mod := exec.Command("go", "list", "-m", m)
		mod.Dir = root
		if out, err := mod.CombinedOutput(); err != nil {
			t.Errorf("%s is not a module of go.mod (CON-3): %v %s", m, err, out)
		}
	}
}
