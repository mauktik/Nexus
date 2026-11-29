// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// Stubs of planning/nginx-docker-runtime/test-cases.md TC-73, TC-120.
// Owner work items: 5.1, 5.3. Each test's body comment is the case's
// Setup, Steps and Expected; the owning developer writes the
// test from it once the symbols it names exist and deletes the t.Skip
// line. An un-skipped passing test is the GREEN signal (test-strategy.md,
// RED Stub Style).

package nginx

import "testing"

// nginx-docker-runtime TC-73: The fake container reproduces the runc layout the shadow depends on
// Owner WI 5.1. Type: integration (T0-root). Requirements: CON-6, A-32, A-3.
func TestFakeContainerFidelity(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-73 (WI 5.1)")

	// Setup: `requireShadowRoot`. Start a fake container with a host test `includeDir`.
	// Steps:
	//   1. From the host, read the fake init's `/proc/<pid>/ns/{pid,mnt,net,uts}`, `/proc/<pid>/root`
	//     and `/proc/<pid>/status` `NSpid`.
	//   2. From a helper process joined to its mount namespace, `readlink` `/dev/stderr` and
	//     `/var/log/nginx/error.log`, stat `/etc/nginx/conf.d`, and read `/.nexus-marker`.
	// Expected:
	//   - All four namespaces differ from the test process's.
	//   - `NSpid` shows two values, the last 1. The fake init is PID 1 in its own namespace.
	//   - The root differs from host `/`.
	//   - `/dev/stderr` is `/proc/self/fd/2`, and `error.log` is `/dev/stderr`.
	//   - `/etc/nginx/conf.d` has the host test directory's `(st_dev, st_ino)`.
	//   - The marker matches.
}

