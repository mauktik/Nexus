// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// Stubs of planning/nginx-docker-runtime/test-cases.md TC-18, TC-19, TC-20, TC-21, TC-22, TC-E1.
// Owner work items: 2.1. Each test's body comment is the case's
// Setup, Steps and Expected; the owning developer writes the
// test from it once the symbols it names exist and deletes the t.Skip
// line. An un-skipped passing test is the GREEN signal (test-strategy.md,
// RED Stub Style).

package nginx

import "testing"

// nginx-docker-runtime TC-18: newEngine wraps the shared dockerengine.NewClient, socket check
// included, and never returns a typed nil
// Owner WI 2.1. Type: unit. Requirements: FR-3, CON-3, OOS-2 (D-11, review F1 and F8).
func TestNewEngineUsesSharedConstruction(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-18 (WI 2.1)")

	// Setup: The sockets `""`, `run/docker.sock` (relative), `unix:///run/docker.sock`,
	// `tcp://127.0.0.1:2375`, and `/run/do\x00cker.sock`.
	// Steps:
	//   1. Call `newEngine(s)` for each socket.
	//   2. Call `dockerengine.NewClient(s)` for each socket.
	//   3. Call `docker.New(...).Configure` with a docker section using the same socket.
	//   4. For `""`, `run/docker.sock` and `unix:///run/docker.sock`, build `newDockerEnv` on an input
	//     whose `dockerSocket` is that socket, then call the env's close path (`runAction`'s
	//     `e.docker.close()` branch, reached with whatever `newDockerEnv` returned).
	// Expected:
	//   - Every call in steps 1 to 3 fails, naming `providers.docker.socket`.
	//   - For each socket the three error texts are equal. That equality is the proof of a single
	//     construction (CON-3).
	//   - **Typed nil (F8).** In step 1, `eng == nil` holds as an interface comparison (`var eng
	//     engineAPI; eng, err = newEngine(s); eng == nil`) for every failing socket. A
	//     `reflect.ValueOf(eng).IsValid()` check is false too, so no non-nil `engineAPI` holds a nil
	//     `*client.Client`.
	//   - In step 4, `newDockerEnv` fails with the same text, and the close path returns without a
	//     panic (the call runs under `defer func(){ if r := recover(); r != nil { t.Fatal(r) } }()`).
	//   - `newEngine("/tmp/ng/d.sock")` succeeds without connecting: the fake records no request, and
	//     `Close` returns nil.
	//   - `engine.go`'s imports (`go list -json` `Imports`) are only the moby `client`, `api` and
	//     `errdefs` packages, `internal/dockerengine`, `internal/svcctl` and the standard library. No
	//     production file in `internal/providers/nginx` imports `net/http` or any `net/http/...`
	//     package. The existing nginx-provider TC-103 guard stays green unedited.
}

