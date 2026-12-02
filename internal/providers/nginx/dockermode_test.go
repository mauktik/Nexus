// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// nginx-docker-runtime TC-6 to TC-9 (WI 1.2) are implemented: the docker
// runtime's settings, its input.json and the helper's docker prefix. TC-10,
// the phase 1 fail-closed nexusd side, is retired by WI 3.1, whose TC-37 to
// TC-43 (dockerprovider_test.go) replace it; TC-45 (WI 3.1) extends TC-13 to
// the real docker reads. TC-11, the phase 1 fail-closed helper env, is
// retired by WI 3.2, whose newDockerEnv builds the real env (TC-18 step 4,
// dockerhelper_test.go). TC-12 to TC-16 (WI 1.3) are implemented and stay in
// force in every later phase: host input.json and shadow.json keep the
// base's members, and docker mode never reaches the host's init system or
// nginx. TC-58 (WI 3.2) is permanent: no docker action reaches a host-only
// component, and none sends an Engine kill.

package nginx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mauktik/nexus/internal/apitypes"
	"github.com/mauktik/nexus/internal/config"
	"github.com/mauktik/nexus/internal/platform"
	"github.com/mauktik/nexus/internal/problem"
	"github.com/mauktik/nexus/internal/provider"
	"github.com/mauktik/nexus/internal/providers/nginx/spec"
	"github.com/mauktik/nexus/internal/svcctl"
	"github.com/mauktik/nexus/internal/svcctl/svcctltest"
)

// dockerSection configures runtime docker over the defaults, with the given
// container nginx and host includeDir.
func dockerSection(name, ctrNginx, includeDir string) func(into any) error {
	return func(into any) error {
		c := into.(*config.NginxConfig)
		c.Runtime = config.NginxRuntimeDocker
		c.IncludeDir = includeDir
		c.Container = config.NginxContainerConfig{Name: name, IncludeDir: "/etc/nginx/conf.d", Nginx: ctrNginx}
		return nil
	}
}

// dockerProvider is a provider on alpine and OpenRC configured with
// configure, with an operations directory and a fixed nexusd.
func dockerProvider(t *testing.T, nginxBin string, sock func() string, configure func(any) error) (*Provider, string) {
	t.Helper()
	plat := alpine
	p := New(Options{Host: "h1", Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Platform: &plat,
		Detach: detachAvailable, Nginx: nginxBin, DockerSocket: sock})
	if err := p.Configure(configure); err != nil {
		t.Fatal(err)
	}
	opsDir := t.TempDir()
	p.UseOpsDir(opsDir)
	p.executable = func() (string, error) { return "/usr/sbin/nexusd", nil }
	return p, opsDir
}

// readInputMap decodes dir's input.json into a map.
func readInputMap(t *testing.T, dir string) map[string]any {
	t.Helper()
	var m map[string]any
	if ok, err := readJSON(dir, inputFile, &m); err != nil || !ok {
		t.Fatalf("read %s in %s: ok %v, %v", inputFile, dir, ok, err)
	}
	return m
}

