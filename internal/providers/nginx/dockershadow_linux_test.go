// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// Stubs of planning/nginx-docker-runtime/test-cases.md TC-79, TC-80, TC-81, TC-82, TC-83, TC-84,
// TC-117, TC-121, TC-122, TC-ERR33, TC-ERR34, TC-ERR35, TC-ERR36, TC-ERR38, TC-ERR39, TC-ERR40.
// Owner work items: 5.2, 5.3. Each test's body comment is the case's
// Setup, Steps and Expected; the owning developer writes the
// test from it once the symbols it names exist and deletes the t.Skip
// line. An un-skipped passing test is the GREEN signal (test-strategy.md,
// RED Stub Style).

package nginx

import "testing"

// nginx-docker-runtime TC-79: whatIf in docker mode runs nginx -t inside the container's
// namespaces
// Owner WI 5.3 (with 5.2, atomic). Type: integration (T0-root). Requirements: FR-11, OQ-3.
func TestDockerShadowWhatIf(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-79 (WI 5.3)")

	// Setup:
	//   - A fake container whose `/usr/sbin/nginx` is fakenginx, with the sidecar `includeDir:
	//     /etc/nginx/conf.d` and `errorLogDir: /var/log/nginx`. Its `error.log` is the `/dev/stderr`
	//     symlink, so the fresh procfs is needed.
	//   - A fake Engine whose inspect reports the fake init's host PID as `State.Pid`, with a stable
	//     `StartedAt`.
	//   - The host `includeDir` holds one valid site.
	// Steps:
	//   1. Run `docker:add` with `whatIf` and a valid candidate.
	//   2. Run it again with a candidate containing `INVALID`.
	// Expected:
	//   - Step 1 gives `valid: true`. Step 2 gives `valid: false`, and the output names the candidate
	//     under its enabled name in `/etc/nginx/conf.d`.
	//   - fakenginx's call log, written inside the fake root and read from the host through
	//     `/proc/<init>/root`, shows it ran with the container's `/etc/nginx/conf.d`, the container's
	//     hostname and `/.nexus-marker` visible.
	//   - Its `includedFiles` list the copy plus the candidate.
	//   - No live exec was made: the fake Engine has no `ExecCreate`.
}

// nginx-docker-runtime TC-80: A write to a disabled site is shadow-tested, then written
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, FR-10.
func TestDockerShadowDisabledWrite(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-80 (WI 5.3)")

	// Setup: TC-79's setup, with a disabled site holding content A.
	// Steps:
	//   1. Run `docker:update` to content B.
	// Expected:
	//   - The shadow verdict is valid, and the host file is then B as `.disabled`, root:root 0644.
	//   - No HUP was sent, and no `ExecCreate` was made.
	//   - The result reports `reloaded: false`.
}

// nginx-docker-runtime TC-81: The candidate is never visible to the host or the container, and
// nothing is left in the container
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11 (step 4), NFR-5 (supporting).
func TestDockerShadowInvisible(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-81 (WI 5.3)")

	// Setup:
	//   - TC-79's setup, with fakenginx's `blockFifo` control holding `-t` mid-test.
	//   - Before the run, take a walk of the fake rootfs (path, mode, size and SHA-256 for every file,
	//     excluding `/proc`), the fake init's `/proc/<init>/mountinfo`, and `treeHashes(includeDir)`.
	// Steps:
	//   1. While `-t` is blocked, list the host `includeDir`, and list `/etc/nginx/conf.d` from a
	//     separate process joined to the fake's mount namespace.
	//   2. Release the FIFO.
	//   3. Take all three readings again.
	// Expected:
	//   - In step 1, neither listing contains the candidate.
	//   - In step 3, all three readings are byte-identical to the readings from before the run.
	//   - No file or directory exists under the fake rootfs that was not there before.
}

// nginx-docker-runtime TC-82: The shadow nginx runs with the container master's capability
// bounding set and no_new_privs
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, A-5 (D-7).
func TestDockerShadowCapabilities(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-82 (WI 5.3)")

	// Setup:
	//   - A fake container whose init drops `CAP_SYS_MODULE` and `CAP_SYS_BOOT` from its bounding set
	//     before it signals readiness.
	//   - Its `/usr/sbin/nginx` is a copy of the test binary. The test binary's `TestMain` (added by
	//     this WI) recognizes `argv == [nginx, -t]` in a root holding `/.nexus-capprobe`. It then prints
	//     the `CapBnd`, `CapInh`, `CapAmb` and `NoNewPrivs` lines of `/proc/self/status` to stdout and
	//     exits 0.
	// Steps:
	//   1. Run `docker:add` with `whatIf`.
	//   2. Read the output.
	// Expected:
	//   - `CapBnd` equals the fake init's `CapBnd` as read from the host `/proc/<init>/status`.
	//   - `CapInh` and `CapAmb` are 0, and `NoNewPrivs` is 1.
}

