// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// Stubs of planning/nginx-docker-runtime/test-cases.md TC-12, TC-13, TC-14,
// TC-15, TC-16, TC-45, TC-58.
// Owner work items: 1.3, 3.1, 3.2. Each test's body comment is the case's
// Setup, Steps and Expected; the owning developer writes the
// test from it once the symbols it names exist and deletes the t.Skip
// line. An un-skipped passing test is the GREEN signal (test-strategy.md,
// RED Stub Style).
//
// nginx-docker-runtime TC-6 to TC-11 (WI 1.2) are implemented: the docker
// runtime's settings, its input.json, the helper's docker prefix and the
// phase 1 fail-closed nexusd side and helper env.

package nginx

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mauktik/nexus/internal/apitypes"
	"github.com/mauktik/nexus/internal/config"
	"github.com/mauktik/nexus/internal/problem"
	"github.com/mauktik/nexus/internal/provider"
	"github.com/mauktik/nexus/internal/providers/nginx/spec"
	"github.com/mauktik/nexus/internal/svcctl"
)

// dockerReason is the phase 1 refusal of every docker-mode path (FR-12).
const dockerReason = "runtime: docker is not yet supported by this nexusd"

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
			build := func(helperInput, io.Writer) (env, error) {
				builds++
				return env{nginx: recordingTester{&tests}, shadow: failShadow{t}, svc: noController{init: dockerInit,
					err: errors.New("no service control here")}, out: io.Discard,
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

// nginx-docker-runtime TC-10: Phase 1 nexusd side fails closed in docker mode
// Owner WI 1.2. Type: integration. Requirements: FR-12.
func TestPhase1NexusdFailsClosed(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "sbin", "nginx")
	p, _ := dockerProvider(t, missing, nil, dockerSection("nginx", "/usr/sbin/nginx", t.TempDir()))
	ctx := context.Background()

	st := p.Preflight(ctx)
	if st.State != apitypes.ProviderUnavailable || st.Reason != dockerReason {
		t.Errorf("Preflight = %s %q, want %s %q", st.State, st.Reason, apitypes.ProviderUnavailable, dockerReason)
	}
	for _, not := range []string{"/usr/sbin/nginx", missing, "init system", "openrc"} {
		if strings.Contains(st.Reason, not) {
			t.Errorf("Preflight reason %q mentions %q", st.Reason, not)
		}
	}

	wantUnavailable := func(what string, err error) {
		t.Helper()
		var pe *problem.Error
		if !errors.As(err, &pe) || pe.Slug() != problem.DependencyUnavailable ||
			!strings.Contains(pe.Detail, dockerReason) {
			t.Errorf("%s = %v, want %s with %q", what, err, problem.DependencyUnavailable, dockerReason)
		}
	}
	_, err := p.status(ctx, spec.StatusInput{})
	wantUnavailable("status", err)
	wantUnavailable("admitReload", p.admitReload(ctx, spec.ServiceActionInput{}))
}

// nginx-docker-runtime TC-11: Phase 1 helper docker env fails closed
// Owner WI 1.2. Type: unit. Requirements: FR-12, FR-14.
func TestPhase1DockerEnvFailsClosed(t *testing.T) {
	in := helperInput{OperationID: "op-1", Action: "docker:test", Runtime: "docker", InitSystem: "docker",
		Nginx: "/usr/sbin/nginx", DockerSocket: "/tmp/ng/d.sock",
		Container: &containerInput{Name: "nginx", IncludeDir: "/etc/nginx/conf.d", Nginx: "/usr/sbin/nginx"},
		Settings:  snapshot(effectiveSettings(config.Default().Providers.Nginx.Settings, alpine.OS))}
	e, err := newDockerEnv(in, io.Discard)
	if err != nil {
		t.Fatalf("newDockerEnv: %v", err)
	}
	if e.docker == nil {
		t.Fatal("newDockerEnv built no docker env")
	}
	defer e.docker.close()
	ctx := context.Background()

	wantRefused := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), dockerReason) {
			t.Errorf("%s = %v, want an error containing %q", what, err, dockerReason)
		}
	}
	_, err = e.svc.Status(ctx, "nginx")
	wantRefused("svc.Status", err)
	_, err = e.svc.Do(ctx, svcctl.Start, "nginx")
	wantRefused("svc.Do(start)", err)
	_, err = e.nginx.Test(ctx)
	wantRefused("nginx.Test", err)
	_, err = e.shadow.Test(ctx, "a.conf", "/nonexistent/candidate")
	wantRefused("shadow.Test", err)
	if e.svc.Init() != dockerInit {
		t.Errorf("svc.Init() = %q, want %q", e.svc.Init(), dockerInit)
	}
	for _, f := range []string{"reload", "shadow"} {
		if got := e.docker.unsupported(f); got == "" {
			t.Errorf("unsupported(%q) is empty, want a refusal", f)
		}
	}
}

// nginx-docker-runtime TC-12: Host-mode input.json and shadow.json keep exactly the pre-feature
// key sets
// Owner WI 1.3. Type: unit. Requirements: NFR-1, FR-14.
func TestHostInputKeySetsUnchanged(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-12 (WI 1.3)")

	// Setup: A host-mode provider. The expected key sets are typed from the base SHA's `helperInput`,
	// and the test cites `helperio.go@7484c04`.
	// Steps:
	//   1. Run `prepare` for the 9 actions, with the optional fields each takes (`name`, `create`,
	//     `ifMatch`, `enabled`, `whatIf`).
	//   2. Decode each `input.json` into `map[string]any`.
	//   3. Marshal a host `shadowInput`.
	// Expected:
	//   - The top-level keys are exactly `operationId`, `action`, `settings`, `initSystem`, `nginx`
	//     plus that action's optional keys, and `settings` has its 8 keys.
	//   - `runtime`, `container` and `dockerSocket` are absent, and `action` has no `docker:` prefix.
	//   - `shadow.json` has exactly `includeDir`, `nginx`, `name` and `sizeBytes`.
}