// nginx-docker-runtime TC-120: The fake container's D-12 options, and the confinement check reports
// every /proc and capability posture that D-12 rules out (negative
// controls)
// Owner WI 5.3. Type: integration (T0-root). Requirements: CON-6, FR-11, A-5, A-32, A-40 (review F16, D-12).
func TestFakeContainerConfinementControls(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-120 (WI 5.3)")

	// Setup:
	//   - `requireShadowRoot`. The fake init's D-12 options (WI 5.3's confinement bullet), applied
	//     before readiness:
	//     - it keeps `CAP_SYS_ADMIN`, `CAP_SYS_PTRACE`, `CAP_MKNOD` and `CAP_SETUID` in its bounding
	//       set (its full root set);
	//     - `/masked` is a directory of the rootfs that holds one file, `sentinel`, and is covered by
	//       an empty read-only tmpfs. It stands in for a Docker mask outside `/proc`, such as
	//       `/sys/firmware`;
	//     - `/.nexus-probe-mnt` is an empty directory (the probe's mount target), and `/tmp` exists;
	//     - its own `/proc` carries no Docker masks. WI 5.3 allows them ("may"). They add nothing here,
	//       because a plain fresh procfs is already detected by `proc_entries` and `proc1_root` (step
	//       2).
	//   - `probeConfinement()` is one function, shared by the `TestMain` probe (TC-121) and this test.
	//     On the calling thread it returns `key=value` lines. Each call result is `ok` or an errno
	//     name:
	//     - `pid`; `proc_entries` (the sorted readdir of `/proc`, comma-separated); `proc_self` and
	//       `proc_thread_self` (`readlink` of `/proc/self` and `/proc/thread-self`);
	//     - `core_pattern_wronly` and `sysrq_wronly`: `open` of `/proc/sys/kernel/core_pattern` and
	//       `/proc/sysrq-trigger` with `O_WRONLY|O_CLOEXEC`, closed at once and never written;
	//     - `proc1_root` (`readlink("/proc/1/root")`); `proc_create` (`open("/proc/nexus-probe",
	//       O_WRONLY|O_CREAT|O_EXCL|O_CLOEXEC)`, closed and removed if it succeeds);
	//       `proc_dotdot_magic` (the `statfs` `f_type` of `/proc/<pid>/..`, in hex);
	//     - `mount_proc` (`mount("proc", "/.nexus-probe-mnt", "proc", 0, "")`, detached at once if it
	//       succeeds); `mknod` (`mknod("/tmp/nexus-probe-null", S_IFCHR|0600, makedev(1, 3))`, removed
	//       at once if it succeeds);
	//     - `masked` (`<f_type hex>,<ro|rw>,<entry count>` of `/masked`);
	//     - the `Cap*` and `NoNewPrivs` lines of `/proc/self/status` (TC-82).
	//   - `checkConfinement(lines, initCapBnd)` returns one named violation for each property that
	//     fails:
	//     - **P1, only the shadow's process:** `proc_entries` is exactly `<pid>`, `self` and
	//       `thread-self`, `proc_self` is `<pid>`, and `proc_thread_self` is `<pid>/task/<pid>`;
	//     - **P2, no kernel interface:** `core_pattern_wronly` and `sysrq_wronly` are `ENOENT`;
	//     - **P3, no other process:** `proc1_root` is `ENOENT`;
	//     - **P4, read-only:** `proc_create` is `EROFS`;
	//     - **P5, `..` stays in the tmpfs:** `proc_dotdot_magic` is `TMPFS_MAGIC`;
	//     - **P6, no `CAP_SYS_ADMIN`:** `mount_proc` is `EPERM`;
	//     - **P7, no `CAP_MKNOD`:** `mknod` is `EPERM`;
	//     - **P8, capabilities:** `CapBnd` is `initCapBnd & allow` (TC-82's literal), `CapInh` and
	//       `CapAmb` are 0, and `NoNewPrivs` is 1;
	//     - **P9, masks outside `/proc` stay:** `masked` is `TMPFS_MAGIC`, `ro`, with 0 entries.
	// Steps: Steps 2 to 4 each run on a fresh goroutine that calls `runtime.LockOSThread()`, never
	// unlocks, and calls `joinContainer` on the fake, so every mount stays in the discarded
	// thread's private copy. Each control first mounts a tmpfs on `/tmp` in that copy, so its
	// `mknod` leaves nothing in the rootfs. The fake's `/proc/1/mountinfo` and the host's
	// `/proc/self/mountinfo` are hashed before step 1 and after step 4.
	//   1. Fake fidelity. From the host, read the fake init's `CapBnd`. From a process re-exec'd into
	//     all the fake's namespaces, `statfs` and list `/masked`.
	//   2. Control `plain-procfs` (the design before D-12): mount a fresh `proc` on `/proc` with
	//     `MS_NOSUID|MS_NODEV|MS_NOEXEC`, then call `probeConfinement`.
	//   3. Control `mask-replay` (the alternative D-12 rejects): as step 2, then re-apply the captured
	//     inspect fixture's `HostConfig.MaskedPaths` and `HostConfig.ReadonlyPaths` as runc does, in
	//     test code only: `/dev/null` bound over a masked file, an empty read-only tmpfs over a masked
	//     directory, a read-only bind remount of each read-only path, and `ENOENT` skipped. Then call
	//     `probeConfinement`.
	//   4. Control `unmasked`: as step 2, then `umount2("/masked", MNT_DETACH)`, then call
	//     `probeConfinement`.
	//   5. Run `checkConfinement` on the readings of steps 2 to 4. The test thread is not narrowed, so
	//     these readings also stand for a shadow that keeps its capabilities.
	// Expected:
	//   - Step 1: the fake init's `CapBnd` has the `CAP_SYS_ADMIN`, `CAP_SYS_PTRACE`, `CAP_MKNOD` and
	//     `CAP_SETUID` bits. `/masked` is `TMPFS_MAGIC` with `ST_RDONLY` and no entries, so `sentinel`
	//     is hidden.
	//   - `plain-procfs` is reported for these properties:
	//     - P1, because `proc_entries` holds `1` and other host PIDs;
	//     - P2, because `core_pattern_wronly` is `ok`;
	//     - P3, because `proc1_root` is `ok`;
	//     - P4, because `proc_create` is not `EROFS`;
	//     - P5, because the magic is `PROC_SUPER_MAGIC`;
	//     - P6 and P7, because both calls are `ok`;
	//     - P8, because `CapBnd` holds `CAP_SYS_ADMIN` and `CAP_SYS_PTRACE`.
	//     It is not reported for P9.
	//   - `mask-replay` reads `EROFS` for `core_pattern_wronly` and `sysrq_wronly`, and is still
	//     reported for P1, P2 (`EROFS` is not `ENOENT`) and P3. So a shadow that re-applied the masks
	//     over a procfs of the host's PID namespace fails TC-121.
	//   - `unmasked` is reported for P9, with `sentinel` counted.
	//   - Each violation's message names the property and the value read.
	//   - Both mount-table hashes are unchanged. The rootfs holds no `nexus-probe-null`, and
	//     `/.nexus-probe-mnt` is still empty.
}