// nginx-docker-runtime TC-83: Fifty consecutive docker shadow tests all succeed through the real
// child
// Owner WI 5.3. Type: integration (T0-root). Requirements: CON-6.
func TestDockerShadowRepeated(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-83 (WI 5.3)")

	// Setup: TC-79's setup.
	// Steps:
	//   1. Run 50 `whatIf` runs back to back.
	// Expected:
	//   - All 50 succeed and report `valid: true`.
	//   - The fake's mount table is unchanged at the end, and no fakenginx process is left.
}

// nginx-docker-runtime TC-84: readShadowInput validates the docker member
// Owner WI 5.2 (atomic with 5.3). Type: unit. Requirements: FR-11.
func TestReadShadowInputDocker(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-84 (WI 5.2)")

	// Setup: `shadow.json` variants:
	//   - valid;
	//   - `containerIncludeDir` relative;
	//   - `containerIncludeDir` `/etc/nginx/../x`;
	//   - `capLast` -1 and 64;
	//   - `includeDir` relative;
	//   - no `docker` member.
	// Steps:
	//   1. Read each variant.
	// Expected:
	//   - The valid one decodes.
	//   - Each invalid one is refused, naming the field.
	//   - With no `docker` member, the host path is selected and the host fields decode exactly as at
	//     the base.
}

// nginx-docker-runtime TC-ERR33: A container include directory that is not the host includeDir is
// refused
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, ASM-2, A-27.
func TestDockerShadowIncludeDirMismatch(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR33 (WI 5.3)")

	// Setup: A fake container whose `/etc/nginx/conf.d` is a plain directory in the rootfs, not the
	// bind of the host `includeDir`.
	// Steps:
	//   1. Run a `whatIf`.
	// Expected:
	//   - `dependency-unavailable` with "the shadow test could not run:", naming both paths and saying
	//     they are not the same directory. Nothing is changed.
	//   - No tmpfs was mounted: the child's status is an `error` line before any mount.
}

// nginx-docker-runtime TC-ERR34: An include directory larger than 64 MiB is too large to shadow
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11.
func TestDockerShadowTooLarge(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR34 (WI 5.3)")

	// Setup: The host `includeDir`'s top level holds 64 MiB + 1 byte, as a sparse-free file written by
	// the test.
	// Steps:
	//   1. Run a `whatIf`.
	// Expected: The result is the host-mode too-large outcome (`errTooLarge` slug and text,
	// byte-identical to host mode's for the same tree), and nothing is changed.
}

// nginx-docker-runtime TC-ERR35: A container that restarts while the shadow is being prepared is
// refused
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, ASM-4 (D-4), A-6.
func TestDockerShadowRestartSandwich(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR35 (WI 5.3)")

	// Setup: The fake Engine's second inspect of the sandwich reports a different `StartedAt` (subtest
	// A) or Pid (subtest B).
	// Steps:
	//   1. Run a `whatIf` in each subtest.
	// Expected:
	//   - Both are `dependency-unavailable` with "container nginx restarted while the shadow test was
	//     being prepared; nothing was tested".
	//   - The shadow child is never started: no `shadow-test` process, and the stage directory is
	//     cleaned.
	//   - The namespace fds are closed: `/proc/self/fd` is back to its count before the run.
}

// nginx-docker-runtime TC-ERR36: A hung shadow nginx is killed at testTimeout and leaves nothing
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, NFR-2.
func TestDockerShadowTimeout(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR36 (WI 5.3)")

	// Setup: The candidate contains fakenginx's `HANG` token. `testTimeout` is 1 s.
	// Steps:
	//   1. Run a `whatIf`.
	// Expected:
	//   - `dependency-unavailable` within `1s + boundSlack`.
	//   - The process group is killed: `fakeProcesses` is 0.
	//   - The fake container's mount table is unchanged.
}

