// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// Stubs of planning/nginx-docker-runtime/test-cases.md TC-1, TC-2, TC-3, TC-
// ERR1, TC-ERR2, TC-ERR3, TC-ERR4, TC-ERR5, TC-ERR6.
// Owner work items: 1.1. Each test's body comment is the case's
// Setup, Steps and Expected; the owning developer writes the
// test from it once the symbols it names exist and deletes the t.Skip
// line. An un-skipped passing test is the GREEN signal (test-strategy.md,
// RED Stub Style).

package config

import "testing"

// nginx-docker-runtime TC-1: Defaults are runtime host with an empty container section and the
// default nginx path
// Owner WI 1.1. Type: unit. Requirements: FR-1, FR-2, FR-16.
func TestNginxDockerDefaults(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-1 (WI 1.1)")

	// Setup: `config.Default()`, and a config file with no `runtime` or `container` key.
	// Steps:
	//   1. Read `Default().Providers.Nginx.Settings`.
	//   2. Load the file.
	//   3. Run the existing `TestDefaultConfigMatchesDefaultsAndHasEveryKey` (it must pass unedited).
	// Expected:
	//   - `Runtime == "host"`, `Container == NginxContainerConfig{Name: "", IncludeDir: "", Nginx:
	//     "/usr/sbin/nginx"}`.
	//   - The loaded config equals the defaults.
	//   - `deploy/nexusd.default.yaml` spells `runtime`, `container.name`, `container.includeDir` and
	//     `container.nginx` at those values (the existing every-key test passes).
	//   - The new fields are the last two of `NginxConfig`. `reflect.TypeOf(NginxConfig{})` field
	//     order: every field before them keeps its index.
}

// nginx-docker-runtime TC-2: A complete docker configuration validates, and the service rule is
// skipped in docker mode
// Owner WI 1.1. Type: unit. Requirements: FR-1, FR-2.
func TestNginxDockerConfigValidates(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-2 (WI 1.1)")

	// Setup: `runtime: docker`, `includeDir: /srv/nginx/conf.d`, `container: {name: nginx, includeDir:
	// /etc/nginx/conf.d, nginx: /usr/sbin/nginx}`, and `service: "not a valid unit!"`.
	// Steps:
	//   1. Validate.
	//   2. Validate the same config with `runtime: host` and a valid `includeDir`.
	//   3. Validate it again with `container.name` set to each of `/nginx`, `ab`, `nginx_1.a-b`, 12
	//     lowercase hex characters, and 64 lowercase hex characters.
	// Expected:
	//   - Step 1 has no error. The invalid `service` is not checked in docker mode.
	//   - Step 2 fails naming `providers.nginx.service` (the existing host rule).
	//   - Every name in step 3 validates.
}

// nginx-docker-runtime TC-3: A container section under runtime host is ignored, but the strict
// decoder still applies
// Owner WI 1.1. Type: unit. Requirements: FR-1 (OQ-6), FR-2.
func TestNginxContainerIgnoredUnderHost(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-3 (WI 1.1)")

	// Setup: `runtime: host` (and, separately, the key absent) with `container: {name: "-bad",
	// includeDir: "relative/dir", nginx: "nginx"}`.
	// Steps:
	//   1. Validate both.
	//   2. Load a file with `container: {name: nginx, image: nginx}`, an unknown key, under each
	//     runtime.
	// Expected:
	//   - Step 1 validates with no error mentioning `container`.
	//   - Step 2 fails under both runtimes, naming `providers.nginx.container.image` as unknown (the
	//     strict decoder).
}

// nginx-docker-runtime TC-ERR1: An unknown runtime value fails validation, naming both allowed
// values
// Owner WI 1.1. Type: unit. Requirements: FR-1.
func TestNginxRuntimeRejected(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR1 (WI 1.1)")

	// Setup: `runtime` set to each of `Docker`, `podman`, `""` (explicitly empty), ` docker` and
	// `containerd`.
	// Steps:
	//   1. Validate each.
	// Expected: Each fails with a message containing `providers.nginx.runtime`, `host` and `docker`.
}

// nginx-docker-runtime TC-ERR2: container.name must match Docker's grammar in docker mode
// Owner WI 1.1. Type: unit. Requirements: FR-2.
func TestNginxContainerNameRejected(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR2 (WI 1.1)")

	// Setup: `runtime: docker` with `container.name` set to each of:
	//   - `""`;
	//   - `a`, a single character, which the `+` in the grammar refuses;
	//   - `-nginx`;
	//   - `_nginx`;
	//   - `//nginx`;
	//   - `ngi nx`;
	//   - `nginx/`;
	//   - `ngi\x00nx`;
	//   - `nginx:latest`.
	// Steps:
	//   1. Validate each.
	// Expected:
	//   - Each fails, naming `providers.nginx.container.name`.
	//   - The empty case says it is required with `runtime: docker`.
}

// nginx-docker-runtime TC-ERR3: container.includeDir must be absolute and clean in docker mode
// Owner WI 1.1. Type: unit. Requirements: FR-2.
func TestNginxContainerIncludeDirRejected(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR3 (WI 1.1)")

	// Setup: Each of `""`, `etc/nginx/conf.d`, `/etc/nginx/../conf.d`, `/etc/nginx/conf.d/`,
	// `/etc//nginx/conf.d`, `/etc/nginx/./conf.d` and `/etc/ngi\x00nx`.
	// Steps:
	//   1. Validate each.
	// Expected: Each fails, naming `providers.nginx.container.includeDir`.
}

// nginx-docker-runtime TC-ERR4: container.nginx must be absolute and clean in docker mode
// Owner WI 1.1. Type: unit. Requirements: FR-2, CON-4.
func TestNginxContainerNginxRejected(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR4 (WI 1.1)")

	// Setup: Each of `nginx`, `./nginx`, `/usr/sbin/../sbin/nginx`, `/usr/sbin/nginx/`, `""` and
	// `/usr/sbin/ngi\x00nx`.
	// Steps:
	//   1. Validate each.
	// Expected: Each fails, naming `providers.nginx.container.nginx`.
}

// nginx-docker-runtime TC-ERR5: providers.nginx.includeDir is required in docker mode
// Owner WI 1.1. Type: unit. Requirements: FR-2.
func TestNginxDockerRequiresIncludeDir(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR5 (WI 1.1)")

	// Setup: `runtime: docker`, valid container keys, `includeDir: ""`.
	// Steps:
	//   1. Validate.
	//   2. Validate the same file with `runtime: host` as a control.
	// Expected:
	//   - Step 1 fails, naming `providers.nginx.includeDir` and `runtime: docker`.
	//   - The host control validates. The empty value means the distribution default there, as at the
	//     base.
}

// nginx-docker-runtime TC-ERR6: A bad Docker socket fails validation in docker mode, with the
// docker provider disabled
// Owner WI 1.1. Type: unit. Requirements: FR-3, OQ-2, A-25.
func TestNginxDockerSocketRejected(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR6 (WI 1.1)")

	// Setup: `providers.docker.enabled: false`, `runtime: docker`, valid container keys, and
	// `providers.docker.socket` set to each of `""`, `run/docker.sock` and `unix:///run/docker.sock`.
	// Steps:
	//   1. `config.Load` and validate each.
	//   2. Run `go run ./cmd/nexusd validate-config --config <file>` for each.
	// Expected:
	//   - Every case fails, naming `providers.docker.socket`.
	//   - The fix adds no second copy of `checkSocket`. `grep -c 'func checkSocket'` over the
	//     repository is 1.
}
