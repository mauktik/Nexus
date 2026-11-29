// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// Stubs of planning/nginx-docker-runtime/test-cases.md TC-47, TC-48, TC-49, TC-50, TC-51, TC-52,
// TC-53, TC-54, TC-55, TC-56, TC-57, TC-60, TC-85, TC-110, TC-111, TC-112, TC-E5, TC-E8, TC-E10,
// TC-ERR16, TC-ERR17, TC-ERR18, TC-ERR19, TC-ERR37, TC-132.
// Owner work items: 3.2, 5.3. Each test's body comment is the case's
// Setup, Steps and Expected; the owning developer writes the
// test from it once the symbols it names exist and deletes the t.Skip
// line. An un-skipped passing test is the GREEN signal (test-strategy.md,
// RED Stub Style).

package nginx

import "testing"

// nginx-docker-runtime TC-47: Start of a stopped container skips the pretest and converges
// Owner WI 3.2. Type: integration. Requirements: FR-8, OQ-1, FR-15.
func TestDockerStartFromStopped(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-47 (WI 3.2)")

	// Setup: The fake is exited 0 in the `healthy` model. The env comes from `newDockerEnv` on the
	// fake socket, and `stateTimeout` is 2 s.
	// Steps:
	//   1. Run `runHelper` with `docker:start`.
	// Expected:
	//   - The result is `changed: true`, `state: running`, `mainPid` the fake's new Pid, and
	//     `testOutput: ""`.
	//   - No `ExecCreate` was made.
	//   - The operation log has the line giving the reason the pretest was skipped (with runtime:
	//     docker, `nginx -t` runs in the running container).
	//   - The mutating calls are exactly one `POST /containers/<id>/start`.
	//   - Success is reported only after two inspects at least 250 ms apart with the same `StartedAt`
	//     and `RestartCount`, from the fake's timestamps (A-33).
}

// nginx-docker-runtime TC-48: Start of a running container is a no-op
// Owner WI 3.2. Type: integration. Requirements: FR-8.
func TestDockerStartIdempotent(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-48 (WI 3.2)")

	// Setup: The fake is running.
	// Steps:
	//   1. Run `docker:start`.
	// Expected:
	//   - The result is `changed: false` and `state: running`.
	//   - No mutating call and no exec were made.
}

// nginx-docker-runtime TC-49: A start that ends exited reports failure with the container's last
// log lines
// Owner WI 3.2. Type: integration. Requirements: FR-8, A-12.
func TestDockerStartFailsWithLogs(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-49 (WI 3.2)")

	// Setup: The fake uses `exitsOnStart{code: 1, after: 50ms}`, with logs taken from the
	// `logs-emerg.bin` fixture: 60 lines, the last an `[emerg] invalid port in "x"` line.
	// Steps:
	//   1. Run `docker:start`.
	// Expected:
	//   - The failure detail starts "nginx is failed after start, not running (docker: exited (exit
	//     1)); its last log lines:", contains the `[emerg]` line, and is at most `initOutputCap` bytes.
	//   - The logs request has `tail=50` and both streams.
	//   - The operation log holds exactly the last 50 fixture lines.
	//   - Fetching the tail took no more than 5 s.
	//   - **Cap and close (F9).** The byte length of the last 50 fixture lines, computed in the test,
	//     exceeds `initOutputCap`, so the detail is cut. After the start returns, the fake's open
	//     log-stream count is 0, and `runtime.NumGoroutine()` is back to its value before the start
	//     (polled for at most 1 s).
}

// nginx-docker-runtime TC-50: A crash-looping container never reports a successful start
// Owner WI 3.2. Type: integration. Requirements: FR-8, ASM-7, A-33 (D-9).
func TestDockerStartCrashLoop(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-50 (WI 3.2)")

	// Setup: The fake uses `crashLoop`, with `runFor` and the backoff taken from
	// `inspect-crashloop.jsonl` (TC-E1). `stateTimeout` is 3 s.
	// Steps:
	//   1. Run `docker:start`.
	// Expected:
	//   - The result is not success. It ends `outcome-unknown` with "did not become running within 3s:
	//     it is starting (docker: restarting, restarts <n>)", where `<n>` is the fake's `RestartCount`
	//     at the last inspect.
	//   - The detail has the last log lines.
	//   - The fake saw at least one `running` inspect during the wait (proving that a transient
	//     `running` was not counted).
}

