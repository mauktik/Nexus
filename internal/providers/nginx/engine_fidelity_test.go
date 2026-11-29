// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// Stubs of planning/nginx-docker-runtime/test-cases.md TC-18, TC-19, TC-20,
// TC-21, TC-22, TC-E1.
// Owner work items: 2.1. Each test's body comment is the case's
// Setup, Steps and Expected; the owning developer writes the
// test from it once the symbols it names exist and deletes the t.Skip
// line. An un-skipped passing test is the GREEN signal (test-strategy.md,
// RED Stub Style).

package nginx

import "testing"

// nginx-docker-runtime TC-18: NewEngineClient is the docker provider's construction, socket check
// included
// Owner WI 2.1. Type: unit. Requirements: FR-3, CON-3, OOS-2.
func TestNewEngineClientIsTheDockerConstruction(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-18 (WI 2.1)")

	// Setup: The sockets `""`, `run/docker.sock` (relative), `unix:///run/docker.sock`,
	// `tcp://127.0.0.1:2375`, and `/run/do\x00cker.sock`.
	// Steps:
	//   1. Call `newEngine(s)` for each socket.
	//   2. Call `docker.New(...).Configure` with a docker section using the same socket.
	// Expected:
	//   - Every call fails, naming `providers.docker.socket`.
	//   - The error text from step 1 equals the text from step 2 for each socket. That equality is the
	//     proof of a single construction.
	//   - `newEngine("/tmp/ng/d.sock")` succeeds without connecting: the fake records no request.
	//   - `engine.go` imports no package other than the moby `client`, `api` and `errdefs` for Engine
	//     access (`go list -json` `Imports`), and no production file in `internal/providers/nginx`
	//     imports `net/http`. The existing nginx-provider TC-103 guard stays green unedited.
}

// nginx-docker-runtime TC-19: engineErr classifies real moby client errors as FR-4 requires
// Owner WI 2.1. Type: integration. Requirements: FR-4, NFR-4.
func TestEngineErrClassification(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-19 (WI 2.1)")

	// Setup: Each condition is produced for real, never as a hand-built error value:
	//   - **absent:** a path with no file;
	//   - **refused:** a socket file whose listener was closed;
	//   - **hung:** the fake in `hang` mode, called with a 200 ms context;
	//   - **404:** inspect of an unknown name;
	//   - **409:** kill of a stopped container;
	//   - **500:** `fail5xx` on restart.
	// Steps:
	//   1. Make the real moby call for each condition.
	//   2. Pass each error to `engineErr`.
	//   3. Pass each error to `engineReason(socket, err, timeout)`.
	// Expected:
	//   - absent, refused, 404 and 409 give `errors.Is(err, svcctl.ErrNotStarted)`.
	//   - hung gives `errors.Is(err, context.DeadlineExceeded)` and not `ErrNotStarted`.
	//   - 500 gives neither.
	//   - The `engineReason` texts name the socket path for absent, refused and hung, and name the
	//     timeout for hung. They never contain the Engine's raw HTTP body for a 5xx (it is logged, not
	//     sent).
}

// nginx-docker-runtime TC-20: The fake Engine returns what the captured Engine returned for every
// fixture
// Owner WI 2.1. Type: integration. Requirements: NFR-4.
func TestFakeEngineMatchesCapturedFixtures(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-20 (WI 2.1)")

	// Setup: Each fixture in `testdata/docker/`, and the README row that names its request and HTTP
	// status.
	// Steps:
	//   1. Put the fake in the state the row's command describes.
	//   2. Issue the row's request through the real moby client.
	//   3. Decode the fixture into the same moby type.
	// Expected:
	//   - The status code equals the row's.
	//   - Every field the production code reads is equal in the fake's answer and the fixture:
	//     `State.{Status, Running, Paused, Restarting, OOMKilled, Dead, Pid, ExitCode, StartedAt,
	//     FinishedAt}`, `RestartCount`, `Name`, `Id`, `Config.{Env, Tty, Hostname}`,
	//     `HostConfig.UsernsMode`, `Mounts[].{Type, Source, Destination, RW}`, `ExecInspect.{Running,
	//     ExitCode, Pid}`, the `PathStat` `Mode`, `Info.SecurityOptions`, and the error `message`.
	//   - For `exec-env-bare-names.json`, the environment the fake hands its exec subprocess equals
	//     the captured readback, as a set and in order (A-8).
}

