// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

//go:build integration

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// Stubs of planning/nginx-docker-runtime/test-cases.md TC-87, TC-88, TC-89,
// TC-90, TC-91, TC-92, TC-93, TC-94, TC-95, TC-96, TC-97, TC-98.
// Owner work items: 6.1. Each test's body comment is the case's
// Setup, Steps and Expected; the owning developer writes the
// test from it once the symbols it names exist and deletes the t.Skip
// line. An un-skipped passing test is the GREEN signal (test-strategy.md,
// RED Stub Style).

package integration

import "testing"

// nginx-docker-runtime TC-87: The capability check is available against a real Engine, under the
// real nexusd sandbox
// Owner WI 6.1. Type: integration (harness). Requirements: FR-13, NFR-5 (supporting), A-16, A-37,
// D-1.
func TestNginxDockerCapabilityAvailable(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-87 (WI 6.1)")

	// Setup: The shared fixture.
	// Steps:
	//   1. Run `nexus capability get --output json`.
	//   2. Read `dinspect('{{json .Mounts}}')`.
	// Expected:
	//   - nginx is `available`, with `initSystem: docker` and `service: nginx`.
	//   - The mounts show the `/srv/nginx -> /etc/nginx` bind.
	//   - On systemd, `journalctl -u nexusd` for the run has no `SIGSYS`, `seccomp` or `EPERM` line
	//     (A-37). The `ContainerStatPath` check ran under the sandbox: it appears in the debug log, or
	//     the case first breaks the binary, removing the exec bit with `docker exec nginx chmod -x`, and
	//     sees the binary reason.
}

// nginx-docker-runtime TC-88: Status matches docker inspect, and follows a stop made outside
// Nexus
// Owner WI 6.1. Type: integration (harness, live-state). Requirements: FR-7, FR-4.
func TestNginxDockerStatusReadback(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-88 (WI 6.1)")

	// Setup: The shared fixture.
	// Steps:
	//   1. Run `nexus nginx get --output json`.
	//   2. Run `docker stop nginx`, outside Nexus.
	//   3. Run `nexus nginx get --output json` again.
	//   4. Run `docker start nginx`.
	// Expected:
	//   - Step 1's `state`, `mainPid` and `since` equal `dinspect('{{.State.Status}} {{.State.Pid}}
	//     {{.State.StartedAt}}')`, with the time parsed. `version` equals the version parsed from
	//     `docker exec nginx nginx -v`.
	//   - Step 3 shows `stopped`, `mainPid` null, and `since` equal to `.State.FinishedAt`.
}

// nginx-docker-runtime TC-89: Start, stop and restart converge, read back through docker inspect
// Owner WI 6.1. Type: integration (harness). Requirements: FR-8, NFR-5 (item 2, supporting).
func TestNginxDockerLifecycleConverges(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-89 (WI 6.1)")

	// Setup: The shared fixture.
	// Steps:
	//   1. Run `nexus nginx stop --yes`.
	//   2. Run `nexus nginx start`.
	//   3. Run `nexus nginx restart`.
	// Expected:
	//   - After each step, `dinspect('{{.State.Status}} {{.State.Pid}}')` matches the result's `state`
	//     and `mainPid`.
	//   - Step 1 gives `exited` with Pid 0.
	//   - Steps 2 and 3 give `running`, and the Pid after step 3 differs from the Pid after step 2.
	//   - Step 2's `testOutput` is `""`. Step 3's contains real nginx's "syntax is ok".
	//   - The stop took no longer than `stopGrace` plus a slack constant.
}

// nginx-docker-runtime TC-90: The config test runs real nginx -t inside the real container
// Owner WI 6.1. Type: integration (harness). Requirements: FR-6, A-8.
func TestNginxDockerConfigTest(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-90 (WI 6.1)")

	// Setup: The shared fixture.
	// Steps:
	//   1. Run `nexus nginxconfig test` with a valid tree.
	//   2. Write `invalid.conf` with `cp` outside Nexus and run the test again.
	//   3. Remove it.
	// Expected:
	//   - Step 1 gives `valid: true`, and step 2 gives `valid: false` with real nginx's `[emerg]`
	//     line.
	//   - The operation log shows the exec argv `[/usr/sbin/nginx -t]` and user `0`.
	//   - `docker exec nginx ps` afterwards shows no leftover `nginx -t`.
}