// nginx-docker-runtime TC-51: Restart of a running container pretests by exec, then restarts
// Owner WI 3.2. Type: integration. Requirements: FR-8, FR-6.
func TestDockerRestartRunning(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-51 (WI 3.2)")

	// Setup: The fake is running, and `includeDir` is valid.
	// Steps:
	//   1. Run `docker:restart`.
	// Expected:
	//   - The call order is inspect, then `ExecCreate`/`ExecInspect` of `-t` (exit 0), then `POST
	//     restart?t=<stopGrace>`, then inspects.
	//   - The result is `changed: true`, `state: running`, and a `mainPid` that differs from the
	//     earlier Pid.
	//   - `testOutput` is the exec output.
}

// nginx-docker-runtime TC-52: Restart of a stopped container behaves like start
// Owner WI 3.2. Type: integration. Requirements: FR-8, OQ-1.
func TestDockerRestartStopped(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-52 (WI 3.2)")

	// Setup: The fake is exited 0.
	// Steps:
	//   1. Run `docker:restart`.
	// Expected:
	//   - No exec was made, and `testOutput: ""`.
	//   - The pretest-skipped log line is present.
	//   - The mutating call is `POST start` (as start), not `restart`, and the result ends `running`.
}

// nginx-docker-runtime TC-53: Stop converges to stopped; an already stopped container is
// unchanged
// Owner WI 3.2. Type: integration. Requirements: FR-8.
func TestDockerStop(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-53 (WI 3.2)")

	// Setup: The fake running, then exited 0, then exited 1.
	// Steps:
	//   1. Run `docker:stop` in each state.
	// Expected:
	//   - Running gives `POST stop?t=<stopGrace>` and `changed: true`, `state: stopped`, `mainPid`
	//     null.
	//   - Exited 0 and exited 1 each give `changed: false`, state `stopped` or `failed`, and no
	//     mutating call, as host `TestStopIdempotent`.
}

// nginx-docker-runtime TC-54: The test operation runs nginx -t inside a running container
// Owner WI 3.2. Type: integration. Requirements: FR-6, OQ-1.
func TestDockerTestOp(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-54 (WI 3.2)")

	// Setup: The fake is running, with a valid tree, then an invalid one.
	// Steps:
	//   1. Run `docker:test` on each tree.
	// Expected:
	//   - Valid gives `valid: true`, and invalid gives `valid: false` with the output. Both operations
	//     succeed.
	//   - No host-pid-directory preparation happened (`piddir.go` not reached; its probe file under
	//     the test's run root is absent).
}

// nginx-docker-runtime TC-55: A healthy start is reported after two stable observations, and no
// sooner
// Owner WI 3.2. Type: integration. Requirements: FR-8, A-33.
func TestDockerConvergenceDebounce(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-55 (WI 3.2)")

	// Setup: The fake is exited 0. The `healthy` model gives `running` on the first inspect after the
	// start.
	// Steps:
	//   1. Run `docker:start`, recording the fake's inspect times.
	// Expected:
	//   - At least 2 inspects show `running` with the same `StartedAt` and `RestartCount`.
	//   - The last two are at least 250 ms apart.
	//   - The total time is below `stateTimeout`.
}

// nginx-docker-runtime TC-56: The operation log records Engine calls and the exec argv, never
// site content
// Owner WI 3.2. Type: integration. Requirements: FR-15.
func TestDockerOperationLog(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-56 (WI 3.2)")

	// Setup: A site whose content contains the unique marker `nexus-secret-<random>`.
	// Steps:
	//   1. Run `docker:restart` and `docker:test`.
	//   2. Read the operation logs.
	// Expected:
	//   - The logs contain the pin inspect, `exec create [/usr/sbin/nginx -t] user 0`, exec inspect
	//     with the exit code, `restart (grace 22s)` and the outcome.
	//   - The marker does not appear in any log, in `input.json`, in the fake's recorded exec `Cmd` or
	//     `Env`, or in any audit record (`auditRecords`).
}

// nginx-docker-runtime TC-57: Docker operations share the nginx lane and are audited as host
// operations are
// Owner WI 3.2. Type: integration. Requirements: FR-15.
func TestDockerOneLaneAndAudit(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-57 (WI 3.2)")

	// Setup: `startOps` with a docker-mode config on the fake socket. The fake's exec hook blocks on a
	// FIFO (the fakenginx `blockFifo` control) for the first `-t`.
	// Steps:
	//   1. Submit `nginx test`.
	//   2. Submit `nginx restart`.
	//   3. Wait for the first exec to be created, then check the second operation.
	//   4. Release the FIFO.
	// Expected:
	//   - The second operation stays `queued` until the first finishes.
	//   - The fake sees no `restart` call before the first exec ends.
	//   - `auditRecords(spec.Test.Op().ID)` and `auditRecords(spec.Restart.Op().ID)` each return one
	//     record, with the same fields and shape as the host-mode record for the same op. No audit
	//     record carries `docker:`.
}