// nginx-docker-runtime TC-19: engineErr classifies real moby client errors by delivery, as FR-4
// requires
// Owner WI 2.1. Type: integration. Requirements: FR-4, NFR-4 (review F6, A-39).
func TestEngineErrClassification(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-19 (WI 2.1)")

	// Setup: Each condition is produced for real, never as a hand-built error value. Each call is made
	// through `engineCall`, so its context carries `dockerengine.Track`. The test also keeps each
	// call's `*Delivery` (it calls `Track` itself for the rows that read `Connected()`):
	//   - **absent:** a path with no file;
	//   - **refused:** a socket file whose listener was closed;
	//   - **hung:** the fake in `hang` mode, called with a 200 ms context;
	//   - **404:** inspect of an unknown name;
	//   - **409:** kill of a stopped container;
	//   - **500:** `fail5xx` on restart;
	//   - **dropped:** `dropAfterEffect("/restart")` on a running container: the fake applies the
	//     restart, then closes the connection with no response.
	// Steps:
	//   1. Make the real moby call for each condition.
	//   2. Pass each error, with its `Delivery`, to `engineErr`.
	//   3. Pass the dropped row's error to `engineErr(err, nil)`.
	//   4. Pass each error to `engineReason(socket, err, timeout)`.
	//   5. Read `internal/providers/nginx/engine.go`.
	// Expected:
	//   - absent, refused, 404 and 409 give `errors.Is(err, svcctl.ErrNotStarted)`. For absent and
	//     refused, `Connected()` is false, read from the real moby call's `Delivery`.
	//   - hung gives `errors.Is(err, context.DeadlineExceeded)` and not `ErrNotStarted`.
	//   - 500 gives neither.
	//   - **dropped (delivery unknown, F6).** `client.IsErrConnectionFailed(err)` is true for the raw
	//     moby error, which is the reason the design cannot use it (A-39). `Connected()` is true.
	//     `engineErr` gives an error that is neither `ErrNotStarted` nor a context error, so it is
	//     possibly delivered. The fake's next inspect shows a new `State.Pid` and a later `StartedAt`:
	//     the restart took effect.
	//   - Step 3 (no `Delivery`) also gives an unwrapped error: a nil `d` is never read as "not
	//     started".
	//   - The `engineReason` texts name the socket path for absent, refused, hung and dropped, and name
	//     the timeout for hung. They never contain the Engine's raw HTTP body for a 5xx (it is logged,
	//     not sent).
	//   - In step 5, `engine.go` contains no `IsErrConnectionFailed` and no `http.Status` identifier.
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

	// Setup: The directory listing of `testdata/docker/` (the `spike/` subdirectory excluded: it has
	// its own README and its own scan, TC-S1 and TC-S9) and the README table.
	// Steps:
	//   1. Match the files to the README rows.
	//   2. Scan every fixture.
	// Expected:
	//   - Every file has exactly one row, and every row names an existing file.
	//   - Every row has an Engine version, image digest, command, date and HTTP status. `synthetic`
	//     rows say what was edited from which captured file, or, for a fixture with no capture, which
	//     source it was derived from:
	//     - `info-rootless.json` and `info-userns.json`: edited from `info-rootful.json`;
	//     - `start-dead.json` (F3, A-38): no capture; its source is moby `daemon/start.go`
	//       `validateState`, status 409, message `container is marked for removal and cannot be
	//       started`. The test checks that row's status is 409 and that the fixture's `message` equals
	//       that text.
	//   - Once WI 2.1 is complete, no row is marked `UNCONFIRMED`. The host's view of the master
	//     (`proc-master.txt`) is a WI 1.4 readback under `spike/`, not a WI 2.1 fixture.
	//   - The scan finds:
	//     - no IPv4 literal outside `127.0.0.0/8`, `0.0.0.0`, `192.0.2.0/24`, `198.51.100.0/24` and
	//       `203.0.113.0/24`;
	//     - no IPv6 literal other than `::`, `::1` and `2001:db8::/32`;
	//     - no absolute path outside `/srv/nginx`, `/etc/nginx`, `/usr/sbin`, `/usr/bin`, `/sbin`,
	//       `/bin`, `/var/log/nginx`, `/var/cache/nginx`, `/run`, `/proc`, `/dev`,
	//       `/docker-entrypoint*` and `/Users/devuser`;
	//     - no `NetworkSettings`, `GraphDriver`, `LogPath`, `ResolvConfPath`, `HostsPath` or
	//       `HostnamePath` key;
	//     - no `Config.Labels` key and no `HostConfig.LogConfig` key (the official image's `maintainer`
	//       label holds an email address, which the `sensitive-scan` hook rejects);
	//     - a `Config.Hostname`, where present, equal to the first 12 hex digits of the fixed
	//       placeholder container ID, never a real container ID prefix;
	//     - a `Config.Env` whose keys are only the official image's own: `PATH`, `NGINX_*`, `NJS_*`,
	//       `PKG_RELEASE` and `DYNPKG_RELEASE`, plus the keys a `synthetic` row names. Any other key
	//       means the capture container was started with `-e`, which the strategy forbids;
	//     - no `@` between two word characters (an email address) anywhere in a fixture;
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
