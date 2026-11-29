// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// Stubs of planning/nginx-docker-runtime/test-cases.md TC-6, TC-7, TC-8, TC-9,
// TC-10, TC-11, TC-12, TC-13, TC-14, TC-15, TC-16, TC-45, TC-58.
// Owner work items: 1.2, 1.3, 3.1, 3.2. Each test's body comment is the case's
// Setup, Steps and Expected; the owning developer writes the
// test from it once the symbols it names exist and deletes the t.Skip
// line. An un-skipped passing test is the GREEN signal (test-strategy.md,
// RED Stub Style).

package nginx

import "testing"

// nginx-docker-runtime TC-6: Docker-mode effective settings: the service is the container name
// and includeDir has no distribution default
// Owner WI 1.2. Type: unit. Requirements: FR-1, FR-2, FR-7 (OQ-4).
func TestDockerEffectiveSettings(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-6 (WI 1.2)")

	// Setup: A `Provider` built with `Options.Nginx = /usr/sbin/nginx` and the platform `{Init:
	// OpenRC, OS: alpine}`. On this platform the host default `includeDir` would be
	// `/etc/nginx/http.d`.
	// Steps:
	//   1. `Configure` with `runtime: docker`, `container.name: /nginx`, `container.nginx:
	//     /opt/nginx/sbin/nginx` and `includeDir: /srv/nginx/conf.d`.
	//   2. Read `effectiveSettings`, `containerName` and `nginxPath`.
	//   3. Configure `runtime: host` with the same platform.
	// Expected:
	//   - Step 2: `Service == "nginx"` (one leading `/` stripped), `IncludeDir ==
	//     "/srv/nginx/conf.d"`, `nginxPath == "/opt/nginx/sbin/nginx"`, `docker() == true`.
	//   - `containerName("//nginx")` strips only one slash and returns `/nginx`. Validation already
	//     refuses that name (TC-ERR2).
	//   - Step 3: `IncludeDir == "/etc/nginx/http.d"` and `nginxPath == "/usr/sbin/nginx"`, exactly as
	//     at the base.
}

// nginx-docker-runtime TC-7: prepare in docker mode writes the docker input.json for every action
// Owner WI 1.2. Type: unit. Requirements: FR-14, FR-1, FR-2, FR-3.
func TestDockerPrepareInput(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-7 (WI 1.2)")

	// Setup: A docker-mode provider with `Options.DockerSocket = func() string { return
	// "/tmp/ng/d.sock" }`.
	// Steps:
	//   1. Run `prepare` for each of `test`, `start`, `stop`, `restart`, `reload`, `enable`,
	//     `disable`, `add` and `update`.
	//   2. Decode each `input.json` into `map[string]any`.
	// Expected:
	//   - Each input has `runtime: "docker"`, `container: {name: "nginx", includeDir:
	//     "/etc/nginx/conf.d", nginx: <container.nginx>}`, `dockerSocket: "/tmp/ng/d.sock"`, `nginx:
	//     <container.nginx>`, `initSystem: "docker"`, `settings.service: "nginx"` and `action: "docker:"
	//     + <action>`.
	//   - No site content appears in `input.json`.
	//   - Content is only in the 0600 `content` file, as host mode does it. For `add` and `update`,
	//     the test's unique marker string does not occur in `input.json`.
}

// nginx-docker-runtime TC-8: The Docker socket is read at use time, and nil means the
// configuration default
// Owner WI 1.2. Type: integration (live-state). Requirements: FR-3, ASM-8 (OQ-2).
func TestDockerSocketReadAtUseTime(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-8 (WI 1.2)")

	// Setup:
	//   - Provider A, with `DockerSocket` nil.
	//   - Provider B, whose `DockerSocket` returns a variable `sock`, first set to `/tmp/ng/a.sock`.
	// Steps:
	//   1. Run `prepare test` on A.
	//   2. Run `prepare test` on B.
	//   3. Set `sock = "/tmp/ng/b.sock"`.
	//   4. Run `prepare test` on B again.
	// Expected:
	//   - A's input has `dockerSocket == config.Default().Providers.Docker.Socket`, read from
	//     `config.Default()` in the test.
	//   - B's first input has `/tmp/ng/a.sock` and its second has `/tmp/ng/b.sock`. The second read is
	//     not a stale snapshot.
}

// nginx-docker-runtime TC-9: runAction accepts the docker prefix only with runtime docker, and
// always closes the docker env
// Owner WI 1.2. Type: unit. Requirements: FR-14, FR-12, A-23.
func TestRunActionDockerPrefix(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-9 (WI 1.2)")

	// Setup: An injected `build` that records its calls and returns an env whose `docker.close` counts
	// its calls. A temp `includeDir` holding one site, and a tree hash taken before.
	// Steps:
	//   1. `{runtime: docker, action: "docker:test"}`.
	//   2. `{runtime: "host", action: "docker:test"}`.
	//   3. `{action: "docker:test"}`, with no runtime.
	//   4. `{runtime: docker, action: "test"}`.
	//   5. `{runtime: docker, action: "docker:frobnicate"}`.
	// Expected:
	//   - Step 1 builds the env and dispatches `test`, and `close` is called exactly once.
	//   - Steps 2 to 4 are refused `internal-error` with "nothing was changed".
	//   - Step 5 is refused with "the helper has no action \"docker:frobnicate\"; nothing was
	//     changed".
	//   - For steps 2 to 5, `build` is not called, or, if the order puts the check after `build`,
	//     `close` is called exactly once.
	//   - `includeDir` hashes are unchanged in every case.
}

// nginx-docker-runtime TC-10: Phase 1 nexusd side fails closed in docker mode
// Owner WI 1.2. Type: integration. Requirements: FR-12.
func TestPhase1NexusdFailsClosed(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-10 (WI 1.2)")

	// Setup: A docker-mode provider on a platform where `/usr/sbin/nginx` does not exist on the test
	// host (the `Options.Nginx` path points into an empty temp directory).
	// Steps:
	//   1. `Preflight`.
	//   2. `status`.
	//   3. `admitReload`.
	// Expected:
	//   - `Preflight` is `unavailable` with the reason "runtime: docker is not yet supported by this
	//     nexusd". It does not mention `/usr/sbin/nginx` or the init system.
	//   - `status` and `admitReload` are `dependency-unavailable` with the same reason.
}

// nginx-docker-runtime TC-11: Phase 1 helper docker env fails closed
// Owner WI 1.2. Type: unit. Requirements: FR-12, FR-14.
func TestPhase1DockerEnvFailsClosed(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-11 (WI 1.2)")

	// Setup: A docker `helperInput`.
	// Steps:
	//   1. Call `newDockerEnv`.
	//   2. Call `svc.Status`, `svc.Do(Start)`, `nginx.Test`, `shadow.Test`, and `docker.unsupported`
	//     for `"reload"` and `"shadow"`.
	// Expected:
	//   - Every call returns an error containing "runtime: docker is not yet supported by this
	//     nexusd".
	//   - `unsupported` returns non-empty text for both features.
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