// nginx-docker-runtime TC-60: Phase gates refuse unshipped docker features with nothing changed
// Owner WI 3.2. Type: integration. Requirements: FR-12.
func TestDockerPhaseGates(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-60 (WI 3.2)")

	// Setup: The fake is running. One enabled site, one disabled site, and the tree hash.
	// Steps:
	//   1. Run `docker:reload`.
	//   2. Run `docker:enable` on the disabled site and `docker:disable` on the enabled site.
	//   3. Run `docker:update` on the enabled site.
	//   4. Run `docker:add` with `whatIf`, and `docker:update` on the disabled site.
	//   5. Run `docker:enable` on the already-enabled site, as the idempotent control.
	// Expected:
	//   - Steps 1 to 3 are `dependency-unavailable` with "reload verification is not yet supported with
	//     runtime: docker; nothing was changed".
	//   - Step 4 is `dependency-unavailable` with "the shadow test is not yet supported with runtime:
	//     docker; nothing was changed". The refusal comes from the tester `newDockerShadowTester(dir,
	//     in, out, e.docker)` returns in this phase, which `runAction` chose because `e.docker != nil`
	//     (F4).
	//   - Step 5 succeeds with `changed: false`. The idempotent path runs before the gate.
	//   - Nothing is changed in any step.
}

// nginx-docker-runtime TC-85: Shadow-tester selection: docker on Linux, refusal elsewhere, the host
// path unchanged
// Owner WI 5.3. Type: unit. Requirements: FR-11, FR-12, NFR-1.
func TestDockerShadowSelection(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-85 (WI 5.3)")

	// Setup: A docker env built by `newDockerEnv` on the fake socket, and a host env.
	// Steps:
	//   1. Call `newDockerShadowTester(dir, in, out, e.docker)` for the docker env.
	//   2. Call `newShadowTester(dir, in, out)`, the base three-argument signature, for the host env.
	//   3. Run a docker `whatIf` through `runAction`, and read which tester it used (the fake shadow
	//     child's status, or the refusal text on non-Linux).
	//   4. Check the signature at compile time: `var _ func(string, helperInput, io.Writer)
	//     ShadowTester = newShadowTester`.
	// Expected:
	//   - On Linux, step 1 gives a `dockerShadow` and step 2 gives `shadowBin`.
	//   - On other systems step 1 gives `noShadow`, and a docker `whatIf` fails with the existing
	//     "shadow tests need Linux" refusal, nothing changed. Step 2 gives the host's existing
	//     non-Linux tester.
	//   - In step 3, `runAction` used `newDockerShadowTester` because `e.docker != nil` (F4). The host
	//     line `e.shadow = newShadowTester(dir, in, stdout)` is unchanged at the base text (a `git
	//     diff` of that line against the base shows only added lines around it).
	//   - Step 4 compiles. `shadow_other_test.go` (including line 31) and `shadow_linux_test.go` are
	//     unedited (TC-17) and pass.
}

// nginx-docker-runtime TC-E5: Restart of a crash-looping container never takes the success path
// Owner WI 3.2. Type: integration. Requirements: FR-8, OQ-1, A-33.
func TestDockerRestartCrashLoop(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-E5 (WI 3.2)")

	// Setup: The fake in `crashLoop`, with `includeDir` holding `INVALID`.
	// Steps:
	//   1. Run `docker:restart` with the state read while the fake is `restarting`.
	//   2. Run it with the state read while the fake is briefly `running`. The test waits on the
	//     fake's calls log for a running inspect and then submits.
	// Expected:
	//   - Step 1 takes the start path. The start call's answer is the captured TC-E1 one, and the
	//     operation ends without success, with the log lines.
	//   - Step 2 runs the exec pretest. The pretest fails (`valid: false`, or a 409 if the container
	//     exited mid-exec, which counts as could-not-run), and no `ContainerRestart` is sent.
	//   - Neither step reports `running` success.
}