// nginx-docker-runtime TC-21: Every Engine fixture has provenance and is scrubbed
// Owner WI 2.1. Type: unit. Requirements: NFR-4, CON-1.
func TestDockerFixtureProvenanceAndScrub(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-21 (WI 2.1)")

	// Setup: The directory listing and the README table.
	// Steps:
	//   1. Match the files to the README rows.
	//   2. Scan every fixture.
	// Expected:
	//   - Every file has exactly one row, and every row names an existing file.
	//   - Every row has an Engine version, image digest, command, date and HTTP status. `synthetic`
	//     rows (rootless and userns info) say what was edited from which captured file.
	//   - Once WI 2.1 is complete, no row is marked `UNCONFIRMED` except `proc-master.txt` (A-7,
	//     confirmed by the live gate).
	//   - The scan finds:
	//     - no IPv4 literal outside `127.0.0.0/8`, `0.0.0.0`, `192.0.2.0/24`, `198.51.100.0/24` and
	//       `203.0.113.0/24`;
	//     - no IPv6 literal other than `::`, `::1` and `2001:db8::/32`;
	//     - no absolute path outside `/srv/nginx`, `/etc/nginx`, `/usr/sbin`, `/usr/bin`, `/sbin`,
	//       `/bin`, `/var/log/nginx`, `/var/cache/nginx`, `/run`, `/proc`, `/dev`, `/docker-entrypoint*`
	//       and `/Users/devuser`;
	//     - no `NetworkSettings`, `GraphDriver`, `LogPath`, `ResolvConfPath`, `HostsPath` or
	//       `HostnamePath` key;
	//     - no `Config.Labels` key and no `HostConfig.LogConfig` key (the image's `maintainer` label
	//       holds an email address);
	//     - a `Config.Hostname`, where present, equal to the first 12 hex digits of the fixed
	//       placeholder container ID;
	//     - `Config.Env` keys only `PATH`, `NGINX_*`, `NJS_*`, `PKG_RELEASE` and `DYNPKG_RELEASE`, plus
	//       the keys a `synthetic` row names (any other key means the capture used `-e`);
	//     - no email address (`\w@\w`) in any fixture;
	//     - a container `Name` that is always `/nginx` (or `/nginx-old-…` in the replacement fixture).
}

// nginx-docker-runtime TC-22: The fake Engine encodes the NFR-4 constraints
// Owner WI 2.1. Type: integration. Requirements: NFR-4, OOS-1, CON-4.
func TestFakeEngineEncodesConstraints(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-22 (WI 2.1)")

	// Setup: The fake with one container `nginx`. Each subtest drives the real moby client.
	// Steps and expected (one subtest per row):
	//   1. Inspect `nope` gives 404.
	//   2. Kill `HUP` while stopped gives 409 with the fixture text. While paused it gives 409 with
	//     the paused text.
	//   3. `ExecCreate` while stopped gives 409, and while paused gives 409.
	//   4. Stop while stopped gives 304, which the moby client returns as nil, and nothing changes.
	//     Start while running gives 304 in the same way.
	//   5. Restart while running returns after `State.Pid` is a new non-zero value and `StartedAt` is
	//     later. The test reads both from an inspect issued from a goroutine that starts as soon as the
	//     restart call returns. Restart while stopped starts the container.
	//   6. A stopped container has `Pid == 0`, and a never-started one has `StartedAt == FinishedAt ==
	//     "0001-01-01T00:00:00Z"`.
	//   7. In an exec of fakenginx on an invalid configuration, the raw demuxed stream carries no exit
	//     code, and `ExecInspect.ExitCode == 1`. With `inspectRunningOnce`, the first inspect after EOF
	//     says `Running: true` and the second says false.
	//   8. `ExecCreate` with `Cmd [/bin/sh -c id]`, or `Tty: true`, or `User: "101"`, and kill with
	//     `KILL`, each land in `denied`, and the strictness `t.Cleanup` reports them, checked through a
	//     sub-`testing.T` probe.
	//   9. `POST /containers/create`, `DELETE /containers/nginx`, `POST /containers/nginx/rename` and
	//     `POST /images/create` each give 501 and are recorded in `denied`.
	//   10. With the `healthy` model and no request, the state is the same at t=0 and at t=1 s. The
	//     fake never changes state on its own.
}

// nginx-docker-runtime TC-E1: The fake's crash-loop model and its start-while-restarting answer
// match the captured Engine
// Owner WI 2.1. Type: integration. Requirements: NFR-4, ASM-7, A-33.
func TestFakeCrashLoopMatchesCapture(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-E1 (WI 2.1)")

	// Setup:
	//   - `testdata/docker/inspect-crashloop.jsonl`: the official image with an invalid
	//     `conf.d/x.conf` and `--restart unless-stopped`, inspected every 100 ms for 5 s, with the
	//     capture command in the README.
	//   - `start-restarting.txt`: the status and body of `POST /containers/<id>/start` during that
	//     loop.
	// Steps:
	//   1. Run the fake with `runFor` and backoff derived from the capture: the medians of the
	//     observed `running` and `restarting` dwell times.
	//   2. Poll it every 100 ms for 5 s.
	//   3. Send a start while it is `restarting`.
	// Expected:
	//   - The fake's sequence of `(Status, RestartCount)` changes equals the capture's, in order, up
	//     to the capture's length.
	//   - `StartedAt` changes exactly when `RestartCount` increments.
	//   - The start answer's status and message equal `start-restarting.txt`.
}