// nginx-docker-runtime TC-6: Docker-mode effective settings: the service is the container name
// and includeDir has no distribution default
// Owner WI 1.2. Type: unit. Requirements: FR-1, FR-2, FR-7 (OQ-4).
func TestDockerEffectiveSettings(t *testing.T) {
	plat := alpine
	p := New(Options{Host: "h1", Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Platform: &plat,
		Detach: detachAvailable, Nginx: "/usr/sbin/nginx"})

	if err := p.Configure(dockerSection("/nginx", "/opt/nginx/sbin/nginx", "/srv/nginx/conf.d")); err != nil {
		t.Fatal(err)
	}
	s := p.Settings()
	if s.Service != "nginx" {
		t.Errorf("docker Service = %q, want nginx (one leading / stripped)", s.Service)
	}
	if s.IncludeDir != "/srv/nginx/conf.d" {
		t.Errorf("docker IncludeDir = %q, want /srv/nginx/conf.d", s.IncludeDir)
	}
	if got := p.nginxPath(s); got != "/opt/nginx/sbin/nginx" {
		t.Errorf("docker nginxPath = %q, want /opt/nginx/sbin/nginx", got)
	}
	if !s.docker() {
		t.Error("docker() = false under runtime docker")
	}
	if got := containerName("/nginx"); got != "nginx" {
		t.Errorf("containerName(/nginx) = %q, want nginx", got)
	}
	if got := containerName("//nginx"); got != "/nginx" {
		t.Errorf("containerName(//nginx) = %q, want /nginx (only one slash stripped)", got)
	}
	// effectiveSettings itself, without Configure, gives the same values.
	c := config.Default().Providers.Nginx.Settings
	if err := dockerSection("/nginx", "/opt/nginx/sbin/nginx", "/srv/nginx/conf.d")(&c); err != nil {
		t.Fatal(err)
	}
	if e := effectiveSettings(c, plat.OS); e != s {
		t.Errorf("effectiveSettings = %+v, want %+v", e, s)
	}

	// Runtime host on the same platform: exactly the base's resolution.
	if err := p.Configure(func(into any) error {
		c := into.(*config.NginxConfig)
		c.Runtime = config.NginxRuntimeHost
		c.Container = config.NginxContainerConfig{Name: "/nginx", Nginx: "/opt/nginx/sbin/nginx"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h := p.Settings()
	if h.IncludeDir != AlpineIncludeDir {
		t.Errorf("host IncludeDir = %q, want %s", h.IncludeDir, AlpineIncludeDir)
	}
	if got := p.nginxPath(h); got != "/usr/sbin/nginx" {
		t.Errorf("host nginxPath = %q, want /usr/sbin/nginx", got)
	}
	if h.docker() {
		t.Error("docker() = true under runtime host")
	}
	if want := config.Default().Providers.Nginx.Settings.Service; h.Service != want {
		t.Errorf("host Service = %q, want the configured %q", h.Service, want)
	}
}

// nginx-docker-runtime TC-7: prepare in docker mode writes the docker input.json for every action
// Owner WI 1.2. Type: unit. Requirements: FR-14, FR-1, FR-2, FR-3.
func TestDockerPrepareInput(t *testing.T) {
	const ctrNginx = "/opt/nginx/sbin/nginx"
	p, opsDir := dockerProvider(t, "/usr/sbin/nginx", func() string { return "/tmp/ng/d.sock" },
		dockerSection("nginx", ctrNginx, t.TempDir()))
	const marker = "nexus-tc7-marker-6b1f0c"
	enabled := true

	for _, action := range []string{actionTest, actionStart, actionStop, actionRestart, actionReload, actionEnable,
		actionDisable, actionAdd, actionUpdate} {
		t.Run(action, func(t *testing.T) {
			r := provider.NewRun("op-"+action, nil)
			var err error
			switch action {
			case actionEnable, actionDisable:
				_, err = p.prepare(action, helperInput{Name: "a"}, r)
			case actionAdd:
				_, err = p.prepareWrite(action, writeRequest{Name: "a", Content: "# " + marker + "\n", Enabled: &enabled,
					Create: true}, r)
			case actionUpdate:
				_, err = p.prepareWrite(action, writeRequest{Name: "a", Content: "# " + marker + "\n",
					IfMatch: strings.Repeat("0", 64)}, r)
			default:
				_, err = p.prepare(action, helperInput{}, r)
			}
			if err != nil {
				t.Fatalf("prepare %s: %v", action, err)
			}
			dir := filepath.Join(opsDir, "op-"+action)
			m := readInputMap(t, dir)
			want := map[string]any{
				"runtime":      "docker",
				"dockerSocket": "/tmp/ng/d.sock",
				"nginx":        ctrNginx,
				"initSystem":   "docker",
				"action":       "docker:" + action,
			}
			for k, v := range want {
				if m[k] != v {
					t.Errorf("input.json %s = %#v, want %#v", k, m[k], v)
				}
			}
			ctr, _ := m["container"].(map[string]any)
			if wantCtr := map[string]any{"name": "nginx", "includeDir": "/etc/nginx/conf.d",
				"nginx": ctrNginx}; !maps.Equal(ctr, wantCtr) {
				t.Errorf("input.json container = %#v, want %#v", m["container"], wantCtr)
			}
			settings, _ := m["settings"].(map[string]any)
			if settings["service"] != "nginx" {
				t.Errorf("input.json settings.service = %#v, want nginx", settings["service"])
			}
			raw, err := os.ReadFile(filepath.Join(dir, inputFile))
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(raw, []byte(marker)) || m["content"] != nil {
				t.Errorf("input.json holds site content: %s", raw)
			}
			if action == actionAdd || action == actionUpdate {
				fi, err := os.Stat(filepath.Join(dir, contentFile))
				if err != nil {
					t.Fatalf("content file: %v", err)
				}
				if fi.Mode().Perm() != 0o600 {
					t.Errorf("content mode %#o, want 0600", fi.Mode().Perm())
				}
				got, err := os.ReadFile(filepath.Join(dir, contentFile))
				if err != nil || !bytes.Contains(got, []byte(marker)) {
					t.Errorf("content file %q (%v) lacks the marker", got, err)
				}
			}
		})
	}
}

// nginx-docker-runtime TC-8: The Docker socket is read at use time, and nil means the
// configuration default
// Owner WI 1.2. Type: integration (live-state). Requirements: FR-3, ASM-8 (OQ-2).
func TestDockerSocketReadAtUseTime(t *testing.T) {
	inc := t.TempDir()
	a, aOps := dockerProvider(t, "/usr/sbin/nginx", nil, dockerSection("nginx", "/usr/sbin/nginx", inc))
	sock := "/tmp/ng/a.sock"
	b, bOps := dockerProvider(t, "/usr/sbin/nginx", func() string { return sock },
		dockerSection("nginx", "/usr/sbin/nginx", inc))

	socketOf := func(p *Provider, opsDir, id string) any {
		t.Helper()
		if _, err := p.prepare(actionTest, helperInput{}, provider.NewRun(id, nil)); err != nil {
			t.Fatal(err)
		}
		return readInputMap(t, filepath.Join(opsDir, id))["dockerSocket"]
	}
	if got, want := socketOf(a, aOps, "op-a"), config.Default().Providers.Docker.Settings.Socket; got != want {
		t.Errorf("A's dockerSocket = %#v, want the configuration default %q", got, want)
	}
	if got := socketOf(b, bOps, "op-b1"); got != "/tmp/ng/a.sock" {
		t.Errorf("B's first dockerSocket = %#v, want /tmp/ng/a.sock", got)
	}
	sock = "/tmp/ng/b.sock"
	if got := socketOf(b, bOps, "op-b2"); got != "/tmp/ng/b.sock" {
		t.Errorf("B's second dockerSocket = %#v, want /tmp/ng/b.sock (not a stale snapshot)", got)
	}
}

// recordingTester is a Tester that counts its calls and finds the
// configuration valid.
type recordingTester struct{ calls *int }

func (r recordingTester) Test(context.Context) (TestOutput, error) {
	*r.calls++
	return TestOutput{Valid: true, Output: "ok"}, nil
}

// nginx-docker-runtime TC-9: runAction accepts the docker prefix only with runtime docker, and
// always closes the docker env
// Owner WI 1.2. Type: unit. Requirements: FR-14, FR-12, A-23.
func TestRunActionDockerPrefix(t *testing.T) {
	inc := t.TempDir()
	writeTree(t, inc, map[string]string{"a.conf": validSite})
	before := treeHashes(t, inc)

	for _, tc := range []struct {
		name     string
		in       helperInput
		ok       bool
		exact    string // The refusal's exact detail, when set
		contains string
	}{
		{"docker-test", helperInput{Runtime: "docker", Action: "docker:test"}, true, "", ""},
		{"host-prefixed", helperInput{Runtime: "host", Action: "docker:test"}, false, "", "nothing was changed"},
		{"no-runtime-prefixed", helperInput{Action: "docker:test"}, false, "", "nothing was changed"},
		{"docker-unprefixed", helperInput{Runtime: "docker", Action: "test"}, false, "", "nothing was changed"},
		{"docker-unknown", helperInput{Runtime: "docker", Action: "docker:frobnicate"}, false,
			"the helper has no action \"docker:frobnicate\"; nothing was changed", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			in := tc.in
			in.OperationID = "op-1"
			in.Settings = snapshot(effectiveSettings(config.Default().Providers.Nginx.Settings, alpine.OS))
			in.Settings.IncludeDir = inc
			if in.Runtime == "docker" {
				in.Container = &containerInput{Name: "nginx", IncludeDir: "/etc/nginx/conf.d", Nginx: "/usr/sbin/nginx"}
				in.DockerSocket = "/tmp/ng/d.sock"
				in.InitSystem = "docker"
			}
			if err := writeJSONAtomic(dir, inputFile, in); err != nil {
				t.Fatal(err)
			}
			builds, closes, tests := 0, 0, 0
			var svcCalls atomic.Int64
			build := func(helperInput, io.Writer) (env, error) {
				builds++
				// The service control reports the container running: the docker
				// test reads its state first (OQ-1, WI 3.2).
				return env{nginx: recordingTester{&tests}, shadow: failShadow{t}, svc: countingController{&svcCalls},
					out:    io.Discard,
					docker: &dockerEnv{unsupported: func(string) string { return "" }, close: func() { closes++ }}}, nil
			}
			out, herr := runAction(context.Background(), dir, io.Discard, build)
			if tc.ok {
				if herr != nil {
					t.Fatalf("runAction = %s: %s, want success", herr.Slug, herr.Detail)
				}
				if r, _ := out.(spec.TestResult); !r.Valid || tests != 1 || builds != 1 || closes != 1 {
					t.Errorf("result %+v, tests %d, builds %d, closes %d; want valid and 1, 1, 1", out, tests, builds,
						closes)
				}
			} else {
				if herr == nil {
					t.Fatalf("runAction = %+v, want a refusal", out)
				}
				if herr.Slug != problem.InternalError {
					t.Errorf("slug %s, want %s", herr.Slug, problem.InternalError)
				}
				if tc.exact != "" && herr.Detail != tc.exact {
					t.Errorf("detail %q, want %q", herr.Detail, tc.exact)
				}
				if !strings.Contains(herr.Detail, "nothing was changed") || !strings.Contains(herr.Detail, tc.contains) {
					t.Errorf("detail %q does not say nothing was changed", herr.Detail)
				}
				if builds != 0 || closes != 0 || tests != 0 {
					t.Errorf("builds %d, closes %d, tests %d; want none for a refused input", builds, closes, tests)
				}
			}
			if after := treeHashes(t, inc); !maps.Equal(after, before) {
				t.Errorf("includeDir changed: %v, was %v", after, before)
			}
		})
	}
}

// failShadow is a ShadowTester that fails the test when called.
type failShadow struct{ t *testing.T }

func (f failShadow) Test(context.Context, string, string) (TestOutput, error) {
	f.t.Error("the shadow tester was called")
	return TestOutput{}, errors.New("failShadow")
}

// The pre-feature input.json members, typed from helperInput and
// settingsSnapshot at the base, helperio.go@7484c04 (NFR-1). They are
// literals, not read from today's structs, so a member added there fails
// TC-12 instead of moving its expectation.
var (
	baseInputCore     = []string{"operationId", "action", "settings", "initSystem", "nginx"}
	baseInputOptional = []string{"name", "create", "ifMatch", "enabled", "whatIf"} // All omitempty at the base
	baseSettingsKeys  = []string{"includeDir", "includeSuffix", "disabledSuffix", "service", "testTimeout",
		"stateTimeout", "reloadVerifyTimeout", "maxConfigBytes"}
	// baseShadowTags is shadowInput at the base, shadow_linux.go@7484c04: each
	// field with its whole json tag.
	baseShadowTags = map[string]string{"IncludeDir": "includeDir", "Nginx": "nginx", "Name": "name",
		"SizeBytes": "sizeBytes"}
)

// actionCase is one of the 9 actions, prepared with every optional
// input.json member it takes.
type actionCase struct {
	action   string
	optional []string // The optional members prepare writes for it
	prepare  func(p *Provider, r *provider.Run) error
}

func everyAction() []actionCase {
	enabled := true
	bare := func(action string) actionCase {
		return actionCase{action: action, prepare: func(p *Provider, r *provider.Run) error {
			_, err := p.prepare(action, helperInput{}, r)
			return err
		}}
	}
	named := func(action string) actionCase {
		return actionCase{action: action, optional: []string{"name"}, prepare: func(p *Provider, r *provider.Run) error {
			_, err := p.prepare(action, helperInput{Name: "a"}, r)
			return err
		}}
	}
	return []actionCase{
		bare(actionTest), bare(actionStart), bare(actionStop), bare(actionRestart), bare(actionReload),
		named(actionEnable), named(actionDisable),
		{action: actionAdd, optional: []string{"name", "create", "enabled", "whatIf"},
			prepare: func(p *Provider, r *provider.Run) error {
				_, err := p.prepareWrite(actionAdd, writeRequest{Name: "a", Content: validSite, Create: true,
					Enabled: &enabled, WhatIf: true}, r)
				return err
			}},
		{action: actionUpdate, optional: []string{"name", "ifMatch", "enabled", "whatIf"},
			prepare: func(p *Provider, r *provider.Run) error {
				_, err := p.prepareWrite(actionUpdate, writeRequest{Name: "a", Content: validSite,
					IfMatch: strings.Repeat("0", 64), Enabled: &enabled, WhatIf: true}, r)
				return err
			}},
	}
}

// sortedKeys is m's keys in order.
func sortedKeys(m map[string]any) []string {
	return slices.Sorted(maps.Keys(m))
}

// nginx-docker-runtime TC-12: Host-mode input.json and shadow.json keep exactly the pre-feature
// key sets
// Owner WI 1.3. Type: unit. Requirements: NFR-1, FR-14.
func TestHostInputKeySetsUnchanged(t *testing.T) {
	for _, mode := range []struct {
		name string
		plat platform.Info
		// configure is the host-mode section: a docker container section
		// configured beside runtime host must not reach input.json.
		configure func(c *config.NginxConfig)
	}{
		{"systemd-default", ubuntu, func(*config.NginxConfig) {}},
		{"openrc-host-with-container", alpine, func(c *config.NginxConfig) {
			c.Runtime = config.NginxRuntimeHost
			c.Container = config.NginxContainerConfig{Name: "/nginx", IncludeDir: "/etc/nginx/conf.d",
				Nginx: "/opt/nginx/sbin/nginx"}
		}},
		{"openrc-empty-runtime", alpine, func(c *config.NginxConfig) { c.Runtime = "" }},
	} {
		t.Run(mode.name, func(t *testing.T) {
			plat := mode.plat
			inc := t.TempDir()
			p := New(Options{Host: "h1", Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Platform: &plat,
				Detach: detachAvailable, Nginx: "/usr/sbin/nginx", DockerSocket: func() string { return "/tmp/ng/d.sock" }})
			if err := p.Configure(func(into any) error {
				c := into.(*config.NginxConfig)
				c.IncludeDir = inc
				mode.configure(c)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			opsDir := t.TempDir()
			p.UseOpsDir(opsDir)
			p.executable = func() (string, error) { return "/usr/sbin/nexusd", nil }

			for _, ac := range everyAction() {
				t.Run(ac.action, func(t *testing.T) {
					id := "op-" + ac.action
					if err := ac.prepare(p, provider.NewRun(id, nil)); err != nil {
						t.Fatalf("prepare %s: %v", ac.action, err)
					}
					m := readInputMap(t, filepath.Join(opsDir, id))
					want := slices.Sorted(slices.Values(append(slices.Clone(baseInputCore), ac.optional...)))
					if got := sortedKeys(m); !slices.Equal(got, want) {
						t.Errorf("input.json members %v, want exactly the base's %v", got, want)
					}
					for _, k := range sortedKeys(m) {
						if !slices.Contains(baseInputCore, k) && !slices.Contains(baseInputOptional, k) {
							t.Errorf("input.json has %q, which the base's helperInput has not", k)
						}
					}
					for _, k := range []string{"runtime", "container", "dockerSocket"} {
						if _, ok := m[k]; ok {
							t.Errorf("host input.json has %s = %#v", k, m[k])
						}
					}
					if m["action"] != ac.action {
						t.Errorf("action %#v, want the bare %q (no %q prefix)", m["action"], ac.action,
							dockerActionPrefix)
					}
					if m["initSystem"] != string(plat.Init) || m["nginx"] != "/usr/sbin/nginx" {
						t.Errorf("initSystem %#v, nginx %#v; want %q and the host /usr/sbin/nginx", m["initSystem"],
							m["nginx"], plat.Init)
					}
					settings, ok := m["settings"].(map[string]any)
					if !ok {
						t.Fatalf("settings %#v is not an object", m["settings"])
					}
					if got, want := sortedKeys(settings), slices.Sorted(slices.Values(baseSettingsKeys)); !slices.Equal(
						got, want) {
						t.Errorf("settings members %v, want exactly the base's %v", got, want)
					}
				})
			}
		})
	}

	// shadow.json: shadowInput is Linux-only, so its fields and json tags are
	// read from shadow_linux.go's source, which every platform can parse, and
	// no file of the package may give it a JSON encoding of its own.
	t.Run("shadow.json", func(t *testing.T) {
		got := shadowInputTags(t)
		// D-13 (WI 5.2) adds the docker shadow's member, and only it: a
		// pointer tagged docker,omitempty, which a host shadowInput (Docker
		// nil) never marshals, so host-mode shadow.json keeps exactly the
		// base's four keys (TC-12's Expected).
		if tag, ok := got["Docker"]; ok {
			if typ := shadowInputFieldType(t, "Docker"); tag != "docker,omitempty" || typ != "*dockerShadowInput" {
				t.Errorf("shadowInput's Docker is %s tagged %q, want *dockerShadowInput tagged docker,omitempty: "+
					"host-mode shadow.json must not gain a member", typ, tag)
			}
			delete(got, "Docker")
		}
		if !maps.Equal(got, baseShadowTags) {
			t.Errorf("shadowInput fields and json tags %v, want exactly the base's %v", got, baseShadowTags)
		}
		keys := slices.Sorted(maps.Values(got))
		if want := []string{"includeDir", "name", "nginx", "sizeBytes"}; !slices.Equal(keys, want) {
			t.Errorf("shadow.json members %v, want exactly %v", keys, want)
		}
	})
}

// shadowInputTags is the shadowInput struct of shadow_linux.go: each
// field's name with its json tag. It fails the test on an embedded field or
// on a MarshalJSON or MarshalText method of shadowInput in the package.
func shadowInputTags(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	tags := map[string]string(nil)
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil || len(d.Recv.List) != 1 {
					continue
				}
				recv := d.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				if id, ok := recv.(*ast.Ident); ok && id.Name == "shadowInput" &&
					(d.Name.Name == "MarshalJSON" || d.Name.Name == "MarshalText") {
					t.Errorf("%s: shadowInput has its own %s", name, d.Name.Name)
				}
			case *ast.GenDecl:
				for _, s := range d.Specs {
					ts, ok := s.(*ast.TypeSpec)
					if !ok || ts.Name.Name != "shadowInput" {
						continue
					}
					if name != "shadow_linux.go" {
						t.Errorf("shadowInput is declared in %s, want shadow_linux.go", name)
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						t.Fatalf("shadowInput is a %T, not a struct", ts.Type)
					}
					tags = map[string]string{}
					for _, fld := range st.Fields.List {
						if len(fld.Names) == 0 || fld.Tag == nil {
							t.Errorf("shadowInput has an embedded or untagged field %v", fld.Type)
							continue
						}
						tag, err := strconv.Unquote(fld.Tag.Value)
						if err != nil {
							t.Fatal(err)
						}
						for _, n := range fld.Names {
							tags[n.Name] = reflect.StructTag(tag).Get("json")
						}
					}
				}
			}
		}
	}
	if tags == nil {
		t.Fatal("no shadowInput struct in the package's sources")
	}
	return tags
}

// countingController is a svcctl.Controller that counts every call.
type countingController struct{ n *atomic.Int64 }

func (c countingController) Init() platform.InitSystem {
	c.n.Add(1)
	return platform.OpenRC
}

func (c countingController) Status(context.Context, string) (svcctl.Status, error) {
	c.n.Add(1)
	return svcctl.Status{State: svcctl.Running, Known: true}, nil
}

func (c countingController) Do(context.Context, svcctl.Action, string) (svcctl.Result, error) {
	c.n.Add(1)
	return svcctl.Result{}, nil
}

// nginx-docker-runtime TC-13: In docker mode the nexusd side never calls the init system or the
// host nginx
// Owner WI 1.3 (permanent; extended by TC-45). Type: integration. Requirements: FR-12, NFR-1.
func TestDockerModeNeverCallsHostNexusd(t *testing.T) {
	root := t.TempDir()
	inc := filepath.Join(root, "conf.d")
	emptyDir(t, inc)
	writeTree(t, inc, map[string]string{"a.conf": validSite})
	hostNginx := filepath.Join(root, "nginx")
	installFakeNginx(t, hostNginx, fakeDirs(t, root, inc))

	var calls atomic.Int64
	plat := alpine
	p := New(Options{Host: "h1", Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Platform: &plat,
		Services: countingController{&calls}, Detach: detachAvailable, Nginx: hostNginx,
		DockerSocket: func() string { return "/tmp/ng/d.sock" }})
	if err := p.Configure(dockerSection("nginx", "/usr/sbin/nginx", inc)); err != nil {
		t.Fatal(err)
	}
	opsDir := t.TempDir()
	p.UseOpsDir(opsDir)
	p.executable = func() (string, error) { return "/usr/sbin/nexusd", nil }
	ctx := context.Background()

	// The outcome of each call is not asserted: phase 1 refuses, later
	// phases answer from the Engine. Neither may reach the host.
	if _, err := p.status(ctx, spec.StatusInput{}); err != nil {
		t.Logf("status: %v", err)
	}
	t.Logf("Preflight: %+v", p.Preflight(ctx))
	if err := p.admitReload(ctx, spec.ServiceActionInput{}); err != nil {
		t.Logf("admitReload: %v", err)
	}
	for _, ac := range everyAction() {
		if err := ac.prepare(p, provider.NewRun("op-"+ac.action, nil)); err != nil {
			t.Errorf("prepare %s: %v", ac.action, err)
		}
	}

	if n := calls.Load(); n != 0 {
		t.Errorf("the init-system controller was called %d times in docker mode, want 0", n)
	}
	if c := readFakeCalls(t, hostNginx); len(c) != 0 {
		t.Errorf("the host nginx was run in docker mode: %+v", c)
	}
	if _, err := os.Lstat(hostNginx + ".json.denied"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s.json.denied: %v, want none: the host nginx was run", hostNginx, err)
	}
}

// implPkg is the package of the type behind v, through pointers: "" for nil.
func implPkg(v any) string {
	t := reflect.TypeOf(v)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil {
		return ""
	}
	return t.PkgPath()
}

// sameImpl reports whether a and b hold the same type, through pointers.
func sameImpl(a, b any) bool {
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	for ta != nil && ta.Kind() == reflect.Pointer {
		ta = ta.Elem()
	}
	for tb != nil && tb.Kind() == reflect.Pointer {
		tb = tb.Elem()
	}
	return ta != nil && ta == tb
}

// nginx-docker-runtime TC-14: newEnv on docker input never builds a host controller, nginxBin or
// shadowBin
// Owner WI 1.3 (permanent). Type: unit. Requirements: FR-12, FR-14.
func TestDockerEnvHasNoHostComponents(t *testing.T) {
	svcctlPkg := reflect.TypeOf(svcctl.Status{}).PkgPath()
	for _, init := range []platform.InitSystem{platform.Systemd, platform.OpenRC} {
		t.Run(string(init), func(t *testing.T) {
			in := helperInput{OperationID: "op-1", Action: "docker:test", Runtime: RuntimeDocker,
				InitSystem: string(init), Nginx: "/usr/sbin/nginx", DockerSocket: "/tmp/ng/d.sock",
				Container: &containerInput{Name: "nginx", IncludeDir: "/etc/nginx/conf.d", Nginx: "/usr/sbin/nginx"},
				Settings:  snapshot(effectiveSettings(config.Default().Providers.Nginx.Settings, alpine.OS))}
			e, err := newEnv(in, io.Discard)
			if err != nil {
				t.Fatalf("newEnv: %v", err)
			}
			if e.docker == nil {
				t.Fatal("newEnv on docker input built no docker env")
			}
			if e.docker.close != nil {
				defer e.docker.close()
			}

			// The same input as host is the control: its env is made of the
			// host components the docker env must not hold.
			hin := in
			hin.Runtime, hin.Action, hin.Container, hin.DockerSocket = "", actionTest, nil, ""
			h, err := newEnv(hin, io.Discard)
			if err != nil {
				t.Fatalf("newEnv (host control): %v", err)
			}
			if implPkg(h.svc) != svcctlPkg || h.docker != nil {
				t.Fatalf("host control env svc %T (package %q), docker %v; want svcctl's and no docker env", h.svc,
					implPkg(h.svc), h.docker)
			}
			hostShadow := newShadowTester(t.TempDir(), hin, io.Discard)

			if pkg := implPkg(e.svc); pkg == svcctlPkg {
				t.Errorf("docker env svc is %T, from %s", e.svc, svcctlPkg)
			}
			if sameImpl(e.svc, h.svc) {
				t.Errorf("docker env svc is %T, the host's controller", e.svc)
			}
			if _, ok := e.nginx.(nginxBin); ok {
				t.Errorf("docker env nginx is nginxBin")
			}
			if _, ok := e.nginx.(*nginxBin); ok {
				t.Errorf("docker env nginx is *nginxBin")
			}
			if sameImpl(e.nginx, h.nginx) {
				t.Errorf("docker env nginx is %T, the host's tester", e.nginx)
			}
			// runAction gives an env without a shadow tester the docker one, so
			// both must be other than the host's (shadowBin on Linux). Off
			// Linux the host's is noShadow, the refusal, which TC-85 has the
			// docker one be too: no shadowBin exists there.
			for what, s := range map[string]ShadowTester{
				"env shadow":                   e.shadow,
				"newDockerShadowTester shadow": newDockerShadowTester(t.TempDir(), in, io.Discard, e.docker),
			} {
				if s != nil && sameImpl(s, hostShadow) && fmt.Sprintf("%T", hostShadow) != "nginx.noShadow" {
					t.Errorf("docker %s is %T, the host's shadow tester", what, s)
				}
			}
		})
	}
}

// nginx-docker-runtime TC-15: An input.json without runtime runs as host
// Owner WI 1.3. Type: integration. Requirements: FR-14.
func TestInputWithoutRuntimeIsHost(t *testing.T) {
	root := t.TempDir()
	inc := filepath.Join(root, "conf.d")
	emptyDir(t, inc)
	writeTree(t, inc, map[string]string{"a.conf": validSite})
	nginx := filepath.Join(root, "nginx")
	installFakeNginx(t, nginx, fakeDirs(t, root, inc))

	// input.json as the base wrote it, as text: no marshaler can add a member.
	dir := t.TempDir()
	raw := fmt.Sprintf(`{"operationId":"op-1","action":"test","settings":{"includeDir":%q,"includeSuffix":".conf",`+
		`"disabledSuffix":".disabled","service":"nginx","testTimeout":30000000000,"stateTimeout":30000000000,`+
		`"reloadVerifyTimeout":15000000000,"maxConfigBytes":262144},"initSystem":"systemd","nginx":%q}`, inc, nginx)
	if err := os.WriteFile(filepath.Join(dir, inputFile), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	fake := svcctltest.New(t, platform.Systemd, svcctltest.Model{State: svcctl.Running})
	ctl, err := svcctl.New(platform.Systemd, svcctl.Options{Run: fake.Run, RunRoot: filepath.Join(root, "run"),
		ProcRoot: filepath.Join(root, "proc")})
	if err != nil {
		t.Fatal(err)
	}
	var got helperInput
	var built env
	builds := 0
	build := func(in helperInput, out io.Writer) (env, error) {
		builds++
		got = in
		e, err := newEnv(in, out)
		if err != nil {
			return env{}, err
		}
		built = e
		e.svc = ctl
		return e, nil
	}
	out, herr := runAction(context.Background(), dir, io.Discard, build)
	if herr != nil {
		t.Fatalf("runAction = %s: %s, want success", herr.Slug, herr.Detail)
	}
	if r, ok := out.(spec.TestResult); !ok || !r.Valid {
		t.Errorf("result %+v, want valid", out)
	}
	if builds != 1 || built.docker != nil {
		t.Errorf("builds %d, docker env %v; want one host env", builds, built.docker)
	}
	if got.Runtime != "" || got.Container != nil || got.DockerSocket != "" {
		t.Errorf("decoded runtime %q, container %v, dockerSocket %q; want none", got.Runtime, got.Container,
			got.DockerSocket)
	}
	if _, ok := built.nginx.(nginxBin); !ok {
		t.Errorf("env nginx is %T, want the host nginxBin", built.nginx)
	}
	calls := readFakeCalls(t, nginx)
	if len(calls) != 1 || calls[0].Argv[0] != nginx || !slices.Equal(calls[0].Argv[1:], []string{"-t"}) {
		t.Errorf("nginx calls %+v, want one -t by its absolute path", calls)
	}
	if d := readDenied(t, nginx); d != nil {
		t.Errorf("denied nginx invocations %q", d)
	}
	if c := fake.Calls(); len(c) != 0 {
		t.Errorf("the config test called the init system: %+v", c)
	}
}

// nginx-docker-runtime TC-16: A pre-feature helper refuses a docker-mode operation
// Owner WI 1.3. Type: unit. Requirements: FR-12, A-23 (D-10).
func TestDowngradedHelperRefusesDockerAction(t *testing.T) {
	p, opsDir := dockerProvider(t, "/usr/sbin/nginx", func() string { return "/tmp/ng/d.sock" },
		dockerSection("nginx", "/usr/sbin/nginx", t.TempDir()))
	if _, err := p.prepare(actionTest, helperInput{}, provider.NewRun("op-1", nil)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(opsDir, "op-1")

	// The base helperInput has no runtime, container or dockerSocket, and its
	// non-strict decode drops them: this is the input as it sees it.
	m := readInputMap(t, dir)
	for _, k := range []string{"runtime", "container", "dockerSocket"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("docker input.json lacks %s: %v", k, m)
		}
		delete(m, k)
	}
	if m["action"] != "docker:test" {
		t.Fatalf("docker input.json action %#v, want docker:test", m["action"])
	}
	if err := writeJSONAtomic(dir, inputFile, m); err != nil {
		t.Fatal(err)
	}

	build := func(helperInput, io.Writer) (env, error) {
		t.Error("build was called for a downgraded docker input")
		return env{}, errors.New("build must not be called")
	}
	out, herr := runAction(context.Background(), dir, io.Discard, build)
	if herr == nil {
		t.Fatalf("runAction = %+v, want a refusal", out)
	}
	if herr.Slug != problem.InternalError {
		t.Errorf("slug %s, want %s", herr.Slug, problem.InternalError)
	}
	if want := "the helper has no action \"docker:test\"; nothing was changed"; herr.Detail != want {
		t.Errorf("detail %q, want %q", herr.Detail, want)
	}
}

// nginx-docker-runtime TC-45: The real docker reads never touch the host init system or nginx
// Owner WI 3.1 (extends TC-13). Type: integration. Requirements: FR-12.
func TestDockerModeNeverCallsHostNexusdRealPaths(t *testing.T) {
	for _, running := range []bool{true, false} {
		name := "stopped"
		if running {
			name = "running"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			hostInc := filepath.Join(root, "conf.d")
			emptyDir(t, hostInc)
			writeTree(t, hostInc, map[string]string{"a.conf": validSite})
			hostNginx := filepath.Join(root, "nginx")
			installFakeNginx(t, hostNginx, fakeDirs(t, root, hostInc))
			var calls atomic.Int64
			r := newDockerRig(t, func(o *Options) {
				o.Services = countingController{&calls}
				o.Nginx = hostNginx
			}, nil)
			if !running {
				r.f.stopFake()
			}
			ctx := context.Background()

			// TC-13's steps, now answered by the fake Engine.
			if st := r.p.Preflight(ctx); st.State != apitypes.ProviderEnabled {
				t.Errorf("Preflight = %s %q; want available from the Engine", st.State, st.Reason)
			}
			l, err := r.p.status(ctx, spec.StatusInput{})
			if err != nil || len(l.Items) != 1 || l.Items[0].Properties.InitSystem != string(dockerInit) {
				t.Errorf("status = %+v, %v; want the container's state from the Engine", l, err)
			}
			err = r.p.admitReload(ctx, spec.ServiceActionInput{})
			var pe *problem.Error
			switch {
			case running && err != nil:
				t.Errorf("admitReload of the running container = %v; want admitted", err)
			case !running && (!errors.As(err, &pe) || pe.Slug() != problem.NginxNotRunning):
				t.Errorf("admitReload of the stopped container = %v; want nginx-not-running", err)
			}
			for _, ac := range everyAction() {
				if err := ac.prepare(r.p, provider.NewRun("op-"+ac.action, nil)); err != nil {
					t.Errorf("prepare %s: %v", ac.action, err)
				}
			}

			if n := calls.Load(); n != 0 {
				t.Errorf("the init-system controller was called %d times in docker mode, want 0", n)
			}
			if c := readFakeCalls(t, hostNginx); len(c) != 0 {
				t.Errorf("the host nginx was run in docker mode: %+v", c)
			}
			if _, err := os.Lstat(hostNginx + ".json.denied"); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s.json.denied: %v, want none: the host nginx was run", hostNginx, err)
			}
			// Every Engine call went to the fake's socket, the only one the
			// provider is given: the fake saw the reads.
			var inspects, infos int
			for _, c := range r.f.Calls() {
				switch {
				case c.Path == "/containers/nginx/json":
					inspects++
				case c.Path == "/info":
					infos++
				}
			}
			if r.f.Pings() == 0 || infos != 1 || inspects != 3 {
				t.Errorf("the fake saw %d pings, %d info and %d inspects; want the reads' 1+, 1 and 3",
					r.f.Pings(), infos, inspects)
			}
		})
	}
}