// nginx-docker-runtime TC-ERR38: A failing step in the shadow child is reported as could-not-run,
// with root named on EPERM
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, CON-6.
func TestDockerShadowChildFailures(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR38 (WI 5.3)")

	// Setup: Each subtest breaks one step:
	//   - fd 3 is not a FIFO;
	//   - the `mnt` fd belongs to a container that has exited;
	//   - `container.includeDir` is missing in the rootfs;
	//   - the child runs with `CAP_SYS_ADMIN` dropped from its bounding set by a wrapper, so it gets
	//     `EPERM`.
	// Steps:
	//   1. Run a `whatIf` in each subtest.
	// Expected:
	//   - Each is `dependency-unavailable`, "the shadow test could not run: <step detail>", with
	//     nothing changed.
	//   - The `EPERM` case names root with `CAP_SYS_ADMIN`.
}

// nginx-docker-runtime TC-ERR39: A container replaced before the shadow is refused with nothing
// changed
// Owner WI 5.3. Type: integration. Requirements: FR-5, FR-11.
func TestDockerShadowReplaced(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR39 (WI 5.3)")

	// Setup: The fake calls `replace()` after the pin, before the sandwich.
	// Steps:
	//   1. Run a `whatIf`.
	// Expected:
	//   - `dependency-unavailable` with both IDs, and nothing changed.
	//   - No `/proc/<pid>/ns/*` was opened.
}

// nginx-docker-runtime TC-117: No file descriptor above 2 reaches the image's nginx in the docker
// shadow
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, CON-4 (F12, D-7).
func TestDockerShadowFdHygiene(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-117 (WI 5.3)")

	// Setup:
	//   - TC-82's fake container, whose `/usr/sbin/nginx` is a copy of the test binary. Its `TestMain`
	//     probe (TC-82) also lists `/proc/self/fd` when it runs as `[nginx, -t]` in a root holding
	//     `/.nexus-capprobe`, and prints one `fds:` line with the numbers in ascending order. The fresh
	//     procfs makes the list readable. The probe reads the list with `os.ReadDir`, and drops the fd
	//     that `ReadDir` itself opens, which it learns with `fstat` on the directory handle.
	//   - The helper is run with extra fds of its own open without `O_CLOEXEC` (a host directory and a
	//     pipe), opened with `syscall.Open` in the test, so a leak would show.
	// Steps:
	//   1. Run `docker:add` with `whatIf`.
	//   2. Read the probe's `fds:` line.
	// Expected:
	//   - The line is exactly `fds: 0 1 2`.
	//   - The verdict is `valid: true`, so the status `exec` line was written before the exec, and the
	//     helper saw EOF on fd 3.
	//   - The fake container's `/proc/1/mountinfo` is unchanged (as TC-81).
	//   The architecture says the fakenginx that the shadow runs records `/proc/self/fd`. fakenginx has
	//   no such record and no WI modifies `testdata/fakenginx`, so this case uses the TC-82 probe
	//   instead (open item N-7).
}