// nginx-docker-runtime TC-E8: Every non-running state is not running for the test operation
// Owner WI 3.2. Type: integration. Requirements: OQ-1, FR-6.
func TestDockerTestOpNotRunningStates(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-E8 (WI 3.2)")

	// Setup: The fake in each of created, exited 1, restarting, paused and removing.
	// Steps:
	//   1. Run `docker:test` in each state.
	// Expected:
	//   - Each fails `nginx-not-running`, with `state` `stopped`, `failed`, `starting`, `unknown` and
	//     `stopping` respectively.
	//   - No `ExecCreate` is sent. The refusal comes before the exec, so even paused never reaches the
	//     409.
}

// nginx-docker-runtime TC-E10: Logs of a TTY container are not demuxed
// Owner WI 3.2. Type: integration. Requirements: FR-8, A-12.
func TestDockerStartFailureLogsTTY(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-E10 (WI 3.2)")

	// Setup: TC-49's setup with `Config.Tty: true`. The fake serves raw, unframed lines, as the Engine
	// does for a TTY.
	// Steps:
	//   1. Run `docker:start`.
	// Expected:
	//   - The failure detail's log lines equal the raw lines.
	//   - No 8-byte header bytes appear in the detail or the log.
}

// nginx-docker-runtime TC-ERR16: Restart of a running container with an invalid configuration
// changes nothing
// Owner WI 3.2. Type: integration. Requirements: FR-8, FR-6.
func TestDockerRestartInvalidRefused(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR16 (WI 3.2)")

	// Setup: The fake is running, and `includeDir` holds `INVALID`.
	// Steps:
	//   1. Run `docker:restart`.
	// Expected:
	//   - The restart fails `nginx-config-invalid`, with the exec output.
	//   - No `restart`, `stop` or `start` call is sent, and the fake's Pid and `StartedAt` are
	//     unchanged.
}

// nginx-docker-runtime TC-ERR17: The test operation on a stopped container is nginx-not-running
// Owner WI 3.2. Type: integration. Requirements: OQ-1, A-20.
func TestDockerTestOpStopped(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR17 (WI 3.2)")

	// Setup: The fake is exited 0.
	// Steps:
	//   1. Run `docker:test`.
	// Expected:
	//   - The test fails `nginx-not-running`, with `state: stopped` and exactly "nginx's container
	//     nginx is stopped: with runtime: docker nginx -t runs inside the running container; start nginx
	//     first; nothing was tested".
	//   - No exec is created.
}

// nginx-docker-runtime TC-ERR18: A container replaced during convergence ends outcome-unknown at
// once, naming both IDs
// Owner WI 3.2. Type: integration. Requirements: FR-5, ASM-5.
func TestDockerReplacedMidConvergence(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR18 (WI 3.2)")

	// Setup: The fake is stopped. `stateTimeout` is 5 s. The fake is told to `replace()` on its second
	// inspect after the start.
	// Steps:
	//   1. Run `docker:start`.
	// Expected:
	//   - The start ends `outcome-unknown`, with the detail containing both 12-character IDs.
	//   - It ends within 1 s of the replacement, far below `stateTimeout`.
	//   - No call is made on the new ID other than the single follow-up inspect by name.
}

// nginx-docker-runtime TC-ERR19: A hung Engine in a helper operation is bounded and reported as
// did-not-complete
// Owner WI 3.2. Type: integration. Requirements: NFR-2, A-26.
func TestDockerHelperHungEngine(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR19 (WI 3.2)")

	// Setup:
	//   - Subtest A: `hangPath` on inspect, with `stateTimeout` 500 ms.
	//   - Subtest B: `hangPath` on exec start, with `testTimeout` 500 ms.
	// Steps:
	//   1. Run `docker:start` in subtest A.
	//   2. Run `docker:test` in subtest B.
	// Expected:
	//   - A is `dependency-unavailable` ("did not complete"), nothing changed, within `500ms +
	//     boundSlack`.
	//   - B is could-not-run within `500ms + 5s + boundSlack`.
}

// nginx-docker-runtime TC-ERR37: With the container stopped, whatIf is nginx-not-running and
// disabled-site writes refuse
// Owner WI 5.3. Type: integration. Requirements: OQ-1, FR-11, A-20.
func TestDockerShadowRefusedWhileStopped(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR37 (WI 5.3)")

	// Setup: The fake is exited 0, with a disabled site.
	// Steps:
	//   1. Run `docker:add` with `whatIf`.
	//   2. Run `docker:update` on the disabled site.
	// Expected:
	//   - Step 1 is `nginx-not-running` with `state: stopped`.
	//   - Step 2 is `dependency-unavailable` with the OQ-1 change text.
	//   - Nothing is changed, and no shadow child is started.
}

