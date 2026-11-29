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
// Owner WI 5.1. Type: integration (T0-root). Requirements: CON-6, A-32, A-3, A-43.
func TestFakeContainerFidelity(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-73 (WI 5.1)")

	// Setup: `requireShadowRoot`. Start a fake container with a host test `includeDir`. Its init is
	// started with `CLONE_NEWPID|CLONE_NEWNS|CLONE_NEWNET|CLONE_NEWUTS|CLONE_NEWIPC` and creates
	// one System V message queue with `msgget(IPC_PRIVATE)`, reporting its id (WI 5.1).
	// Steps:
	//   1. From the host, read the fake init's `/proc/<pid>/ns/{pid,mnt,net,uts,ipc}`,
	//     `/proc/<pid>/root` and `/proc/<pid>/status` `NSpid`.
	//   2. From a helper process joined to its mount namespace, `readlink` `/dev/stderr` and
	//     `/var/log/nginx/error.log`, stat `/etc/nginx/conf.d`, and read `/.nexus-marker`.
	//   3. `msgctl(<queue id>, IPC_STAT)` from a helper process joined to the fake's IPC namespace, and
	//     from the test process.
	// Expected:
	//   - All five namespaces differ from the test process's.
	//   - `NSpid` shows two values, the last 1. The fake init is PID 1 in its own namespace.
	//   - The root differs from host `/`.
	//   - `/dev/stderr` is `/proc/self/fd/2`, and `error.log` is `/dev/stderr`.
	//   - `/etc/nginx/conf.d` has the host test directory's `(st_dev, st_ino)`.
	//   - The marker matches.
	//   - In step 3 the joined helper's `msgctl` succeeds, and the test process's fails with `EINVAL`
	//     (or reports a queue whose key or creator differs). So a joined thread can tell the fake's IPC
	//     namespace from the host's.
	//   - The fake init's D-13 options (its cgroup with the block-device deny, Docker's masks on its
	//     `/proc`, the capability options and the block node) are WI 5.3's. Their fidelity is TC-120's
	//     step 1.
}

