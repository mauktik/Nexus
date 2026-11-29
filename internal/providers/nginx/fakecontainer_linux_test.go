// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// Stubs of planning/nginx-docker-runtime/test-cases.md TC-73, TC-120.
// Owner work items: 5.1. Each test's body comment is the case's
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

// nginx-docker-runtime TC-120: The fake container applies Docker's masks to its own /proc, and a
// fresh procfs without them exposes what they hide (negative control)
// Owner WI 5.1. Type: integration (T0-root). Requirements: CON-6, FR-11, A-32 (review F16, D-12).
func TestFakeContainerProcMasks(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-120 (WI 5.1)")

	// Setup:
	//   - `requireShadowRoot`. The fake container's init reads `HostConfig.MaskedPaths` and
	//     `HostConfig.ReadonlyPaths` from the captured running-container inspect fixture (WI 2.1; the
	//     lists TC-S13 compares with the spike's real inspect). After it mounts its own `proc`, it
	//     applies them as runc does, before it signals readiness: `/dev/null` bound over a masked file,
	//     a read-only empty tmpfs over a masked directory, a read-only bind remount of each read-only
	//     path, and `ENOENT` skipped. The fake does not hard-code a list.
	//   - Every open below is open-only: `O_WRONLY|O_CLOEXEC`, closed at once, never written.
	// Steps:
	//   1. In a process inside the fake container (re-exec'd into all its namespaces), open
	//     `/proc/sys/kernel/core_pattern` and `/proc/sysrq-trigger` for writing, and `fstat` every
	//     masked path.
	//   2. Negative control: on a fresh goroutine that calls `runtime.LockOSThread()` and never
	//     unlocks, call `joinContainer` on the fake (a private copy of its mount namespace), mount a
	//     fresh `proc` on `/proc` with `MS_NOSUID|MS_NODEV|MS_NOEXEC` as the shadow child does, and
	//     apply no mask. Repeat step 1's checks there.
	//   3. Read the fake's `/proc/1/mountinfo` and the host's `/proc/self/mountinfo` before step 1 and
	//     after step 2.
	// Expected:
	//   - Step 1: both opens fail with `EROFS`. Each masked file present in the kernel has the rdev of
	//     `/dev/null`, each masked directory is an empty tmpfs mounted read-only (`statfs` magic
	//     `TMPFS_MAGIC` and `ST_RDONLY`), and an absent one is `ENOENT`. This is the container view the
	//     shadow must reproduce.
	//   - Step 2: the `core_pattern` open succeeds, and `/proc/kcore` (when present) is not
	//     `/dev/null`. A fresh procfs without the masks is the hole review F16 names, so TC-121 can
	//     tell a shadow that skips the masks from one that applies them.
	//   - Step 3: both mount tables are unchanged. The negative control's mounts stayed in the
	//     discarded thread's private copy.
}