// nginx-docker-runtime TC-13: In docker mode the nexusd side never calls the init system or the
// host nginx
// Owner WI 1.3 (permanent; extended by TC-45). Type: integration. Requirements: FR-12, NFR-1.
func TestDockerModeNeverCallsHostNexusd(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-13 (WI 1.3)")

	// Setup: A docker-mode provider with `Options.Services` set to a counting `svcctl.Controller`
	// (every method increments a counter), and `Options.Nginx` set to a recording fakenginx (calls
	// read with `readFakeCalls`).
	// Steps:
	//   1. Call `status`, `Preflight`, `admitReload`, and `prepare` for each of the 9 actions.
	// Expected:
	//   - The counter is 0.
	//   - `readFakeCalls` returns no entries.
	//   - No file named `<fakenginx>.json.denied` exists.
}

// nginx-docker-runtime TC-14: newEnv on docker input never builds a host controller, nginxBin or
// shadowBin
// Owner WI 1.3 (permanent). Type: unit. Requirements: FR-12, FR-14.
func TestDockerEnvHasNoHostComponents(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-14 (WI 1.3)")

	// Setup: A docker `helperInput` with `InitSystem` set to `systemd`, and a second one with
	// `openrc`.
	// Steps:
	//   1. Call `newEnv` on each input.
	// Expected:
	//   - `e.svc` is not any type from `internal/svcctl` (checked with
	//     `reflect.TypeOf(e.svc).PkgPath()`).
	//   - `e.nginx` is not `nginxBin`, and `e.shadow` is not `shadowBin`.
	//   - `e.docker != nil`.
	//   - The assertions hold for every later phase's env types (the dockerController, execTester and
	//     dockerShadow types).
}

// nginx-docker-runtime TC-15: An input.json without runtime runs as host
// Owner WI 1.3. Type: integration. Requirements: FR-14.
func TestInputWithoutRuntimeIsHost(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-15 (WI 1.3)")

	// Setup:
	//   - A raw JSON literal in the base format (`operationId`, `action: "test"`, `settings{…8 keys}`,
	//     `initSystem: "systemd"`, `nginx: <fakenginx>`), typed as text so the new marshaler cannot add
	//     fields.
	//   - The `svcctltest` fake runner.
	//   - A temp `includeDir` with a valid site.
	// Steps:
	//   1. `runAction` with the real `newEnv`.
	// Expected:
	//   - The result is `valid: true`.
	//   - fakenginx's call log shows one `-t`.
	//   - `e.docker == nil` in the built env.
	//   - No socket is dialled: the test sets `dockerSocket` nowhere, and an environment with no
	//     listener at `/run/docker.sock` makes no difference.
}

// nginx-docker-runtime TC-16: A pre-feature helper refuses a docker-mode operation
// Owner WI 1.3. Type: unit. Requirements: FR-12, A-23 (D-10).
func TestDowngradedHelperRefusesDockerAction(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-16 (WI 1.3)")

	// Setup: A docker `input.json` from `prepare test`, rewritten with `runtime`, `container` and
	// `dockerSocket` deleted. This is how the base helper's struct would see it, because its
	// non-strict decode drops unknown keys. A `build` that fails the test if called.
	// Steps:
	//   1. Call `runAction`.
	// Expected:
	//   - The call fails `internal-error` with exactly "the helper has no action \"docker:test\";
	//     nothing was changed".
	//   - `build` is not called.
}

// nginx-docker-runtime TC-45: The real docker reads never touch the host init system or nginx
// Owner WI 3.1 (extends TC-13). Type: integration. Requirements: FR-12.
func TestDockerModeNeverCallsHostNexusdRealPaths(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-45 (WI 3.1)")

	// Setup: TC-13's counting fakes, with the fake Engine running, and again with it stopped.
	// Steps:
	//   1. Run TC-13's steps against the real docker branches.
	// Expected:
	//   - The counter is 0, and the fakenginx call log is empty.
	//   - Every Engine call is on the fake socket.
}

// nginx-docker-runtime TC-58: No docker action ever calls a host-only component
// Owner WI 3.2 (permanent; the 4.2 and 5.3 developers keep it green as gates lift). Type:
// integration. Requirements: FR-12, FR-14, CON-4.
func TestDockerActionsNeverCallHost(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-58 (WI 3.2)")

	// Setup:
	//   - A wrapped `newDockerEnv` env.
	//   - A host `lcTester` and a host `ShadowTester` that fail the test when called, made reachable
	//     by injecting them into a fixture that would use them if a branch fell through.
	//   - `Options.Services` counting, and a recording fakenginx at the host `nginx` path.
	// Steps:
	//   1. Run all 9 docker actions with the fake running.
	//   2. Run them again with it stopped, including `whatIf` and writes to both enabled and disabled
	//     targets.
	// Expected:
	//   - No host component is called, and the counter is 0.
	//   - The host fakenginx call log is empty.
	//   - Every exec the fake recorded has `Cmd` in `{[nginx,-t],[nginx,-v]}`, and every kill signal
	//     is `HUP`. The fake's `denied` log is empty (CON-4, OOS-1).
}