// nginx-docker-runtime TC-121: The shadow nginx's /proc carries the container's masked and
// read-only paths, and host init's root is not reachable
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, CON-6, A-5 (review F16, D-12, D-7).
func TestDockerShadowProcMasks(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-121 (WI 5.3)")

	// Setup:
	//   - TC-82's fake container, with TC-120's mask step, whose `/usr/sbin/nginx` is a copy of the
	//     test binary. Its init sets its bounding set to `proc-master.txt`'s `cap_bnd` (the real
	//     official-image master's set: Docker's default capabilities, without `CAP_SYS_PTRACE` or
	//     `CAP_SYS_ADMIN`) instead of TC-82's two drops. The fake Engine answers the sandwich's
	//     inspects with the captured running-container fixture, so the helper stages its
	//     `HostConfig.MaskedPaths` and `HostConfig.ReadonlyPaths` into `shadow.json`'s `docker` member.
	//   - The test writes the lists it expects into `/.nexus-capprobe` in the fake rootfs (JSON). When
	//     the `TestMain` probe (TC-82) runs as `[nginx, -t]`, it also prints, from the shadow's own
	//     `/proc`: one `ro <path> <errno or ok>` line per read-only path (an open-only `O_WRONLY` open,
	//     closed at once), one `mask <path> devnull|tmpfs-ro-empty|ENOENT|other` line per masked path,
	//     one `core_pattern <errno or ok>` line, and one `proc1root <errno or ok>` line for
	//     `readlink("/proc/1/root")`.
	//   - Subtest `default`: the fixture as captured.
	//   - Subtest `from-inspect`: the fake Engine's inspect, and the fake init, carry the fixture's
	//     lists with `/proc/version` appended to `MaskedPaths` and `/proc/cpuinfo` appended to
	//     `ReadonlyPaths`. A shadow with a hard-coded copy of Docker's defaults fails this subtest.
	//   - Subtest `ptrace-kept`: as `default`, but the fake init keeps `CAP_SYS_PTRACE` in its bounding
	//     set (a container run with `--cap-add SYS_PTRACE`). It records the posture, and it is not a
	//     pass condition for the masks (open item N-13).
	// Steps:
	//   1. Run `docker:add` with `whatIf` in each subtest.
	//   2. Read the probe's lines.
	// Expected:
	//   - Every `ro` line is `EROFS`, or `ENOENT` for a path the fake container's own view (TC-120 step
	//     1) also lacks.
	//   - Every `mask` line is `devnull` for a file or `tmpfs-ro-empty` for a directory, or `ENOENT`
	//     for a path the fake's own view also lacks. In `from-inspect`, `mask /proc/version devnull`
	//     and `ro /proc/cpuinfo EROFS` are present.
	//   - `core_pattern` is `EROFS`.
	//   - In `default` and `from-inspect`, `proc1root` is `EACCES`. The shadow's procfs is the host PID
	//     namespace's, so `/proc/1` is host init. The narrowed bounding set (A-5) lacks
	//     `CAP_SYS_PTRACE` and is a strict subset of host init's, which fails the ptrace access check.
	//     This is the one protection A-5 gives here, and it is asserted, not assumed.
	//   - In `ptrace-kept`, `proc1root` is `ok` and the `ro` and `mask` lines are as in `default`. The
	//     test asserts this exact result, so a change in the posture (for example a minimal `/proc`,
	//     which would make it `ENOENT`) fails the case and is noticed. It is the residual risk N-13
	//     reports, not a goal.
	//   - The verdict is `valid: true`, so every mask was applied before the exec.
	//   - The fake container's `/proc/1/mountinfo` and the host's mount table are unchanged (as TC-81):
	//     the masks exist only in the child's private copy.
}

// nginx-docker-runtime TC-122: readShadowInput requires and validates the docker member's mask
// lists
// Owner WI 5.2. Type: unit. Requirements: FR-11 (review F16, D-12).
func TestReadShadowInputDockerMasks(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-122 (WI 5.2)")

	// Setup: TC-84's valid `shadow.json`, with `docker.maskedPaths` and `docker.readonlyPaths` from the
	// captured inspect fixture. Variants:
	//   - both lists `[]` (the shape of a privileged container's inspect);
	//   - `maskedPaths` absent, and separately `readonlyPaths` absent;
	//   - `null` for either;
	//   - an entry `proc/kcore` (relative), `/proc/../etc/shadow` (not clean), `""`, and one with a NUL
	//     byte.
	// Steps:
	//   1. Read each variant.
	// Expected:
	//   - The fixture-shaped one decodes, with both lists equal to the fixture's, in order.
	//   - `[]` decodes as an empty list: the shadow then applies nothing, which is what the container
	//     itself has.
	//   - An absent or `null` list is refused, naming the field. Absence never means "no masks" (fail
	//     closed).
	//   - Each bad entry is refused, naming the field and the index.
	//   - Host-mode `shadow.json` (no `docker` member) still decodes to exactly the base fields
	//     (TC-12).
}

// nginx-docker-runtime TC-ERR40: A mask that cannot be applied stops the shadow before nginx runs
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11 (review F16, D-12: "Any failure is status `error`, and nothing is exec'd").
func TestDockerShadowMaskFailure(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR40 (WI 5.3)")

	// Setup: TC-121's fake container and probe. The fake Engine's inspect, and so the staged
	// `shadow.json`, carry the fixture's lists plus one entry that passes TC-122's validation but
	// cannot be applied: a path through a regular file, which fails with `ENOTDIR` and is not "absent".
	//   - Subtest `readonly`: `/proc/version/x` appended to `ReadonlyPaths`.
	//   - Subtest `masked`: `/proc/version/x` appended to `MaskedPaths`.
	// Steps:
	//   1. Run `docker:add` with `whatIf` in each subtest.
	// Expected:
	//   - The shadow's status is `error`, and the result is "could not run" naming `/proc/version/x`
	//     and `ENOTDIR` (as TC-ERR38's could-not-run form).
	//   - The probe printed nothing: no `Cap*`, `fds:`, `ro` or `mask` line. Nothing was exec'd.
	//   - No candidate file remains in the include directory, the fake container's `/proc/1/mountinfo`
	//     is unchanged, and the host's mount table is unchanged.
	//   - No site was written (`whatIf`), and the include directory's tree hash is unchanged.
}
