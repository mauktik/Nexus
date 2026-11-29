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

// nginx-docker-runtime TC-79: whatIf in docker mode runs nginx -t inside the container's namespaces
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, OQ-3.
func TestDockerShadowWhatIf(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-79 (WI 5.3)")

	// Setup:
	//   - A fake container whose `/usr/sbin/nginx` is fakenginx, with the sidecar `includeDir:
	//     /etc/nginx/conf.d` and `errorLogDir: /var/log/nginx`. Its `error.log` is the `/dev/stderr`
	//     symlink, so the minimal `/proc` is needed (A-3, D-12).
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

// nginx-docker-runtime TC-82: The shadow nginx's capabilities are the container master's bounding
// set intersected with shadowCapAllow, with no_new_privs
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, A-5 (D-7, D-12; review F16).
func TestDockerShadowCapabilities(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-82 (WI 5.3)")

	// Setup:
	//   - `allow` is a test-local literal typed from the architecture: `1<<unix.CAP_CHOWN |
	//     1<<unix.CAP_DAC_OVERRIDE | 1<<unix.CAP_FOWNER | 1<<unix.CAP_NET_BIND_SERVICE`. The test also
	//     asserts `shadowCapAllow == allow`, so a widened production constant fails the case instead of
	//     moving the expectation.
	//   - `want = initCapBnd & allow`. `initCapBnd` is the `CapBnd:` hex of the fake init's host
	//     `/proc/<init>/status`, read by the test after readiness.
	//   - One subtest per fake init option (WI 5.3), applied before readiness:
	//     - `extra-caps`: the init keeps its full root bounding set, so `CAP_SYS_ADMIN`,
	//       `CAP_SYS_PTRACE`, `CAP_MKNOD`, `CAP_SETUID` and `CAP_KILL` are present. This is a container
	//       run with `--privileged` or `--cap-add`, and `want` is all four allowed capabilities;
	//     - `docker-default`: the init narrows its bounding set to `proc-master.txt`'s `cap_bnd`, the
	//       real official-image master's set (real-shape source: WI 1.4);
	//     - `lacks-allowed`: the full set without `CAP_FOWNER` and `CAP_NET_BIND_SERVICE`, so `want` is
	//       `CAP_CHOWN|CAP_DAC_OVERRIDE`. An implementation that sets the bounding set to
	//       `shadowCapAllow` alone, ignoring the container's, fails here.
	//   - The fake container's `/usr/sbin/nginx` is a copy of the test binary. The test binary's
	//     `TestMain` recognizes `argv == [nginx, -t]` in a root holding `/.nexus-capprobe`. It then
	//     prints the `CapInh`, `CapPrm`, `CapEff`, `CapBnd`, `CapAmb` and `NoNewPrivs` lines of
	//     `/proc/self/status`, verbatim, to stdout, and exits 0.
	// Steps:
	//   1. Run `docker:add` with `whatIf` in each subtest.
	//   2. Parse the probe's lines.
	//   3. Negative control: in `extra-caps`, run the same check over the fake init's own
	//     `/proc/<init>/status` lines.
	// Expected:
	//   - In every subtest `CapBnd` equals `want`, and `CapPrm` and `CapEff` equal `want` too (uid 0's
	//     exec rule: WI 5.2 says "after the exec, uid 0's permitted set is that bounding set").
	//   - The `CAP_SYS_ADMIN`, `CAP_SYS_PTRACE`, `CAP_MKNOD`, `CAP_SETUID` and `CAP_KILL` bits are
	//     clear in `CapBnd`, `CapPrm` and `CapEff` in every subtest. They are checked bit by bit, with
	//     the capability names in the failure message.
	//   - `CapInh` and `CapAmb` are 0, and `NoNewPrivs` is 1.
	//   - The verdict is `valid: true`.
	//   - Step 3 fails the check, naming `CAP_SYS_ADMIN` and `CAP_SYS_PTRACE`. So the case fails
	//     against an implementation that passes the master's `capBnd` through unnarrowed (the design
	//     before D-12), or that keeps either capability.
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
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, CON-4 (F12, D-7, D-12).
func TestDockerShadowFdHygiene(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-117 (WI 5.3)")

	// Setup:
	//   - TC-82's fake container, whose `/usr/sbin/nginx` is a copy of the test binary. Its `TestMain`
	//     probe (TC-82) also lists `/proc/self/fd` when it runs as `[nginx, -t]` in a root holding
	//     `/.nexus-capprobe`, and prints one `fds:` line with the numbers in ascending order. The
	//     minimal `/proc` makes the list readable, because it binds the probe's own `/proc/<pid>`. The
	//     probe reads the list with `os.ReadDir`, and drops the fd that `ReadDir` itself opens, which
	//     it learns with `fstat` on the directory handle.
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

// nginx-docker-runtime TC-121: The shadow nginx sees a read-only /proc that holds only its own
// process, keeps no capability outside the allowlist, and Docker's
// masks outside /proc stay
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, CON-6, A-3, A-5, A-40, A-41 (review F16, D-12, D-7).
func TestDockerShadowConfinement(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-121 (WI 5.3)")

	// Setup:
	//   - TC-120's fake container with its D-12 options, whose `/usr/sbin/nginx` is a copy of the test
	//     binary. When the `TestMain` probe runs as `[nginx, -t]` in a root holding `/.nexus-capprobe`,
	//     it prints `probeConfinement()`'s lines (TC-120) and exits 0. The probe writes to no file that
	//     exists.
	//   - Subtest `extra-caps`: the fake init keeps `CAP_SYS_ADMIN`, `CAP_SYS_PTRACE`, `CAP_MKNOD` and
	//     `CAP_SETUID` (WI 5.3's posture: a container given extra capabilities).
	//   - Subtest `docker-default`: the fake init's bounding set is `proc-master.txt`'s `cap_bnd`
	//     (real-shape source: WI 1.4).
	// Steps:
	//   1. Run `docker:add` with `whatIf` in each subtest.
	//   2. Run `checkConfinement(probe lines, initCapBnd)`.
	// Expected:
	//   - `checkConfinement` reports nothing. In full, as WI 5.3's confinement bullet lists:
	//     - `proc_entries` is exactly the probe's PID, `self` and `thread-self`; `proc_self` is that
	//       PID; and `proc_thread_self` is `<pid>/task/<pid>`;
	//     - `core_pattern_wronly`, `sysrq_wronly` and `proc1_root` are `ENOENT`, and `proc_create` is
	//       `EROFS`;
	//     - `proc_dotdot_magic` is `TMPFS_MAGIC`: a `..` from the bind's root reaches the read-only
	//       tmpfs, not a procfs root (A-40);
	//     - `mount_proc` and `mknod` are `EPERM`;
	//     - `CapBnd` is `initCapBnd & allow`, `CapInh` and `CapAmb` are 0, and `NoNewPrivs` is 1;
	//     - `masked` is `TMPFS_MAGIC`, `ro`, with 0 entries.
	//   - The verdict is `valid: true`, so the error log opened through `/proc/self/fd/2` (A-3).
	//   - The fake container's `/proc/1/mountinfo` and the host's mount table are unchanged (as TC-81).
	//     The rootfs holds no `/tmp/nexus-probe-null`, and the include directory's tree hash is
	//     unchanged.
	//   - **Negative control.** TC-120 runs the same `checkConfinement` on a plain fresh procfs, on the
	//     mask replay and with `/masked` unmounted, and it reports each one. So this case fails against
	//     a shadow that lists host PIDs in `/proc` (P1 and P3), that re-applies Docker's masks instead
	//     (P1, P2 and P3), or that keeps `CAP_SYS_PTRACE` or `CAP_SYS_ADMIN` (P8, and P6 for
	//     `CAP_SYS_ADMIN`). The `extra-caps` subtest is the one where the container holds both, so a
	//     pass-through of `capBnd` shows there.
}

// nginx-docker-runtime TC-122: shadow.json's docker member carries exactly D-12's three fields, and
// a mask list is refused
// Owner WI 5.2. Type: unit. Requirements: FR-11 (review F16, D-12).
func TestShadowInputDockerKeySet(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-122 (WI 5.2)")

	// Setup: TC-84's valid docker `shadow.json`. Its `capBnd` is `proc-master.txt`'s `cap_bnd` parsed
	// as hex, and its `capLast` is the test host's `/proc/sys/kernel/cap_last_cap` (both
	// real-shape sources). Variants:
	//   - the valid one;
	//   - with `"maskedPaths": []` added to `docker`;
	//   - with `"readonlyPaths": ["/proc/sys"]` added to `docker`;
	//   - with `capBnd` as a JSON string.
	// Steps:
	//   1. Marshal a populated `dockerShadowInput`, and decode it into `map[string]any`.
	//   2. Read each variant with `readShadowInput`.
	// Expected:
	//   - Step 1's keys are exactly `containerIncludeDir`, `capBnd` and `capLast`. D-12 adds no mask
	//     list to `shadow.json`.
	//   - The valid one decodes, and `capBnd` equals the parsed `cap_bnd` value.
	//   - Each mask variant is refused by the strict decoder, and the error names the unknown field
	//     (`maskedPaths` or `readonlyPaths`). So a staging that adds the rejected mask replay back
	//     cannot be read without notice.
	//   - The string `capBnd` is refused, naming `capBnd`.
	//   - Host-mode `shadow.json` (no `docker` member) still decodes to exactly the base fields
	//     (TC-12).
}

// nginx-docker-runtime TC-ERR40: A container.includeDir reached through another process's /proc
// entry is refused before nginx runs
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, A-27, A-40 (review F16, D-12: "`container.includeDir` is opened after this step, so a path under `/proc` resolves in the read-only tmpfs and fails").
func TestDockerShadowIncludeDirThroughProc(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR40 (WI 5.3)")

	// Setup:
	//   - TC-121's fake container and probe, with the `extra-caps` option.
	//   - The docker settings' `container.includeDir` is `/proc/1/root` joined with the host
	//     `includeDir`'s absolute path. That is host init's view of the host directory. It is absolute
	//     and clean, so it passes TC-ERR3's rule. It is on the remote-edit deny-list (TC-4), so only
	//     the operator's file can set it.
	//   - The test calls `dockerShadow.Test` through `newDockerShadowTester(dir, in, out, d)` directly,
	//     so no preflight stands in front of the child's check.
	//   - Subtest `init`: the path above.
	//   - Subtest `other-pid`: the same path through `/proc/<the test process's host PID>/root`, a host
	//     process other than init.
	// Steps:
	//   1. Run `Test` with a valid candidate in each subtest.
	//   2. Negative control: on a fresh locked goroutine joined to the fake, with a plain fresh procfs
	//     mounted on `/proc` (TC-120 step 2), open the same path with
	//     `O_RDONLY|O_DIRECTORY|O_CLOEXEC`, and `fstat` it.
	// Expected:
	//   - The child's status is `error`, and the result is `dependency-unavailable` "the shadow test
	//     could not run:", naming the `container.includeDir` path and `ENOENT`. The error comes from
	//     step 4.4's open, because the minimal `/proc` has no `/proc/1` and no other process. It is
	//     neither a dev/ino mismatch nor an error from a later mount.
	//   - The probe printed nothing: no `Cap*`, `fds:` or `probeConfinement` line. Nothing was exec'd.
	//   - No tmpfs was mounted over the include directory. The fake container's `/proc/1/mountinfo` and
	//     the host's mount table are unchanged, no candidate file remains, and the include directory's
	//     tree hash is unchanged.
	//   - Step 2's open succeeds, and its `(st_dev, st_ino)` equals the host `includeDir`'s. So with a
	//     `/proc` that lists host PIDs, this path passes A-27's identity check, and the child gets past
	//     step 4.4. Such an implementation fails this case: it fails later with another errno, or not
	//     at all.
}