// nginx-docker-runtime TC-110: A start whose connection drops after the effect waits for the state,
// as a tool that died after it started
// Owner WI 3.2. Type: integration. Requirements: FR-4, FR-8 (F6, A-39).
func TestDockerStartDroppedAfterEffect(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-110 (WI 3.2)")

	// Setup: The fake is stopped, with `dropAfterEffect("/start")` and the `healthy` model. A second
	// subtest uses `dropAfterEffect("/restart")` on a running container whose pretest passes.
	// Steps:
	//   1. Run `docker:start`.
	//   2. Run `docker:restart` in the second subtest.
	// Expected:
	//   - Neither result says "did not complete" or "nothing was changed".
	//   - The operation log has "failed after it started: …; waiting for the state" (the existing
	//     `converge` line).
	//   - Both end successful with `state: running` and `changed: true`, from the state the fake
	//     reached, with the recorded exit status `-1` (`noExitStatus`).
	//   - The fake recorded exactly one `POST` start (or restart): nothing was retried.
}

// nginx-docker-runtime TC-111: Each inspect in the docker convergence wait ends by the wait's own
// deadline
// Owner WI 3.2. Type: integration. Requirements: NFR-2, A-26 (F10).
func TestDockerAwaitStateBoundedBySlowInspect(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-111 (WI 3.2)")

	// Setup: Scaled timeouts: `stateTimeout` 2 s, `statePoll` as in production (250 ms). The fake is
	// stopped. After the start, its model never reaches a stable `running` (`crashLoop`), and every
	// inspect answers after `0.9 × stateTimeout`.
	// Steps:
	//   1. Run `docker:start`, timing from the `POST` start to the result.
	// Expected:
	//   - The result is `outcome-unknown`, with the last state the wait could read.
	//   - The time from the `POST` start to the result is at most `stateTimeout + statePoll +
	//     boundSlack`, with every value read from the settings under test.
	//   - The fake's log shows no inspect whose request arrived after the wait's deadline. An inspect
	//     cut at the deadline is closed by the client (the fake sees the connection close before it
	//     answered).
	//   - The helper was not stopped: the context of the whole operation is still live afterwards, so
	//     the existing `ctx.Done()` branch was not the one taken.
}

// nginx-docker-runtime TC-112: A start of a dead container fails with the Engine's words and
// nothing changed
// Owner WI 3.2. Type: integration. Requirements: FR-8, FR-4 (F3, A-38).
func TestDockerStartDeadRefused(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-112 (WI 3.2)")

	// Setup: The fake reports `dead` and answers a start with `start-dead.json` (409).
	// Steps:
	//   1. Run `docker:start`.
	// Expected:
	//   - It fails `dependency-unavailable` with the existing `converge` wording, "start of nginx
	//     through docker did not complete: ", followed by text that contains the fixture's `message`.
	//     The detail is compared with the string the existing `converge` format produces for that
	//     error, built in the test, so the test does not depend on whether the text ends "nothing was
	//     changed" (see open item N-6).
	//   - No pretest exec runs, because the container is not running (FR-8).
	//   - Nothing is changed. The fake is still `dead`, and it recorded one `POST` start.
}

// nginx-docker-runtime TC-132: A healthy start with stateTimeout 500 ms ends outcome-unknown,
// running but not yet stable
// Owner WI 3.2. Type: integration. Requirements: FR-8, A-33, NFR-2.
func TestDockerStartShortTimeoutNotYetStable(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-132 (WI 3.2)")

	// Setup: The fake is exited 0 in the `healthy` model, so it reports `running` with one fixed
	// `StartedAt` and `RestartCount` on every inspect after the start. `stateTimeout` is 500 ms,
	// shorter than `dockerStableWindow` (1 s), so no timer jitter at the deadline can let the
	// window close in time. `statePoll` is production's (250 ms).
	// Steps:
	//   1. Run `docker:start`, timing from the `POST` start to the result.
	// Expected:
	//   - The result is `outcome-unknown`, not success.
	//   - Its last state reads "it is running but not yet stable for 1s (docker: <raw>)", where
	//     `<raw>` is the `Raw` string the TC-24 formula builds from the fake's last inspect, never
	//     typed in.
	//   - The fake saw at least one `running` inspect during the wait, so the outcome is the
	//     window, not a missing `running`.
	//   - The fake recorded exactly one `POST` start, and the container is still `running`
	//     afterwards: nothing was undone or retried.
	//   - The time from the `POST` start to the result is at most
	//     `stateTimeout + statePoll + boundSlack`.
}