// nginx-docker-runtime TC-58: No docker action ever calls a host-only component
// Owner WI 3.2 (permanent; the 4.2 and 5.3 developers keep it green as gates lift). Type:
// integration. Requirements: FR-12, FR-14, CON-4 (as amended).
func TestDockerActionsNeverCallHost(t *testing.T) {
	hostRoot := t.TempDir()
	hostNginx := filepath.Join(hostRoot, "nginx")
	hostInc := filepath.Join(hostRoot, "conf.d")
	emptyDir(t, hostInc)
	installFakeNginx(t, hostNginx, fakeDirs(t, hostRoot, hostInc))
	var calls atomic.Int64
	r := newDockerRig(t, func(o *Options) {
		o.Services = countingController{&calls}
		o.Nginx = hostNginx
	}, nil)
	setManagedUID(t, uint32(os.Getuid()))
	writeTree(t, r.inc, map[string]string{"a.conf": validSite, "b.conf.disabled": validSite})
	ifMatch := func(file string) string {
		b, err := os.ReadFile(filepath.Join(r.inc, file))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		return hex.EncodeToString(sum[:])
	}
	enabled := true
	type step struct {
		name    string
		prepare func(r *provider.Run) error
	}
	bare := func(action string) step {
		return step{action, func(run *provider.Run) error { _, err := r.p.prepare(action, helperInput{}, run); return err }}
	}
	named := func(action, name string) step {
		return step{action + " " + name, func(run *provider.Run) error {
			_, err := r.p.prepare(action, helperInput{Name: name}, run)
			return err
		}}
	}
	write := func(name, action string, req func() writeRequest) step {
		return step{name, func(run *provider.Run) error {
			_, err := r.p.prepareWrite(action, req(), run)
			return err
		}}
	}
	steps := []step{
		bare(actionTest), bare(actionReload), named(actionEnable, "b"), named(actionDisable, "a"),
		named(actionEnable, "a"),
		write("add whatIf", actionAdd, func() writeRequest {
			return writeRequest{Name: "c", Content: validSite, Create: true, Enabled: &enabled, WhatIf: true}
		}),
		write("update whatIf", actionUpdate, func() writeRequest {
			return writeRequest{Name: "a", Content: validSite, IfMatch: ifMatch("a.conf"), WhatIf: true}
		}),
		write("update enabled", actionUpdate, func() writeRequest {
			return writeRequest{Name: "a", Content: validSite + "# 2\n", IfMatch: ifMatch("a.conf")}
		}),
		write("update disabled", actionUpdate, func() writeRequest {
			return writeRequest{Name: "b", Content: validSite + "# 2\n", IfMatch: ifMatch("b.conf.disabled")}
		}),
		bare(actionStart), bare(actionRestart), bare(actionStop),
	}
	built := 0
	// The env's signal is the recording one (WI 4.2): no test sends a real
	// signal, and every call it records is checked below.
	sig := &recSignal{t: t, f: r.f, line: &timeline{}}
	build := func(in helperInput, out io.Writer) (env, error) {
		e, err := newEnv(in, out)
		if err != nil {
			return e, err
		}
		built++
		if e.docker == nil {
			t.Errorf("newEnv built no docker env for %s", in.Action)
		} else {
			e.docker.signal = sig.signal
		}
		if _, ok := e.svc.(dockerController); !ok {
			t.Errorf("%s: the env's service control is %T; want the docker controller", in.Action, e.svc)
		}
		if _, ok := e.nginx.(execTester); !ok {
			t.Errorf("%s: the env's tester is %T; want the exec tester", in.Action, e.nginx)
		}
		return e, nil
	}
	n := 0
	for _, pass := range []string{"running", "stopped"} {
		if pass == "stopped" {
			r.f.stopFake()
		}
		for _, s := range steps {
			n++
			id := fmt.Sprintf("op-%d", n)
			if err := s.prepare(provider.NewRun(id, nil)); err != nil {
				t.Fatalf("%s %s: prepare: %v", pass, s.name, err)
			}
			var out bytes.Buffer
			if code := runHelper(context.Background(), filepath.Join(r.opsDir, id), &out, io.Discard, build); code != 0 {
				t.Fatalf("%s %s: runHelper exited %d\n%s", pass, s.name, code, out.String())
			}
			var res helperResult
			if ok, err := readJSON(filepath.Join(r.opsDir, id), resultFile, &res); !ok || err != nil {
				t.Fatalf("%s %s: result.json: %v, %v", pass, s.name, ok, err)
			}
			t.Logf("%s %s: error %+v", pass, s.name, res.Error)
		}
	}
	if built != n {
		t.Errorf("%d envs built for %d actions", built, n)
	}

	if c := calls.Load(); c != 0 {
		t.Errorf("the host init-system controller was called %d times; want 0", c)
	}
	if c := readFakeCalls(t, hostNginx); len(c) != 0 {
		t.Errorf("the host nginx was run: %+v", c)
	}
	for _, c := range r.f.Calls() {
		switch {
		case strings.HasSuffix(c.Path, "/kill"):
			t.Errorf("an Engine kill: %s?%s (CON-4 as amended, D-15)", callLine(c), c.Query.Encode())
		case c.Method == http.MethodPost && strings.HasSuffix(c.Path, "/exec"):
			var req struct{ Cmd []string }
			if err := json.Unmarshal(c.Body, &req); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(req.Cmd, []string{DefaultNginx, "-t"}) && !slices.Equal(req.Cmd, []string{DefaultNginx, "-v"}) {
				t.Errorf("an exec of %q; want only [nginx -t] or [nginx -v]", req.Cmd)
			}
		}
	}
	if d := r.f.Denied(); len(d) != 0 {
		t.Errorf("the fake denied %d calls: %+v", len(d), d)
	}
	// From WI 4.2 every signal is SIGHUP (recSignal fails the test for any
	// other) to the master the docker policy identified, with same passed.
	// The host /proc identifies no master of the fake container, so no
	// docker action here reloads, and none signals.
	for _, e := range sig.line.of("signal", "") {
		t.Errorf("a signal call: %+v; no docker action here identifies a master", e)
	}
}

// shadowInputFieldType is the type of shadowInput's field name, as written
// in shadow_linux.go.
func shadowInputFieldType(t *testing.T, name string) string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "shadow_linux.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	typ := ""
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != "shadowInput" {
			return true
		}
		for _, fld := range ts.Type.(*ast.StructType).Fields.List {
			for _, n := range fld.Names {
				if n.Name != name {
					continue
				}
				if star, ok := fld.Type.(*ast.StarExpr); ok {
					if id, ok := star.X.(*ast.Ident); ok {
						typ = "*" + id.Name
					}
				} else if id, ok := fld.Type.(*ast.Ident); ok {
					typ = id.Name
				}
			}
		}
		return false
	})
	return typ
}
