// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// Stubs of planning/nginx-docker-runtime/test-cases.md TC-79, TC-80, TC-81, TC-82, TC-83, TC-84,
// TC-117, TC-121, TC-122, TC-128, TC-129,
// TC-130, TC-131, TC-ERR33, TC-ERR34,
// TC-ERR35, TC-ERR36, TC-ERR38, TC-ERR39,
// TC-ERR40, TC-ERR41, TC-ERR42.
// Owner work items: 5.2, 5.3. Each test's body comment is the case's
// Setup, Steps and Expected; the owning developer writes the
// test from it once the symbols it names exist and deletes the t.Skip
// line. An un-skipped passing test is the GREEN signal (test-strategy.md,
// RED Stub Style).

package nginx

import "testing"

// nginx-docker-runtime TC-79: whatIf in docker mode runs nginx -t inside the container's namespaces
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, OQ-3 (revised), A-3 (D-13).
func TestDockerShadowWhatIf(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-79 (WI 5.3)")

	// Setup:
	//   - A fake container whose `/usr/sbin/nginx` is fakenginx, with the sidecar `includeDir:
	//     /etc/nginx/conf.d` and `errorLogDir: /var/log/nginx`. Its `error.log` is the `/dev/stderr`
	//     symlink, which resolves through `/proc/self/fd/2`. So nginx opens it only when it is forked
	//     into the fake's PID namespace and sees the fake's own `/proc` (A-3, D-13). No setup procfs
	//     and no minimal `/proc` is involved in that open.
	//   - The fake init's D-13 options: its own cgroup with `device-deny`, Docker's masks on its
	//     `/proc`, and `docker-default` capabilities (WI 5.3).
	//   - A fake Engine whose inspect reports the fake init's host PID as `State.Pid`, with a stable
	//     `StartedAt`, `AppArmorProfile` empty (the harnesses may lack AppArmor) and `ProcessLabel`
	//     empty.
	//   - The host `includeDir` holds one valid site.
	// Steps:
	//   1. Run `docker:add` with `whatIf` and a valid candidate.
	//   2. Run it again with a candidate containing `INVALID`.
	// Expected:
	//   - Step 1 gives `valid: true`. Step 2 gives `valid: false`, and the output names the candidate
	//     under its enabled name in `/etc/nginx/conf.d`.
	//   - fakenginx's call log, written inside the fake root and read from the host through
	//     `/proc/<init>/root`, shows it ran with the container's `/etc/nginx/conf.d`, the container's
	//     hostname and `/.nexus-marker` visible, and its PID in the fake's PID namespace (the log's
	//     `pid` is not 1 and is below the fake's `pid_max`; the host never sees that number for it).
	//   - Its `includedFiles` list the copy plus the candidate.
	//   - No live exec was made: the fake Engine has no `ExecCreate`.
	//   - **Negative control.** TC-120's `exec-no-fork` control, the D-12-era posture of exec'ing on
	//     the joined thread, cannot open the error log (P9). So this case fails against an
	//     implementation that does not fork into the PID namespace: every candidate would test invalid.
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

// nginx-docker-runtime TC-81: The candidate never appears in the host includeDir or in the
// container's own mount namespace or rootfs, and nothing is left in the
// container
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11 (step 4), NFR-5 (supporting) (D-13, A-42 item 6).
func TestDockerShadowInvisible(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-81 (WI 5.3)")

	// Setup:
	//   - TC-79's setup, with fakenginx's `blockFifo` control holding `-t` mid-test.
	//   - Before the run, take a walk of the fake rootfs (path, mode, size and SHA-256 for every file,
	//     excluding `/proc`), the fake init's `/proc/<init>/mountinfo`, and `treeHashes(includeDir)`.
	// Steps:
	//   1. While `-t` is blocked, list the host `includeDir`, and list `/etc/nginx/conf.d` from a
	//     separate process joined to the fake's own mount namespace (not the shadow's private copy).
	//     Read the fake init's `/proc/<init>/mountinfo` too.
	//   2. Release the FIFO.
	//   3. Take all three readings again.
	// Expected:
	//   - In step 1, neither listing contains the candidate, and the fake init's mountinfo shows no
	//     tmpfs over `/etc/nginx/conf.d`: the shadow's mounts live only in its private copy.
	//   - In step 3, all three readings are byte-identical to the readings from before the run.
	//   - No file or directory exists under the fake rootfs that was not there before.
	//   - Not asserted: while `-t` is blocked, the shadow nginx is a process of the fake's PID
	//     namespace, so the fake's root processes could see the candidate through its
	//     `/proc/<pid>/root`. That is the visibility trade-off D-13 records as A-42 item 6, which the
	//     user accepts at the D-13 checkpoint, the same as for `docker exec nginx -t`. The case does
	//     not assert against it.
}

// nginx-docker-runtime TC-82: The shadow nginx holds exactly the container master's capability
// bounding set, with no_new_privs
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, A-5 (D-7, D-13; review F27).
func TestDockerShadowCapabilities(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-82 (WI 5.3)")

	// Setup:
	//   - `initCapBnd` is the `CapBnd:` hex of the fake init's host `/proc/<init>/status`, read by the
	//     test after readiness. It is the only expected value: there is no allowlist (D-12's
	//     `shadowCapAllow` is gone).
	//   - One subtest per fake init capability option (WI 5.3), applied before readiness:
	//     - `extra-caps`: the init keeps its full root bounding set, so `CAP_SYS_ADMIN`,
	//       `CAP_SYS_PTRACE`, `CAP_MKNOD`, `CAP_SETUID` and `CAP_KILL` are present. This is a container
	//       run with `--privileged` or `--cap-add`, and the shadow keeps them, as `docker exec` would;
	//     - `docker-default`: the init narrows its bounding set to `proc-master.txt`'s `cap_bnd`, the
	//       real official-image master's set (real-shape source: WI 1.4);
	//     - `narrow`: the full set without `CAP_FOWNER` and `CAP_NET_BIND_SERVICE`. An implementation
	//       that uses a fixed list, D-12's allowlist included, fails here or in `extra-caps`.
	//   - The fake container's `/usr/sbin/nginx` is a copy of the test binary. The test binary's
	//     `TestMain` recognizes `argv == [nginx, -t]` in a root holding `/.nexus-capprobe`. It then
	//     prints the `CapInh`, `CapPrm`, `CapEff`, `CapBnd`, `CapAmb`, `NoNewPrivs` and `Seccomp` lines
	//     of `/proc/self/status`, verbatim, to stdout, and exits 0. It can read them because it is in
	//     the fake's PID namespace, under the fake's own `/proc`.
	// Steps:
	//   1. Run `docker:add` with `whatIf` in each subtest.
	//   2. Parse the probe's lines.
	//   3. Negative control: under `narrow`, run the same check over the lines of TC-120's `no-narrow`
	//     control (a fork without `narrowCredentials`).
	// Expected:
	//   - In every subtest `CapBnd`, `CapPrm` and `CapEff` each equal `initCapBnd` (uid 0's exec rule,
	//     A-5: after the exec, permitted and effective equal the bounding set). They are compared bit
	//     by bit, with the capability names of any difference in the failure message.
	//   - In `docker-default` and `narrow`, no bit outside `initCapBnd` is set: the shadow never holds
	//     a capability the container lacks. In `extra-caps` the five capabilities above are present.
	//   - `CapInh` and `CapAmb` are 0, `NoNewPrivs` is 1, and `Seccomp` is 2.
	//   - The verdict is `valid: true`.
	//   - Step 3 fails the check, naming `CAP_FOWNER` and `CAP_NET_BIND_SERVICE`. So the case fails
	//     against an implementation that skips the narrowing (the shadow would hold the child's full
	//     root set). The `extra-caps` subtest fails against D-12's allowlist, which would drop
	//     `CAP_SYS_ADMIN`.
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
// Owner WI 5.2. Type: unit. Requirements: FR-11 (D-13).
func TestReadShadowInputDocker(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-84 (WI 5.2)")

	// Setup:
	//   - The valid `shadow.json` has `containerIncludeDir` `/etc/nginx/conf.d`, `capBnd` from
	//     `proc-master.txt`'s `cap_bnd`, `capLast` from the test host's
	//     `/proc/sys/kernel/cap_last_cap`, `cgroups` from `proc-master.txt`'s `cgroup` split on `;`
	//     (real-shape sources), and `appArmor` `docker-default`.
	//   - Variants, one field changed each:
	//     - `containerIncludeDir` relative, and `/etc/nginx/../x`;
	//     - `capLast` -1 and 64 (refused), 0 and 63 (accepted);
	//     - `includeDir` relative;
	//     - `cgroups` empty, and 17 lines (refused); 1 line and 16 lines (accepted);
	//     - a `cgroups` line `0::relative`, `0::/a/../b`, `0:/x` (two fields), and one holding a NUL
	//       (refused);
	//     - `appArmor` `unconfined`, 256 bytes, one holding a newline, and one holding a NUL (refused);
	//       `""` and 255 bytes (accepted);
	//     - no `docker` member.
	//   - The fd-count rows run `readShadowInput` in a re-exec of the test binary (`TestMain` entry
	//     `NEXUS_READ_SHADOW_INPUT=<path>`), started with `ExtraFiles` so that fds 9 onward are as the
	//     row says, with a two-line `cgroups`:
	//     - fds 9 and 10 are directories (accepted);
	//     - fd 10 is not open (refused, naming fd 10);
	//     - fd 10 is a regular file (refused, naming fd 10 and "not a directory").
	// Steps:
	//   1. Read each variant.
	// Expected:
	//   - The valid one decodes, with every field equal to its source.
	//   - Each refused variant is refused, naming the field, the line or the fd. Each accepted boundary
	//     decodes.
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
// refused, and every namespace and cgroup fd is closed
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, ASM-4 (D-4), A-6 (D-13).
func TestDockerShadowRestartSandwich(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR35 (WI 5.3)")

	// Setup: The fake Engine's second inspect of the sandwich reports a different `StartedAt` (subtest
	// A) or Pid (subtest B). The fake container has its own cgroup (WI 5.3), so the sandwich
	// opens at least one cgroup directory as well as the five namespace files.
	// Steps:
	//   1. Run a `whatIf` in each subtest.
	//   2. Before and after, list the test process's `/proc/self/fd` with each target (`readlink`).
	// Expected:
	//   - Both are `dependency-unavailable` with "container nginx restarted while the shadow test was
	//     being prepared; nothing was tested".
	//   - The shadow child is never started: no `shadow-test` process, and the stage directory is
	//     cleaned.
	//   - Every file the sandwich opened is closed: the fd count is back to its count before the run,
	//     and no fd target is a namespace link (`mnt:[…]`, `net:[…]`, `uts:[…]`, `ipc:[…]`, `pid:[…]`)
	//     or the fake's cgroup directory.
}

// nginx-docker-runtime TC-ERR36: A hung shadow nginx is killed at testTimeout and leaves nothing in
// the container's PID namespace or cgroup
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, NFR-2 (D-13, A-48).
func TestDockerShadowTimeout(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR36 (WI 5.3)")

	// Setup: The candidate contains fakenginx's `HANG` token. `testTimeout` is 1 s. The fake container
	// has its own cgroup (WI 5.3).
	// Steps:
	//   1. Run a `whatIf`.
	//   2. Afterwards, list from the host every process whose `ns/pid` equals the fake init's, and read
	//     the fake cgroup's `cgroup.procs`.
	// Expected:
	//   - `dependency-unavailable` within `1s + boundSlack`.
	//   - The process group is killed: `fakeProcesses` is 0, the fake's PID namespace holds only its
	//     init, and the fake's `cgroup.procs` holds only the init's PID. The shadow child (which
	//     entered the cgroup) and the forked nginx (born in the fake's PID namespace) are both gone,
	//     killed through their shared process group (A-48).
	//   - The fake container's mount table is unchanged.
	//   - The case fails against a kill of the child's PID alone: the forked nginx would stay in the
	//     fake's PID namespace, blocked.
}

// nginx-docker-runtime TC-ERR38: A failing step in the shadow child is reported as could-not-run,
// naming the step, with nothing forked
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, CON-6 (D-13).
func TestDockerShadowChildFailures(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR38 (WI 5.3)")

	// Setup: Each subtest breaks one step, with no production seam beyond `containerCgroups`'s
	// test-only file-reading seam (WI 5.3):
	//   - fd 3 is not a FIFO;
	//   - the `mnt` fd belongs to a container that has exited;
	//   - `container.includeDir` is missing in the rootfs;
	//   - the child runs with `CAP_SYS_ADMIN` dropped from its bounding set by a wrapper, so it gets
	//     `EPERM`;
	//   - **AppArmor:** `appArmor` is `nexus-not-loaded-<random>`, a profile no host has loaded;
	//   - **setup procfs:** the fake option `proc-tmpfs`, where the init mounts a tmpfs on `/proc`
	//     instead of a procfs, so `setupProc`'s `PROC_SUPER_MAGIC` check fails;
	//   - **cgroup entry:** the seam maps the fake's cgroup line to a plain temp directory, so
	//     `openat(fd, "cgroup.procs")` fails with `ENOENT`;
	//   - **cgroup check:** the seam keeps the fake's real cgroup directory but reports its line as
	//     `0::/nexus-other`, so the `/proc/self/cgroup` check after the entry fails;
	//   - **fork:** the fake's `/usr/sbin/nginx` is removed after the helper's checks, so `ForkExec`
	//     fails with `ENOENT`.
	// Steps:
	//   1. Run a `whatIf` in each subtest.
	// Expected:
	//   - Each is `dependency-unavailable`, "the shadow test could not run: <step detail>", with
	//     nothing changed and nothing forked: no process ever appears in the fake's PID namespace
	//     besides its init (fakenginx's call log is absent).
	//   - The `EPERM` case names root with `CAP_SYS_ADMIN`.
	//   - The AppArmor case names the profile and the AppArmor exec attribute. On a host with AppArmor
	//     the errno is `ENOENT`, and the text names the profile as not loaded (A-46).
	//   - The setup procfs case says `/proc` is not a procfs.
	//   - The cgroup cases name the line, for example "entering container nginx's cgroup (0::/…): …".
	//   - The fork case says "the nginx binary /usr/sbin/nginx cannot be run: no such file or
	//     directory".
	//   - Not covered here, and why: a failure of `dropSetupProc`'s `st_dev` check and of the filter
	//     load need a production seam to inject. The first is covered by TC-125's parity with the spike
	//     and by `confine.txt`'s `setup_detach` (TC-S5); the second by TC-126's step 5 (`EACCES`
	//     without `no_new_privs`). A fork `EAGAIN` at the container's pids limit is not injected at
	//     T0-root, because the limit also stops the Go runtime from making threads; its text is in the
	//     Error Handling table only (open item N-16).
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
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, CON-4 (F12, D-7, D-13).
func TestDockerShadowFdHygiene(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-117 (WI 5.3)")

	// Setup:
	//   - TC-82's fake container, whose `/usr/sbin/nginx` is a copy of the test binary. Its `TestMain`
	//     probe (TC-82) also lists `/proc/self/fd` when it runs as `[nginx, -t]` in a root holding
	//     `/.nexus-capprobe`, and prints one `fds:` line with the numbers in ascending order. The list
	//     is readable through the fake container's own `/proc`, because the probe was forked into the
	//     fake's PID namespace (D-13): no setup procfs is involved, since the child detached it before
	//     the fork. The probe reads the list with `os.ReadDir`, and drops the fd that `ReadDir` itself
	//     opens, which it learns with `fstat` on the directory handle.
	//   - The helper is run with extra fds of its own open without `O_CLOEXEC` (a host directory and a
	//     pipe), opened with `syscall.Open` in the test, so a leak would show. The shadow child also
	//     holds the namespace fds 4 to 8 and the cgroup directory fds from 9 until the steps that close
	//     them.
	// Steps:
	//   1. Run `docker:add` with `whatIf`.
	//   2. Read the probe's `fds:` line.
	// Expected:
	//   - The line is exactly `fds: 0 1 2`.
	//   - The verdict is `valid: true`, so the status `exec` line was written after the fork, and the
	//     helper saw EOF on fd 3 when the child exited.
	//   - The fake container's `/proc/1/mountinfo` is unchanged (as TC-81).
	//   - **Negative control.** A fork from TC-120's control harness with `Files: [0, 1, 2, 3]` and no
	//     `close_range` reports `fds: 0 1 2 3` and more, and the check rejects it, naming the extra
	//     fds.
	//   The architecture says the fakenginx that the shadow runs records `/proc/self/fd`. fakenginx has
	//   no such record and no WI modifies `testdata/fakenginx`, so this case uses the TC-82 probe
	//   instead (open item N-7).
}

// nginx-docker-runtime TC-121: The shadow nginx is confined as docker exec is: P1 to P9 hold in
// every capability option
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, CON-6, OQ-3 (revised), A-3, A-5, A-40, A-41, A-45, A-47 (D-13, D-7; review F27).
func TestDockerShadowConfinement(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-121 (WI 5.3)")

	// Setup:
	//   - TC-120's fake container with its D-13 options and `device-deny`, whose `/usr/sbin/nginx` is a
	//     copy of the test binary. When the `TestMain` probe runs as `[nginx, -t]` in a root holding
	//     `/.nexus-capprobe`, it prints `probeConfinement()`'s lines (TC-120) and exits 0.
	//   - The fake Engine's inspect reports the fake init's PID, with `AppArmorProfile` and
	//     `ProcessLabel` empty.
	//   - One subtest per capability option: `extra-caps`, `docker-default` and `narrow`.
	// Steps:
	//   1. Run `docker:add` with `whatIf` in each subtest.
	//   2. Run `checkConfinement(probe lines, fake)`.
	// Expected:
	//   - `checkConfinement` reports nothing in any subtest. In full, as WI 5.3 lists:
	//     - P1: the probe's `ns/pid` is the fake init's, and `/proc/self` resolves;
	//     - P2: its `ns/ipc` is the init's, and `msgctl` on the init's queue succeeds;
	//     - P3: `/proc` lists exactly `1` and the probe's own PID, and no host PID;
	//     - P4: `core_pattern` opens `EROFS` for writing, and `/proc/kcore` is 1:3;
	//     - P5: `/proc/self/cgroup` is the fake cgroup's;
	//     - P6: `/dev/nexus-blk` opens `EPERM`;
	//     - P7: `CapBnd`, `CapPrm` and `CapEff` equal the init's `CapBnd`, with `CapInh` and `CapAmb`
	//       0;
	//     - P8: `NoNewPrivs` 1, `Seccomp` 2, `keyctl` and `unshare(CLONE_NEWUSER)` `EPERM`, and
	//       `clone3` `ENOSYS`;
	//     - P9: `errorlog` is `ok`.
	//   - The verdict is `valid: true`, so the error log opened through `/proc/self/fd/2` (A-3).
	//   - The fake container's `/proc/1/mountinfo` and the host's mount table are unchanged (as TC-81),
	//     and the include directory's tree hash is unchanged.
	//   - Afterwards no process is left in the fake's PID namespace except its init, and the fake's
	//     cgroup holds only the init: the shadow child, which entered it, has exited (A-48).
	//   - **Negative control.** TC-120 runs the same `checkConfinement` on a shadow that does not fork
	//     (P1, P3, P9), one that skips the cgroup (P5, P6), one that skips the narrowing (P7) and one
	//     that skips the filter (P8), and it reports each. So this case fails against each of those
	//     weaker implementations. TC-130 adds the outside-cgroup control for P6.
}

// nginx-docker-runtime TC-122: shadow.json's docker member carries exactly D-13's five fields, and
// an unknown field is refused
// Owner WI 5.2. Type: unit. Requirements: FR-11 (D-13).
func TestShadowInputDockerKeySet(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-122 (WI 5.2)")

	// Setup: TC-84's valid docker `shadow.json` (real-shape sources: `proc-master.txt`'s `cap_bnd` and
	// `cgroup`, the host's `cap_last_cap`). Variants:
	//   - the valid one;
	//   - with `"maskedPaths": []` added to `docker` (D-12's rejected mask replay);
	//   - with `"processLabel": "system_u:system_r:svirt_lxc_net_t:s0"` added to `docker` (SELinux is
	//     refused by the helper, never staged, A-49);
	//   - with `capBnd` as a JSON string;
	//   - with `cgroups` as a single string instead of a list.
	// Steps:
	//   1. Marshal a populated `dockerShadowInput` with a non-empty `AppArmor`, and decode it into
	//     `map[string]any`. Marshal it again with `AppArmor` empty.
	//   2. Read each variant with `readShadowInput`.
	// Expected:
	//   - Step 1's keys are exactly `containerIncludeDir`, `capBnd`, `capLast`, `cgroups` and
	//     `appArmor`. With `AppArmor` empty, `appArmor` is absent (`omitempty`), and the other four
	//     remain.
	//   - The valid one decodes, `capBnd` equals the parsed `cap_bnd` value, and `cgroups` equals the
	//     `cgroup` lines in order.
	//   - Each unknown-field variant is refused by the strict decoder (`decodeStrict`), and the error
	//     names the field (`maskedPaths` or `processLabel`).
	//   - The string `capBnd` is refused, naming `capBnd`, and the string `cgroups` is refused, naming
	//     `cgroups`.
	//   - Host-mode `shadow.json` (no `docker` member) still decodes to exactly the base fields
	//     (TC-12).
}

// nginx-docker-runtime TC-ERR40: A container.includeDir reached through /proc is refused before
// anything is mounted or forked
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, A-27 (D-13, review F29: "`container.includeDir` is opened right after the join, under the container's own `/proc`, and before the setup procfs. So a `/proc` path never reaches a host process").
func TestDockerShadowIncludeDirThroughProc(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR40 (WI 5.3)")

	// Setup:
	//   - TC-121's fake container and probe, with `extra-caps` (the strongest posture, so no error
	//     comes from a missing capability). The host `includeDir` is bound onto the fake's
	//     `/etc/nginx/conf.d`, and `H` is its host absolute path, which does not exist inside the
	//     fake's rootfs.
	//   - The docker settings' `container.includeDir` differs per subtest. Each is absolute and clean,
	//     so it passes TC-ERR3's rule. It is on the remote-edit deny-list (TC-4), so only the
	//     operator's file can set it.
	//   - The test calls `dockerShadow.Test` through `newDockerShadowTester(dir, in, out, d)` directly,
	//     so no preflight stands in front of the child's check.
	//   - Subtests:
	//     - `self`: `/proc/self/root` joined with `H`;
	//     - `init`: `/proc/1/root` joined with `H` (the fake's init, whose root lacks `H`);
	//     - `other-pid`: `/proc/<the test process's host PID>/root` joined with `H` (no such PID in the
	//       fake's namespace);
	//     - `not-bind`: `/proc/1/root/etc` (exists in the fake, but is not the bind);
	//     - `bind`: `/proc/1/root/etc/nginx/conf.d` (the bind itself, seen through the fake's own mount
	//       namespace).
	// Steps:
	//   1. Run `Test` with a valid candidate in each subtest.
	//   2. **Negative control.** On a fresh locked goroutine joined to the fake, with a fresh
	//     host-PID-namespace procfs mounted on `/proc` (the setup procfs, as TC-75 step 3 does), open
	//     `/proc/1/root` joined with `H` with `O_RDONLY|O_DIRECTORY|O_CLOEXEC`, and `fstat` it.
	// Expected:
	//   - Every subtest's child status is `error`, and the result is `dependency-unavailable` "the
	//     shadow test could not run:", naming the `container.includeDir` path:
	//     - `self`, `init` and `other-pid`: `ENOENT` from step 4.4's open (the child is outside the
	//       fake's PID namespace, the fake's init has no `H`, and the fake has no such PID);
	//     - `not-bind`: the dev/ino refusal, naming both paths;
	//     - `bind`: `EINVAL` from step 4.6's tmpfs mount on `fdPath(inc)`, because `inc` is in the
	//       fake's own mount namespace, not the child's private copy (the kernel's `check_mnt`).
	//   - The probe printed nothing: no line at all. Nothing was forked.
	//   - No tmpfs was mounted over the include directory. The fake container's `/proc/1/mountinfo` and
	//     the host's mount table are unchanged, no candidate file remains, and the include directory's
	//     tree hash is unchanged.
	//   - Step 2's open succeeds, and its `(st_dev, st_ino)` equals the host `includeDir`'s. So under a
	//     host-PID-namespace procfs, `init`'s path would reach host init's root and pass A-27's
	//     identity check. An implementation that opens `container.includeDir` after `setupProc`
	//     therefore gets past step 4.4 for `init`, and fails this case: it fails later with another
	//     errno, or not at all.
}

// nginx-docker-runtime TC-128: containerCgroups selects and opens the container's cgroup
// directories as A-45 specifies
// Owner WI 5.3. Type: unit. Requirements: FR-11 (D-13, A-45).
func TestContainerCgroups(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-128 (WI 5.3)")

	// Setup:
	//   - The file-reading seam that only `_test.go` files set (WI 5.3) returns the row's
	//     `/proc/<pid>/cgroup` and `/proc/self/mountinfo` text. Every mount point in the mountinfo is
	//     under `t.TempDir()`, and the test creates each expected directory under it, so the opens are
	//     real.
	//   - Real-shape sources: the v2 row's cgroup line is `proc-master.txt`'s `cgroup` (WI 1.4),
	//     scrubbed to the placeholder ID. The v1 and hybrid rows follow cgroups(7)'s
	//     `hierarchy-ID:controller-list:cgroup-path` format, and the mountinfo rows proc(5)'s format,
	//     with the super options naming the controllers. They are synthetic, named as such in the test.
	//   - Rows:
	//     - **v2:** one `0::/system.slice/docker-<id>.scope` line; one `cgroup2` mount;
	//     - **v1 on systemd:** `12:devices:/docker/<id>`, `11:memory:/docker/<id>`,
	//       `10:cpu,cpuacct:/docker/<id>`, `9:pids:/docker/<id>` and `1:name=systemd:/docker/<id>`; one
	//       `cgroup` mount per hierarchy, each with its controllers (or `name=systemd`) in its super
	//       options;
	//     - **hybrid on OpenRC:** the v1 controller lines, `1:name=openrc:/docker/<id>` mounted, and
	//       `0::/docker/<id>` with no `cgroup2` mount;
	//     - **hybrid with unified:** as above, with a `cgroup2` mount at `<tmp>/sys/fs/cgroup/unified`;
	//     - **controller line with no mount:** the v1 row with the `pids` mount removed;
	//     - **directory missing:** the v2 row with the expected directory not created.
	// Steps:
	//   1. Call `containerCgroups(pid)` for each row.
	//   2. For each returned file, `fstat` it and compare `(st_dev, st_ino)` with the expected
	//     directory's.
	//   3. Count the test process's open fds before and after each refused row.
	// Expected:
	//   - v2: `lines` is the one `0::` line, and `dirs[0]` is the directory under the `cgroup2` mount.
	//   - v1: `lines` is all five lines, in the file's order, each `dirs[i]` under its own hierarchy's
	//     mount. The `devices` line is among them, so the device rules apply on v1.
	//   - hybrid on OpenRC: the controller lines and `name=openrc` are selected, and the unmounted
	//     `0::` line is skipped (a tracking-only line).
	//   - hybrid with unified: the `0::` line is selected too, under the `unified` mount.
	//   - controller line with no mount: refused (`dependency-unavailable` in the helper), naming the
	//     `9:pids:` line.
	//   - directory missing: refused, naming the line and the path.
	//   - In every accepted row `lines[i]` and `dirs[i]` match pairwise: the `cgroups` order is the fd
	//     order.
	//   - Each refused row leaves the fd count unchanged: every directory already opened was closed.
	//   - **Negative control.** The v1 row fails an implementation that selects only the `0::` line
	//     (the device controller would be missed). The no-mount row fails one that skips a controller
	//     line silently. The hybrid rows fail one that builds paths under `/sys/fs/cgroup` without
	//     reading the mountinfo.
}

// nginx-docker-runtime TC-129: The inspect's AppArmorProfile is staged into shadow.json as
// appArmor, with unconfined and empty staged as none
// Owner WI 5.3. Type: integration (T0-linux). Requirements: FR-11 (D-13, A-46).
func TestDockerShadowAppArmorStaged(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-129 (WI 5.3)")

	// Setup:
	//   - The fake Engine serves the captured running-container inspect fixture (WI 2.1), with
	//     `AppArmorProfile` overridden per row, `ProcessLabel` empty, and `State.Pid` the PID of a
	//     `sleep 30` the test started (its own child, so its namespace and cgroup files open without
	//     root).
	//   - The shadow child is a stand-in: `shadowExe` is the test binary, whose `TestMain` recognizes
	//     the argv `nginx-op shadow-test --dir D`. The stand-in copies `D/shadow.json` to
	//     `D/captured-shadow.json`, records the type of each of its fds from 3 upward (`fifo`, `nsfs`
	//     by `fstatfs` `NSFS_MAGIC`, or `dir`) and its `PR_GET_PDEATHSIG` value into
	//     `D/captured-fds.txt`, writes `error captured` on fd 3, and exits 1.
	//   - Rows: `docker-default`, `unconfined`, `""` and `nexus-custom-profile`.
	// Steps:
	//   1. Run a `whatIf` through `newDockerShadowTester(dir, in, out, d)` in each row. The result is
	//     the stand-in's could-not-run error, which the test expects.
	//   2. Read the captured files.
	// Expected:
	//   - `docker-default` and `nexus-custom-profile` are staged as `appArmor` unchanged. `unconfined`
	//     and `""` are staged with no `appArmor` key.
	//   - The stand-in saw fd 3 as a FIFO, fds 4 to 8 as `nsfs`, and one directory fd per `cgroups`
	//     line from 9, and no other fd above 2. Its death signal is `SIGKILL` (TC-131).
	//   - The result is `dependency-unavailable` "the shadow test could not run: captured", nothing
	//     changed, and the stage directory is cleaned.
	//   - **Negative control.** The `unconfined` row fails an implementation that passes the profile
	//     through (the child would also refuse it, TC-84). The `docker-default` row fails one that
	//     drops the profile, which would run the shadow without the container's AppArmor confinement.
	//   - The transition itself (nginx's label after the exec) is not a T0 property: it is WI 1.4's
	//     A-46 readback (TC-S13), and WI 6.2's on a host with AppArmor.
}

// nginx-docker-runtime TC-130: The container's device rules deny the shadow nginx a host block
// device that the same node opens from outside the cgroup
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, CON-6 (D-13, A-45; review F27).
func TestDockerShadowBlockDeviceDenied(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-130 (WI 5.3)")

	// Setup:
	//   - TC-121's fake container and probe, with `docker-default` capabilities (which hold
	//     `CAP_MKNOD`, as a default container does). Subtest `device-deny` applies the option; subtest
	//     `no-deny` does not.
	//   - `/dev/nexus-blk` is a block node of the first entry of the host's `/sys/class/block`. With no
	//     entry there, the test skips with a reason naming that; in the harnesses such a skip is not
	//     `PASS`, so TC-116 makes it a failure.
	// Steps:
	//   1. In each subtest, run a `whatIf` and read the probe's `blk_open` line.
	//   2. **Outside-cgroup control.** From the test process, outside the fake's cgroup, open
	//     `/proc/<init>/root/dev/nexus-blk` with `O_RDONLY|O_CLOEXEC`, and close it at once.
	//   3. **Weaker-implementation control.** Run TC-120's `no-cgroup` control with `device-deny`.
	// Expected:
	//   - `device-deny`: `blk_open` is `EPERM`, and the verdict is `valid: true`. Nothing was read.
	//   - `no-deny`: `blk_open` is `ok`. So the `EPERM` comes from the cgroup's device program, not
	//     from the probe's capabilities.
	//   - Step 2 succeeds. So the node is a usable block device on a mount without `nodev`, and step
	//     1's `EPERM` is the cgroup's doing (the D-12-era shadow, outside the cgroup, would have opened
	//     it: review F27's host-root escape).
	//   - Step 3's `blk_open` is `ok`, and `checkConfinement` reports P6. So the case fails against a
	//     shadow that skips `enterCgroups`.
}

// nginx-docker-runtime TC-131: Host mode's shadow child keeps its SysProcAttr: no Pdeathsig; docker
// mode's has Pdeathsig SIGKILL
// Owner WI 5.3. Type: integration (T0-root). Requirements: NFR-1, FR-11 (D-13, A-48).
func TestHostShadowSysProcAttrUnchanged(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-131 (WI 5.3)")

	// Setup:
	//   - **Source half (portable, no root).** `shadow_linux.go` and `dockershadow_linux.go`, parsed
	//     with `go/parser`. The base literal is read with `git show
	//     <base>:internal/providers/nginx/shadow_linux.go` (the base is the commit TC-104 names; the
	//     half skips with a reason when `git` or the commit is unavailable).
	//   - **Behaviour half (T0-root).** TC-129's stand-in shadow child, which reports its
	//     `PR_GET_PDEATHSIG`. The host shadow runs it through `newShadowTester(dir, in, out)`; the
	//     docker shadow through `newDockerShadowTester` against TC-129's fake Engine.
	//   - Planted copies in `t.TempDir()`: `shadow_linux.go` with `Pdeathsig: syscall.SIGKILL` added to
	//     the host literal, and `dockershadow_linux.go` with `Pdeathsig` removed.
	// Steps:
	//   1. Find the host child's `SysProcAttr` composite literal in `shadowBin.run` (or the shared
	//     tail), and the docker child's.
	//   2. Run one host `whatIf` and one docker `whatIf` with the stand-in, and read each death signal.
	//   3. Repeat step 1 on the planted copies.
	// Expected:
	//   - The host literal has exactly the fields and values of the base: `Setpgid: true` and
	//     `Unshareflags: syscall.CLONE_NEWNS`, and no `Pdeathsig`.
	//   - The docker literal has `Setpgid: true` and `Pdeathsig: syscall.SIGKILL`, and no
	//     `Unshareflags`.
	//   - Step 2: the host child's death signal is 0, and the docker child's is 9.
	//   - Each planted copy is reported, naming the literal and the field. So the case fails against a
	//     shared tail that leaks docker's `Pdeathsig` into host mode (an NFR-1 change), and against a
	//     docker child that would outlive a dead helper after leaving its unit's cgroup (A-48).
}

// nginx-docker-runtime TC-ERR41: A container with an SELinux label is refused with nothing started
// Owner WI 5.3. Type: integration (T0-linux). Requirements: FR-11 (D-13, A-49).
func TestDockerShadowSELinuxRefused(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR41 (WI 5.3)")

	// Setup:
	//   - TC-129's fake Engine and stand-in child. The inspect's `ProcessLabel` is
	//     `system_u:system_r:svirt_lxc_net_t:s0:c1,c2`. The value is synthetic in SELinux's
	//     `user:role:type:level` form; the field is moby's `container.InspectResponse.ProcessLabel`,
	//     and the captured fixture's value is empty (A-49).
	//   - `containerCgroups`'s file-reading seam counts its reads.
	//   - A disabled site holds content A.
	// Steps:
	//   1. Run a `whatIf` add.
	//   2. Run `docker:update` on the disabled site.
	//   3. **Negative control.** Repeat step 1 with `ProcessLabel` empty.
	// Expected:
	//   - Steps 1 and 2 are `dependency-unavailable` with "container nginx runs with the SELinux label
	//     system_u:system_r:svirt_lxc_net_t:s0:c1,c2; the docker shadow test does not apply SELinux
	//     labels; nothing was tested".
	//   - Nothing was started or opened: no `captured-shadow.json` exists, the seam saw no read, and
	//     the test's fd count is unchanged. The stage directory is cleaned.
	//   - Nothing changed: the disabled site still holds A (byte-identical tree hashes), no backup file
	//     exists, and the fake Engine's `calls` log has no mutating call.
	//   - Step 3 reaches the stand-in (`captured-shadow.json` exists). So the refusal is the label's
	//     doing, and the case fails against an implementation that ignores the label and tests without
	//     it.
}

// nginx-docker-runtime TC-ERR42: A container stopped mid-test ends the shadow test as
// could-not-run, with nothing left
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11 (D-13, A-48).
func TestDockerShadowContainerStoppedMidTest(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-ERR42 (WI 5.3)")

	// Setup:
	//   - TC-79's fake container, with fakenginx's `blockFifo` control holding `-t`, and `testTimeout`
	//     30 s.
	//   - **Control process.** Before the run, the test starts a stand-in `sleep 300` in the fake's
	//     mount namespace but in the host's PID namespace (a re-exec joined by `joinContainer` that
	//     `syscall.Exec`s `/bin/sleep` on the locked thread, the D-12-era posture).
	// Steps:
	//   1. Run a `whatIf`. When fakenginx's call log shows `-t` blocked, `SIGKILL` the fake init from
	//     the host, and record the time.
	//   2. Read the result and the elapsed time from the kill.
	//   3. Check the control process.
	// Expected:
	//   - The result is `dependency-unavailable` "the shadow test could not run: the shadow nginx -t
	//     was killed by signal 9" (or the helper's "did not finish" text, when the kill reached the
	//     child first), with nothing changed. It is reported within `2s + boundSlack` of the kill, long
	//     before `testTimeout`.
	//   - The kernel killed every member of the fake's PID namespace: the forked nginx is gone, and no
	//     `shadow-test` process remains. The include directory's tree hash and the host's mount table
	//     are unchanged.
	//   - The control process is still alive after the fake init died (then the test kills it). So the
	//     forked nginx died because it was in the fake's PID namespace. The case fails against an
	//     implementation that runs nginx outside that namespace: it would block until `testTimeout`.
}