// nginx-docker-runtime TC-91: A reload in the container is confirmed, with the master and workers
// read back from host /proc
// Owner WI 6.1. Type: integration (harness). Requirements: FR-9, ASM-1, ASM-3, A-7, A-35, NFR-5
// (item 3, supporting).
func TestNginxDockerReloadConfirmed(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-91 (WI 6.1)")

	// Setup: The shared fixture, plus a site from `site.conf.tmpl` with marker M1.
	// Steps:
	//   1. Record `P = dinspect('{{.State.Pid}}')`, the harness's `readlink /proc/P/exe`,
	//     `/proc/P/ns/pid`, `/proc/1/ns/pid`, and P's worker children: titles `nginx: worker process`,
	//     with PIDs from the harness's `/proc/*/stat` PPID field.
	//   2. Update the site to marker M2 through Nexus.
	//   3. Read everything again.
	// Expected:
	//   - The result verdict is `confirmed`, and its master PID equals P.
	//   - Afterwards the worker set is disjoint from the set before. `.State.Pid` is still P and
	//     `.State.StartedAt` is unchanged, so the container was not restarted.
	//   - `curlSite` returns M2.
	//   - The `readlink` value and both namespaces are written to the test log, and the case asserts
	//     the exe equals `/usr/sbin/nginx`. A different value fails the case and reopens WI 4.1 (A-7).
}

// nginx-docker-runtime TC-92: A bad enabled-site write is rolled back on a real container
// Owner WI 6.1. Type: integration (harness). Requirements: NFR-3, FR-10, NFR-5 (item 4,
// supporting).
func TestNginxDockerBadWriteRolledBack(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-92 (WI 6.1)")

	// Setup: An enabled site with marker M1. Take `sha256sum` of the site and the worker set.
	// Steps:
	//   1. `nexus nginxsite update` with content containing `INVALID`.
	// Expected:
	//   - The update fails `nginx-config-invalid`.
	//   - `sha256sum` of the site equals the earlier value, and `ls -ln` shows root:root 0644.
	//   - The worker set is unchanged (no HUP was sent), and `curlSite` returns M1.
}

// nginx-docker-runtime TC-93: whatIf on the official image returns a verdict and leaves nothing
// behind
// Owner WI 6.1. Type: integration (harness). Requirements: FR-11, A-3, A-4, A-27, A-28, A-41, A-48, NFR-5 (item 5, supporting) (D-13).
func TestNginxDockerWhatIf(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-93 (WI 6.1)")

	// Setup: Before the run, take `docker exec nginx cat /proc/1/mountinfo`, `docker exec nginx ls -la
	// /etc/nginx/conf.d`, the harness's `find /srv/nginx -type f -exec sha256sum {} +`,
	// `/proc/1/mountinfo` of the harness, `docker top nginx -eo pid,comm`, and the container's
	// `cgroup.procs` (from the cgroup path in the harness's `/proc/<State.Pid>/cgroup`).
	// Steps:
	//   1. `nexus nginxsite add --what-if` with a valid site.
	//   2. Repeat with an invalid site.
	//   3. Take all the readings again.
	// Expected:
	//   - Step 1 gives `valid: true`. On the official image this is only possible when nginx runs in
	//     the container's PID namespace, because `error.log` resolves through `/dev/stderr` to
	//     `/proc/self/fd/2` (A-3). It also confirms A-41 on the shipped binary: the image's `nginx -t`
	//     passes with the container's own `/proc`, the master's capability set, `no_new_privs`, the
	//     container's cgroup and AppArmor profile, and `shadowFilter`.
	//   - Step 2 gives `valid: false` with real nginx's `[emerg]` line naming the candidate.
	//   - The mountinfo, listing and hash readings are byte-identical to the readings from before.
	//   - No shadow process is left (A-48): `docker top nginx` lists the same master and worker PIDs as
	//     before and nothing else, the container's `cgroup.procs` holds the same PIDs as before, and no
	//     process in the harness's `/proc` has a cmdline containing `shadow-test`.
}