// nginx-docker-runtime TC-120: The fake container's D-13 options, and checkConfinement reports
// every posture that D-13 rules out (negative controls)
// Owner WI 5.3. Type: integration (T0-root). Requirements: CON-6, FR-11, OQ-3 (revised), A-5, A-32, A-40, A-45, A-47 (D-13; review F27).
func TestFakeContainerConfinementControls(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-120 (WI 5.3)")

	// Setup:
	//   - `requireShadowRoot`. The fake init's D-13 options (WI 5.3), applied before readiness:
	//     - **cgroup:** the test makes `nexus-fake-<random>` under its own cgroup (v2), or the same
	//       name in each v1 controller hierarchy, and moves the init into it. With `device-deny`, block
	//       devices are denied there: on v2 a `BPF_PROG_TYPE_CGROUP_DEVICE` program attached with
	//       `BPF_F_ALLOW_MULTI` that returns 0 for `BPF_DEVCG_DEV_BLOCK`, loaded with the raw `bpf(2)`
	//       syscall; on v1 `b *:* rwm` written to `devices.deny`. `t.Cleanup` moves leftover processes
	//       out and removes the cgroup;
	//     - **masked `/proc`:** after mounting its own `proc`, the init binds `/dev/null` over
	//       `/proc/kcore` and makes read-only binds of `/proc/sys` and `/proc/sysrq-trigger`, as runc
	//       does for Docker's defaults;
	//     - **capabilities:** `extra-caps` (the full root bounding set), `docker-default`
	//       (`proc-master.txt`'s `cap_bnd`; real-shape source WI 1.4) or `narrow` (the full set without
	//       `CAP_FOWNER` and `CAP_NET_BIND_SERVICE`);
	//     - **block node:** the rootfs's `/dev` is a tmpfs mounted without `MS_NODEV`, holding
	//       `/dev/nexus-blk`, a block node with the major and minor of the first entry of the host's
	//       `/sys/class/block`;
	//     - **IPC marker:** WI 5.1's message queue, whose id the init also writes to `/.nexus-msgq` in
	//       the rootfs for the probe.
	//   - `probeConfinement()` is one function, shared by the `TestMain` probe (TC-121) and the
	//     controls. It writes to no file that exists. It returns `key=value` lines; each call result is
	//     `ok` or an errno name:
	//     - `pid` (`getpid()`), `ns_pid` and `ns_ipc` (`readlink` of `/proc/self/ns/pid` and `ns/ipc`,
	//       or the errno), `proc_self` (`readlink /proc/self`);
	//     - `msgctl` (`IPC_STAT` on the id in `/.nexus-msgq`);
	//     - `proc_pids` (the sorted numeric entries of `/proc`, comma-separated);
	//     - `core_pattern_wronly` (an open-only `O_WRONLY|O_CLOEXEC` of
	//       `/proc/sys/kernel/core_pattern`, closed at once, never written) and `kcore`
	//       (`<major>:<minor>` of `/proc/kcore` when it is a character device, else `notchar`);
	//     - `cgroup` (the lines of `/proc/self/cgroup` joined with `;`);
	//     - `blk_open` (an `O_RDONLY|O_CLOEXEC` open of `/dev/nexus-blk`, closed at once, nothing
	//       read);
	//     - the `CapInh`, `CapPrm`, `CapEff`, `CapBnd`, `CapAmb`, `NoNewPrivs` and `Seccomp` lines of
	//       `/proc/self/status`;
	//     - `keyctl` (`KEYCTL_GET_KEYRING_ID` of `KEY_SPEC_USER_KEYRING`, create 0), `unshare_userns`
	//       (`unshare(CLONE_NEWUSER)`), `clone3` (a raw `clone3` with an invalid size);
	//     - `errorlog` (an `O_WRONLY|O_APPEND` open of `/var/log/nginx/error.log`, closed at once).
	//   - `checkConfinement(lines, fake)` returns one named violation for each property that fails (WI
	//     5.3's P1 to P9):
	//     - **P1, PID namespace:** `ns_pid` equals the fake init's `ns/pid` read on the host, and
	//       `proc_self` is `ok`;
	//     - **P2, IPC namespace:** `ns_ipc` equals the init's, and `msgctl` is `ok`;
	//     - **P3, the container's `/proc`:** `proc_pids` is exactly the fake's PID-namespace members,
	//       `1` and the probe's own `pid` (the test checks from the host, before the run, that the init
	//       is the fake's only member), and no host PID appears;
	//     - **P4, Docker's masks stay:** `core_pattern_wronly` is `EROFS`, and `kcore` is `1:3`;
	//     - **P5, cgroup:** `cgroup` equals the fake init's `/proc/<init>/cgroup` lines;
	//     - **P6, device rules:** with `device-deny`, `blk_open` is `EPERM`;
	//     - **P7, capabilities:** `CapBnd`, `CapPrm` and `CapEff` equal the init's `CapBnd`, and
	//       `CapInh` and `CapAmb` are 0;
	//     - **P8, `no_new_privs` and seccomp:** `NoNewPrivs` is 1, `Seccomp` is 2, `keyctl` and
	//       `unshare_userns` are `EPERM`, and `clone3` is `ENOSYS`;
	//     - **P9, the error log:** `errorlog` is `ok` (A-3; TC-121 also requires the verdict `valid:
	//       true`).
	//   - **The control harness.** Each control is a fresh re-exec of the test binary (`TestMain` entry
	//     `NEXUS_CONFINE_CONTROL=<name>`), started like the shadow child: with the fake's five
	//     namespace fds at 4 to 8 and its cgroup directory fds from 9. It locks its main goroutine's
	//     thread, never unlocks it, and runs the shipped `joinContainer`, `setupProc`, `enterCgroups`,
	//     the fd hygiene, `dropSetupProc`, `narrowCredentials`, `installShadowFilter` and
	//     `runNginxChild`'s `ForkExec` of `/usr/sbin/nginx -t` (the probe), with exactly one step
	//     changed. It relays the probe's lines to its stdout. A re-exec is used, not a locked goroutine
	//     of the test process, because `enterCgroups` moves the whole calling process into the fake's
	//     cgroup (open item N-15). The controls are test code only, with no production seam:
	//     - `exec-no-fork`: the D-12-era posture. `syscall.Exec` of the probe on the joined thread
	//       instead of the fork, so it stays outside the fake's PID namespace;
	//     - `no-cgroup`: no `enterCgroups` (run with `device-deny`);
	//     - `no-narrow`: no `narrowCredentials` (run under `docker-default`, and under `narrow` for
	//       TC-82). `installShadowFilter` is preceded by a bare `PR_SET_NO_NEW_PRIVS`, so the filter
	//       still loads;
	//     - `no-filter`: no `installShadowFilter`.
	// Steps:
	//   1. Fake fidelity, from the host, with `docker-default` and `device-deny`:
	//      - the init's `/proc/<init>/cgroup` names `nexus-fake-<random>`; on v2, `BPF_PROG_QUERY` on
	//        that cgroup lists one `BPF_CGROUP_DEVICE` program, and on v1 its `devices.list` lacks `b
	//        *:* rwm`;
	//      - `/proc/<init>/root/proc/kcore` is character device 1:3, and `statvfs` of
	//        `/proc/<init>/root/proc/sys` has `ST_RDONLY`;
	//      - `/proc/<init>/root/dev/nexus-blk` is a block device with `blk_dev`'s numbers, and the
	//        init's mountinfo shows `/dev` without `nodev`;
	//      - the init's `CapBnd` equals `cap_bnd`.
	//   2. Run each control and parse its lines.
	//   3. Run `checkConfinement` on each.
	//   4. Hash the fake's `/proc/1/mountinfo` and the host's `/proc/self/mountinfo` before step 2 and
	//     after step 3.
	// Expected:
	//   - Step 1 holds in full. A fake without a mask, a device rule or its own cgroup fails here,
	//     before any control relies on it.
	//   - `exec-no-fork` is reported for P1 (`proc_self` is `ENOENT`), P3 (`proc_pids` lacks the
	//     probe's host `pid`) and P9 (`errorlog` is `ENOENT`), and for none of P2 or P4 to P8.
	//   - `no-cgroup` is reported for P5 and P6 (`blk_open` is `ok`), and not for P1 to P4 or P7 to P9.
	//   - `no-narrow` under `docker-default` is reported for P7, naming the capabilities outside
	//     `cap_bnd` (`CAP_SYS_ADMIN` among them).
	//   - `no-filter` is reported for P8 (`Seccomp` is 0, `keyctl` is `ok`, `clone3` is `EINVAL`).
	//   - Each violation's message names the property and the value read.
	//   - Both mount-table hashes are unchanged, no control process is left in the fake's PID namespace
	//     or cgroup, and the rootfs holds no file that was not there before.
}