// nginx-docker-runtime TC-94: A disabled-site write is shadow-tested on the real image
// Owner WI 6.1. Type: integration (harness). Requirements: FR-11, NFR-5 (item 6, supporting).
func TestNginxDockerDisabledWrite(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-94 (WI 6.1)")

	// Setup: A disabled site.
	// Steps:
	//   1. Update it with valid content.
	//   2. Update it with invalid content.
	// Expected:
	//   - Step 1 succeeds, and the file's SHA equals that of the content sent.
	//   - Step 2 fails `nginx-config-invalid` with the file unchanged.
	//   - Neither step changes the worker set.
}

// nginx-docker-runtime TC-95: The shadow test resolves upstream names through Docker's embedded
// DNS
// Owner WI 6.1. Type: integration (harness). Requirements: FR-11 (OQ-3), A-29.
func TestNginxDockerShadowUsesContainerDNS(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-95 (WI 6.1)")

	// Setup: The shared fixture. First confirm that `getent hosts nexus-upstream` fails on the harness
	// itself, so the name resolves only inside `nexus-ngx-net`.
	// Steps:
	//   1. Run `whatIf` with `upstream.conf.tmpl` (`proxy_pass http://nexus-upstream:8080;`).
	//   2. Run `whatIf` with `proxy_pass http://nexus-nonexistent:8080;`.
	//   3. Run a live `nginxconfig test` with the step 1 site installed outside Nexus, then remove it.
	// Expected:
	//   - Step 1 gives `valid: true`.
	//   - Step 2 gives `valid: false` with `host not found in upstream`.
	//   - Step 3 agrees with step 1. The shadow test and the live exec test agree.
}

// nginx-docker-runtime TC-96: A stopped container refuses test, whatIf and changes, and start
// still works
// Owner WI 6.1. Type: integration (harness). Requirements: OQ-1, FR-8, FR-10, FR-11.
func TestNginxDockerStoppedRefusals(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-96 (WI 6.1)")

	// Setup: `docker stop nginx`, then take the hashes of `/srv/nginx`.
	// Steps:
	//   1. Run `nginxconfig test`.
	//   2. Run `nginxsite add --what-if`.
	//   3. Run `nginxsite start example.com` (enable).
	//   4. Run `nginxsite update` on an enabled site and on a disabled site.
	//   5. Run `nexus nginx start`.
	// Expected:
	//   - Steps 1 and 2 fail `nginx-not-running` with `state: stopped`.
	//   - Steps 3 and 4 fail `dependency-unavailable` with "start nginx first; nothing was changed".
	//   - The hashes are unchanged.
	//   - Step 5 succeeds, with `dinspect` showing `running`.
}

// nginx-docker-runtime TC-97: Host mode in the harness is unchanged after the docker suite
// Owner WI 6.1. Type: integration (harness, live-state). Requirements: NFR-1, CON-2.
func TestNginxDockerHostModeRestored(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-97 (WI 6.1)")

	// Setup: Runs last in the docker suite, after the cleanup that restores `runtime: host`.
	// Steps:
	//   1. Run `nexus nginx get`.
	//   2. Run `nexus capability get`.
	//   3. Run the existing host-mode nginx suite (`RUN='^TestNginx[^D]'`, the nginx-provider WI 7.1
	//     tests) in the same harness run, unedited.
	// Expected:
	//   - Steps 1 and 2 report `initSystem` systemd or openrc, the distribution nginx's service, and
	//     the distribution `includeDir`.
	//   - Step 3 passes with the same pass and skip counts as at the base SHA. The count recorded in
	//     `docs/verification/` at the base is the reference.
}

// nginx-docker-runtime TC-98: A crash-looping real container never reports a successful start
// Owner WI 6.1. Type: integration (harness). Requirements: FR-8, ASM-7, A-33.
func TestNginxDockerCrashLoopStart(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-98 (WI 6.1)")

	// Setup: Stop the container, then `docker update --restart unless-stopped nginx`. Install
	// `invalid.conf` outside Nexus. Cleanup restores policy `no` and the tree.
	// Steps:
	//   1. Run `nexus nginx start`.
	// Expected:
	//   - The result is not success: `outcome-unknown` or failed, with the container's last log lines
	//     containing `[emerg]`.
	//   - `dinspect('{{.RestartCount}}')` is at least 1, which proves that the crash loop happened.
}
