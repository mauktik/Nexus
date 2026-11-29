// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// Stubs of planning/nginx-docker-runtime/test-cases.md TC-S1, TC-S2, TC-S3, TC-S4, TC-S5, TC-S6,
// TC-S7, TC-S8, TC-S9, TC-S10, TC-S11, TC-S13,
// TC-118, TC-119, TC-124, TC-125.
// Owner work items: 1.4, 2.3, 5.1, 5.2. Each test's body comment is the case's
// Setup, Steps and Expected; the owning developer writes the
// test from it once the symbols it names exist and deletes the t.Skip
// line. An un-skipped passing test is the GREEN signal (test-strategy.md,
// RED Stub Style).

package nginx

import "testing"

// TestDockerSpikeVerdicts is WI 1.4's evidence (architecture, WI 1.4): it
// parses the committed readbacks under testdata/docker/spike/ and recomputes
// each verdict. Each case is a subtest whose first statement is its t.Skip
// (test-strategy.md, RED Stub Style).
func TestDockerSpikeVerdicts(t *testing.T) {
	// nginx-docker-runtime TC-S1: Every spike readback exists, with a complete provenance header and
	// README row
	// Owner WI 1.4. Type: unit. Requirements: NFR-4, NFR-5 (supporting), CON-1.
	t.Run("provenance", func(t *testing.T) {
		t.Skip("not implemented: nginx-docker-runtime TC-S1 (WI 1.4)")

		// Setup: The committed spike directory.
		// Steps:
		//   1. Read the seven readbacks `env.txt`, `proc-master.txt`, `exec-pid.txt`, `join.txt`,
		//     `confine.txt`, `devino.txt` and `tmpfs.txt`.
		//   2. Read the README's provenance table.
		// Expected:
		//   - All seven files exist, and every one has all seven header keys with non-empty values.
		//     `host-kind` is `harness-nested` or `real-host`.
		//   - There is no `procfs.txt` (D-12's readback; D-13 replaced it with `confine.txt`).
		//   - Each file has exactly one README row, and the row's values equal its header's.
		//   - `env.txt`'s `security_options` contains neither `name=rootless` nor `name=userns`, and its
		//     `runc` is non-empty (the spike ran on a rootful Engine with runc). Its `apparmor` is `Y`, `N`
		//     or `absent`.
		//   - Every file's `image-digest` is the same, and equals `env.txt`'s `image_digest`.
	})

	// nginx-docker-runtime TC-S2: A-7 is recomputed: the host reads the in-container exe path, for the
	// master and for an exec'd process
	// Owner WI 1.4. Type: unit. Requirements: FR-9, ASM-3, NFR-4 (A-7, F13; review F30).
	t.Run("A-7", func(t *testing.T) {
		t.Skip("not implemented: nginx-docker-runtime TC-S2 (WI 1.4)")

		// Setup: The committed readbacks. `exec_path` is the canonical path from `readlink -f "$(command -v
		// sleep)"` inside the container (WI 1.4 step 4; review F30).
		// Steps:
		//   1. Recompute the verdict from the two files.
		// Expected:
		//   - `confirmed` when `proc-master.txt`'s `exe` is `/usr/sbin/nginx` or `/usr/sbin/nginx
		//     (deleted)`, and `exec-pid.txt`'s `exe` equals its `exec_path` (or that path with `
		//     (deleted)`). Otherwise `falsified`.
		//   - `exec_path` is absolute and holds no symlinked directory form that `readlink -f` would have
		//     resolved: it is not `/bin/sleep` when `exe` is `/usr/bin/sleep`. On a usrmerged image an
		//     `exec_path` from `command -v` alone (`/bin/sleep`) would falsify A-7 wrongly, so a
		//     `/bin/sleep` against an `exe` of `/usr/bin/sleep` fails with "exec_path is not canonical: use
		//     readlink -f (review F30)", not with a falsified A-7.
		//   - The recomputed verdict equals the README's A-7 row, and it is `confirmed` (an entry gate of
		//     WI 2.3 and Phase 4; TC-S7).
		//   - `proc-master.txt`'s `cmdline` starts with `nginx: master process`, and its `uid` line's real
		//     uid is 0 (ASM-1). This is the title the fake `ProcReader` uses (TC-65).
	})

	// nginx-docker-runtime TC-S3: A-9 is recomputed: ExecInspect's Pid is the host PID, and the pidfd
	// kill ends the exec
	// Owner WI 1.4. Type: unit. Requirements: FR-6, ASM-6, NFR-4 (A-9, A-31).
	t.Run("A-9", func(t *testing.T) {
		t.Skip("not implemented: nginx-docker-runtime TC-S3 (WI 1.4)")

		// Setup: The committed readbacks.
		// Steps:
		//   1. Recompute the verdict.
		// Expected:
		//   - `confirmed` when all of these hold, otherwise `falsified`:
		//     - `exec-pid.txt`'s `running` is `true` and `exec_pid` is a positive integer different from
		//       `proc-master.txt`'s `pid`;
		//     - its `ns_pid` equals `proc-master.txt`'s `ns_pid`, and differs from `host_ns_pid` (the exec
		//       is in the container's PID namespace, seen at a host PID);
		//     - its `cmdline` is `sleep 30`;
		//     - `kill` is `ok`, `after_running` is `false` and `after_exit_code` is `137`.
		//   - The recomputed verdict equals the README's A-9 row and is `confirmed`.
		//   - A-31: `env.txt`'s `kernel` parses as at least 5.3. The test records whether it is at least
		//     5.11 too (the `close_range` path of F12) in its log, without failing on it.
	})

	// nginx-docker-runtime TC-S4: A-1 and A-43 are recomputed: 100 of 100 real-container joins
	// succeeded with every check true, the IPC and PID joins included
	// Owner WI 1.4. Type: unit. Requirements: CON-6, FR-11, OQ-3 (A-1, A-43; D-13).
	t.Run("A-1 and A-43", func(t *testing.T) {
		t.Skip("not implemented: nginx-docker-runtime TC-S4 (WI 1.4)")

		// Setup: The committed readbacks.
		// Steps:
		//   1. Recompute both verdicts.
		// Expected:
		//   - A-1 is `confirmed` when `joins`, `ok`, `hostname_ok`, `osrelease_ok` and `http_ok` are all
		//     `100`, `host_http` is `refused` (the negative control: the marker port is not reachable from
		//     the host's network namespace, so a joined dial that returns the marker was made inside the
		//     container's; review F17), `join_port` is an integer from 20000 to 29999 (WI 1.4 step 2), and
		//     there is no `error=` line. Otherwise `falsified`, with the error lines in the failure
		//     message. A `host_http` of `answered` is `falsified` with "the network check is vacuous: the
		//     host answers on the marker port".
		//   - A-43 is `confirmed` when `ipcns_ok` and `pidns_ok` are both `100`, no `error=` line names
		//     `setns-ipc` or `setns-pid`, and `confine.txt`'s `stand_ns_pid` and `stand_ns_ipc` equal
		//     `proc-master.txt`'s `ns_pid` and `ns_ipc`. Otherwise `falsified`, naming the key.
		//   - `proc-master.txt`'s `ns_pid` differs from `host_ns_pid`, so the equality of `stand_ns_pid` is
		//     not the host's namespace matching itself. An equal pair fails with "the PID check is vacuous:
		//     the container shares the host's PID namespace".
		//   - `container_hostname` is the 12-hex scrubbed placeholder (TC-S9), and `image_os_id` is
		//     non-empty.
		//   - Each recomputed verdict equals its README row and is `confirmed`.
	})

	// nginx-docker-runtime TC-S5: A-3 and A-4 are recomputed: /proc/self is ENOENT after the join,
	// resolves only under the setup procfs, and the setup procfs is
	// detached unseen
	// Owner WI 1.4. Type: unit. Requirements: FR-11 (D-7, D-13) (A-3, A-4).
	t.Run("A-3 and A-4", func(t *testing.T) {
		t.Skip("not implemented: nginx-docker-runtime TC-S5 (WI 1.4)")

		// Setup: The committed readbacks.
		// Steps:
		//   1. Recompute both verdicts.
		// Expected:
		//   - A-3 is `confirmed` when `pre_readlink_self` is `ENOENT` (the probe, a host-PID-namespace
		//     process, has no `/proc/self` in the container's procfs), `setup_readlink_self` is `ok`, and
		//     `nginx_t_exit` is `0` (the image's nginx, forked into the container's PID namespace, opened
		//     its error log through `/proc/self/fd/2`). Otherwise `falsified`, naming the key.
		//   - A-4 is `confirmed` when `setup_proc` and `setup_detach` are both `ok` (the setup procfs
		//     mounted, then detached, and `/proc` is the container's procfs again by `st_dev`),
		//     `ctr_mountinfo_before` equals `ctr_mountinfo_after`, and `host_mountinfo_before` equals
		//     `host_mountinfo_after`. The two pairs span `confine.txt` (WI 1.4 step 8), so the container
		//     never saw the setup procfs.
		//   - Each recomputed verdict equals its README row and is `confirmed`.
	})

	// nginx-docker-runtime TC-S6: A-27 and A-28 are recomputed: equal dev/ino, and the old fd still
	// reads what the tmpfs covers
	// Owner WI 1.4. Type: unit. Requirements: FR-11 (step 4), ASM-2 (A-27, A-28).
	t.Run("A-27 and A-28", func(t *testing.T) {
		t.Skip("not implemented: nginx-docker-runtime TC-S6 (WI 1.4)")

		// Setup: The committed readbacks.
		// Steps:
		//   1. Recompute both verdicts.
		// Expected:
		//   - A-27 is `confirmed` when `host_dev == ctr_dev` and `host_ino == ctr_ino`.
		//   - A-28 is `confirmed` when `fstatfs_magic` equals `TMPFS_MAGIC` (`unix.TMPFS_MAGIC` where the
		//     build has it, otherwise the constant `0x01021994` from `statfs(2)`, named in the test),
		//     `entries` is `default.conf,extra,nexus-spike-marker.conf` (the image's default site, the
		//     nested bind and the F17 marker site), `marker` is `ok`, the two container mountinfo hashes
		//     are equal, and `tree_before == tree_after`.
		//   - Each recomputed verdict equals its README row and is `confirmed`.
	})

	// nginx-docker-runtime TC-S7: The entry gates hold: every gated assumption is confirmed, and the
	// README verdict table is the recomputed one
	// Owner WI 1.4. Type: unit. Requirements: NFR-4, NFR-5 (supporting) (F5, D-13).
	t.Run("gates", func(t *testing.T) {
		t.Skip("not implemented: nginx-docker-runtime TC-S7 (WI 1.4)")

		// Setup: The test's gate table, transcribed from the architecture's "Entry gates from the contract
		// spike":
		//   - WI 2.3: A-7, A-9;
		//   - WI 4.1 (Phase 4): A-7, A-9;
		//   - WI 5.1: A-1, A-3, A-43;
		//   - WI 5.2: A-1, A-3, A-4, A-5, A-27, A-28, A-40, A-41, A-43, A-44, A-45 and A-47 `confirmed`,
		//     and A-46 `confirmed` or `not-exercised` (D-13; TC-S13).
		// Steps:
		//   1. Compare the README's verdict table with the verdicts of TC-S2 to TC-S6 and TC-S13.
		//   2. For each gate row, read its assumptions' recomputed verdicts.
		// Expected:
		//   - The README lists exactly A-1, A-3, A-4, A-5, A-7, A-9, A-27, A-28, A-40, A-41, A-43, A-44,
		//     A-45, A-46 and A-47, each once, and each README verdict equals the recomputed one. D-12's
		//     rows are gone: no README row names `minimalProc`, `procfs.txt` or `shadowCapAllow`.
		//   - Every gate row's assumptions are `confirmed`. A-46 alone may be `not-exercised`, and only
		//     when `env.txt`'s `apparmor` is not `Y` or `apparmor_profile` is empty or `unconfined`. A
		//     `not-exercised` A-46 is logged as "A-46 is owed: WI 6.2 must exercise it on a host with
		//     AppArmor, or record it owed".
		//   - A `falsified` one, or a `not-exercised` one other than A-46's, fails the test with "WI <n>
		//     may not start: <A-x> is <verdict>; the architect revises WI <n> first". The test is the T0
		//     recompute gate: `make check` fails while a readback is missing or a gated verdict is not
		//     `confirmed`.
	})

	// nginx-docker-runtime TC-S13: D-13 is recomputed: a stand-in forked by the shipped sequence is in
	// the container's PID and IPC namespaces and cgroup, holds the
	// master's capability set under no_new_privs and the filter, sees the
	// container's masked /proc, and cannot open a host block device; the
	// image's nginx -t passes
	// Owner WI 1.4. Type: unit. Requirements: FR-11, CON-6, OQ-3 (revised) (D-13; A-5, A-40, A-41, A-44, A-45, A-46, A-47, A-49).
	t.Run("D-13", func(t *testing.T) {
		t.Skip("not implemented: nginx-docker-runtime TC-S13 (WI 1.4)")

		// Setup:
		//   - The committed readbacks. The spike container is a default, unprivileged one. On one locked
		//     thread the probe ran Data Flow 6 steps 4.2, 4.3, 4.5 and 4.7 to 4.11 with its copies of the
		//     shipped functions (WI 1.4 step 6), and forked the image's own `sleep` as the stand-in and
		//     then the image's own `/usr/sbin/nginx -t`.
		//   - `cap_bnd`, `cap_eff` and `cap_last` are parsed from `proc-master.txt` (hex and decimal). They
		//     are the real-shape source of the expected values: nothing is typed in.
		//   - The module's toolchain is read from `go.mod` (`toolchain`, else `go`).
		// Steps:
		//   1. Recompute A-5, A-40, A-41, A-44, A-45, A-46 and A-47, each from its keys.
		//   2. Check `proc-master.txt`'s D-13 inputs.
		// Expected:
		//   - **Inputs.** `cap_bnd` lacks bit 21 (`CAP_SYS_ADMIN`) and bit 19 (`CAP_SYS_PTRACE`), and has
		//     `CAP_CHOWN`, `CAP_DAC_OVERRIDE`, `CAP_FOWNER`, `CAP_MKNOD` and `CAP_NET_BIND_SERVICE`. A
		//     privileged spike container fails with "the spike container is not a default one: A-5's
		//     narrowing would be vacuous". `cap_eff` equals `cap_bnd`. `cgroup` has at least one line.
		//     `process_label` is empty; otherwise the test fails naming A-49 ("the spike host labels
		//     containers: the docker shadow test refuses them").
		//   - **A-5** is `confirmed` when `narrow` is `ok`, `stand_cap_bnd`, `stand_cap_prm` and
		//     `stand_cap_eff` parsed as hex each equal `cap_bnd`, `stand_cap_inh` and `stand_cap_amb` are
		//     0, and `stand_nnp` is `1`.
		//   - **A-40** is `confirmed` when `stand_proc_pids` equals `ctr_pids` and contains
		//     `stand_ctr_pid`, `stand_core_pattern_wronly` is `EROFS` (Docker's read-only mask on
		//     `/proc/sys`), and `stand_ns_mnt` differs from `ns_mnt` (the private copy). A
		//     `stand_proc_pids` holding a PID outside `ctr_pids` is `falsified` with "the shadow's /proc
		//     lists a process outside the container".
		//   - **A-45** is `confirmed` when `cgroup_enter` is `ok`, `cgroup_match` is `true`, `stand_cgroup`
		//     equals `proc-master.txt`'s `cgroup`, `blk_dev` parses as `<name> <major>:<minor>`,
		//     `blk_open_outside` is `ok` and `blk_open_inside` is `EPERM`. A `blk_open_outside` other than
		//     `ok` is `falsified` with "the device check is vacuous: the node did not open outside the
		//     cgroup".
		//   - **A-47** is `confirmed` when `filter` is `ok`, `stand_seccomp` is `2`, `f_keyctl`,
		//     `f_unshare_userns` and `f_personality` are `EPERM`, `f_clone3` is `ENOSYS`, and
		//     `nginx_t_exit` is `0`.
		//   - **A-44** is `confirmed` when `stand_pid` is a positive integer (the fork under the filter
		//     succeeded) and `go_version` is the module's toolchain.
		//   - **A-46** is `confirmed` when `env.txt`'s `apparmor` is `Y`, `apparmor_profile` is neither
		//     empty nor `unconfined`, and `stand_apparmor` equals `proc-master.txt`'s `apparmor`. When
		//     `apparmor` is not `Y`, or the profile is empty or `unconfined`, it is `not-exercised`. With
		//     AppArmor on and a profile set, any other `stand_apparmor` is `falsified`.
		//   - **A-41** is `confirmed` when `nginx_t_exit` is `0` and `nginx_t_tail` contains `test is
		//     successful`. Otherwise `falsified`, with the tail in the message.
		//   - Each recomputed verdict equals its README row and is `confirmed` (A-46: `confirmed` or
		//     `not-exercised`). All of them are entry gates of WI 5.2 (TC-S7).
		//   - No key of D-12's `procfs.txt` (`proc_entries`, `post_proc1_root`, `post_proc_create`,
		//     `outside_proc_masks`, `shadow_cap_bnd`, `masked_paths`, `readonly_paths`) is read or expected
		//     anywhere.
		//   - **Negative control (through TC-S8's functions).** Each `confine.txt` defect of TC-S8 turns
		//     its named assumption `falsified` (or the A-46 `not-exercised` row into a TC-S7 failure). In
		//     particular the D-12-era posture (`stand_ns_pid` equal to `host_ns_pid`, with
		//     `stand_proc_pids` listing host PIDs), a fork that skipped the cgroup (`blk_open_inside=ok`),
		//     an unnarrowed thread (`stand_cap_bnd` with `CAP_SYS_ADMIN`) and an unfiltered thread
		//     (`stand_seccomp=0`) are each reported.
	})
}

// nginx-docker-runtime TC-S8: The recompute gate rejects defective readbacks (negative control)
// Owner WI 1.4. Type: unit. Requirements: NFR-4, CON-1 (F5, D-13).
func TestDockerSpikeGateRejectsDefects(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-S8 (WI 1.4)")

	// Setup: A copy of the committed spike directory in `t.TempDir()`. One subtest per defect, each
	// applied to a fresh copy:
	//   - a readback removed;
	//   - a blank `kernel` header in one file;
	//   - a README verdict changed from `confirmed` to `falsified`;
	//   - `proc-master.txt` `exe=/var/lib/docker/overlay2/x/merged/usr/sbin/nginx`;
	//   - `exec-pid.txt` `ns_pid` changed to `host_ns_pid`'s value, and separately `after_exit_code=0`,
	//     and separately `exec_path=/bin/sleep` with `exe=/usr/bin/sleep` (F30);
	//   - `join.txt` `ok=99` with one `error=setns-mnt EINVAL` line; separately `host_http=answered`;
	//     separately `ipcns_ok=99`; separately `pidns_ok=0` (A-43);
	//   - `confine.txt`, D-13, one subtest each, with the assumption the defect must falsify:
	//     - `pre_readlink_self=ok` (A-3);
	//     - `setup_detach=EBUSY` (A-4);
	//     - `stand_ns_pid` set to `proc-master.txt`'s `host_ns_pid` (A-43: the D-12-era posture, nginx
	//       exec'd on the joined thread instead of forked);
	//     - `stand_ns_ipc` set to a different inode (A-43);
	//     - `stand_proc_pids` with `1` and a PID absent from `ctr_pids` added (A-40: a `/proc` that
	//       lists host processes);
	//     - `stand_core_pattern_wronly=ok` (A-40: Docker's read-only mask lost);
	//     - `stand_ns_mnt` set to `ns_mnt` (A-40: no private copy);
	//     - `stand_cgroup` set to a host cgroup line (A-45);
	//     - `cgroup_match=false` (A-45);
	//     - `blk_open_inside=ok` (A-45: the device rules do not apply);
	//     - `blk_open_outside=EPERM` (A-45: "the device check is vacuous");
	//     - `stand_cap_bnd` with bit 21 (`CAP_SYS_ADMIN`) added (A-5);
	//     - `stand_cap_amb=0000000000000001` (A-5);
	//     - `stand_nnp=0` (A-5);
	//     - `stand_seccomp=0` (A-47);
	//     - `f_keyctl=ok`, and separately `f_clone3=EPERM` (A-47: glibc's `clone3` fallback needs
	//       `ENOSYS`), and separately `f_personality=ok` (A-47);
	//     - `stand_pid` removed (A-44);
	//     - `go_version` set to a toolchain other than the module's (A-44);
	//     - `stand_apparmor=unconfined` with `env.txt` `apparmor=Y` and
	//       `apparmor_profile=docker-default` (A-46);
	//     - `apparmor_profile=docker-default` with `env.txt` `apparmor=Y`, and the README's A-46 row
	//       `not-exercised` (TC-S7: `not-exercised` is allowed only without AppArmor);
	//     - `nginx_t_exit=1` (A-3, A-41 and A-47);
	//     - `process_label=system_u:system_r:svirt_lxc_net_t:s0:c1,c2` (A-49; TC-S13);
	//   - `devino.txt` `ctr_ino` incremented;
	//   - `tmpfs.txt` `entries=` (empty) and separately `ctr_mountinfo_after` changed;
	//   - a `procfs.txt` added beside the seven (TC-S1);
	//   - a non-placeholder 64-hex container ID added to `env.txt`, and separately to `confine.txt`'s
	//     `stand_cgroup` (the scrub of WI 1.4 covers the D-13 keys).
	// Steps:
	//   1. Run the same checks as TC-S1 to TC-S7, TC-S9 and TC-S13 on each copy, through the functions
	//     `TestDockerSpikeVerdicts` uses (called directly, not through `go test`).
	// Expected:
	//   - Every defect is reported, naming the file and the key, and, where a verdict changes, the
	//     assumption and the gated WI.
	//   - The unmodified copy passes. So a green `TestDockerSpikeVerdicts` is not vacuous.
}

// nginx-docker-runtime TC-S9: The spike directory is scrubbed (CON-1)
// Owner WI 1.4. Type: unit. Requirements: CON-1.
func TestDockerSpikeScrub(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-S9 (WI 1.4)")

	// Setup: The placeholder container ID is `strings.Repeat("0123456789abcdef", 4)` (64 hex, the same
	// placeholder as the WI 2.1 fixtures), and the placeholder hostname is its first 12 hex digits.
	// Steps:
	//   1. Scan every file.
	// Expected:
	//   - No IPv4 literal outside `127.0.0.0/8`, `0.0.0.0`, `192.0.2.0/24`, `198.51.100.0/24` and
	//     `203.0.113.0/24`, and no IPv6 literal other than `::`, `::1` and `2001:db8::/32`.
	//   - No hostname other than `example.com` and its subdomains, the container name `nginx`, the
	//     placeholder hostname, the image registry `docker.io` inside the image reference, and
	//     `github.com` inside a source URL in the README.
	//   - No `/Users/<name>` or `/home/<name>` path. The work directory appears only as `/srv/nginx`.
	//   - Every 64-hex string is the placeholder ID, and every 12-hex `container_hostname` is its
	//     prefix.
	//   - No email address (`\w@\w`).
	//   - The kernel, Engine and runc versions, the image digest, PIDs and namespace inode numbers are
	//     allowed (WI 1.4 keeps them).
}

// nginx-docker-runtime TC-S10: spike.sh is POSIX sh, plans by default, and refuses a rootless or
// remapped Engine with nothing started
// Owner WI 1.4. Type: integration. Requirements: CON-7, CON-1, NFR-4.
func TestDockerSpikeScript(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-S10 (WI 1.4)")

	// Setup:
	//   - A temp `PATH` directory with a stub `docker` script that appends its argv to a log and
	//     answers `docker info` with a configurable `SecurityOptions` (`name=seccomp,profile=builtin`,
	//     `name=rootless`, or `name=userns`).
	//   - `sh`, plus `dash` and `busybox` when installed (skipped with a reason when not).
	// Steps:
	//   1. Run `sh -n`, `dash -n` and `busybox sh -n` on the script, and `shellcheck -s sh` when
	//     installed.
	//   2. Apply the `posix_sh_test.go` forbidden-construct scan.
	//   3. Run `sh spike.sh --out <tmp>` (no `--yes`) with the rootful stub.
	//   4. Run `sh spike.sh --yes --out <tmp>` with the rootless stub, then with the userns stub.
	// Expected:
	//   - Steps 1 and 2 are clean. The first line is `#!/bin/sh`, and the SPDX header is present.
	//   - Step 3 prints the plan and exits 0. The stub's log has no `run`, `create`, `cp`, `exec` or
	//     `rm` call, and `<tmp>` is empty.
	//   - Step 4 exits 2 both times, with a message naming rootless or userns-remap. The stub's log has
	//     no `run` or `create` call, and `<tmp>` holds no readback.
}

// nginx-docker-runtime TC-S11: The probe builds as a static Linux binary, and go build and go vet
// skip it
// Owner WI 1.4. Type: integration. Requirements: CON-7, NFR-4.
func TestDockerSpikeProbeBuilds(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-S11 (WI 1.4)")

	// Setup: `go` on `PATH` (skipped with a reason under `-short`).
	// Steps:
	//   1. Build the probe with `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o
	//     <tmp>/probe ./internal/providers/nginx/testdata/docker/spike/probe`, and again with
	//     `GOARCH=arm64` (`shadowFilter` has a program for both, A-47).
	//   2. Read the binaries with `debug/elf`.
	//   3. Run `go list ./...` from the module root.
	// Expected:
	//   - Step 1 succeeds for both architectures.
	//   - Neither ELF has a `PT_INTERP` program header or a `DT_NEEDED` entry (the `STATICCHECK` rule).
	//   - Step 3 lists no package under `testdata/`, so `go build ./...` and `go vet ./...` skip the
	//     probe.
	//   - `probe/main.go` has the SPDX header and exactly the subcommands `hostdial`, `join`,
	//     `confine`, `devino`, `tmpfs` and `pidfd-kill` (a `switch` over `os.Args[1]`, read with
	//     `go/parser`). There is no `procfs` subcommand (D-12's).
}

// nginx-docker-runtime TC-118: The spike probe's join sequence is the one nsjoin_linux.go ships
// Owner WI 5.1. Type: unit. Requirements: CON-6, NFR-4 (F5, D-13).
func TestSpikeProbeJoinMatchesShipped(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-118 (WI 5.1)")

	// Setup: Both files, parsed with `go/parser` (portable).
	// Steps:
	//   1. List, in source order, the `unix.*` calls of the probe's join function and of
	//     `joinContainer`, with their flag arguments.
	//   2. Repeat on a planted copy of `joinContainer` without the `CLONE_NEWPID` setns, and on one
	//     with the IPC and PID setns calls after `Unshare(CLONE_NEWNS)`.
	// Expected:
	//   - The two ordered lists are equal: `Unshare(CLONE_FS)`, `Setns(…, CLONE_NEWNS)`, `Setns(…,
	//     CLONE_NEWNET)`, `Setns(…, CLONE_NEWUTS)`, `Setns(…, CLONE_NEWIPC)`, `Setns(…, CLONE_NEWPID)`,
	//     `Unshare(CLONE_NEWNS)`, `Mount("none", "/", "", MS_REC|MS_PRIVATE, "")`.
	//   - Neither list has a `Setns` with `CLONE_NEWUSER` or `CLONE_NEWCGROUP` (CON-5, A-45).
	//   - Each planted copy is reported, naming the missing or misplaced call.
	//   - The probe's doc comment says the sequence must stay identical to `nsjoin_linux.go`.
}

// nginx-docker-runtime TC-119: The spike probe's pidfd kill sequence is the one dockerexec_linux.go
// ships
// Owner WI 2.3. Type: unit. Requirements: ASM-6, NFR-4 (F5).
func TestSpikeProbeKillMatchesShipped(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-119 (WI 2.3)")

	// Setup: Both files, parsed with `go/parser` (portable: no build of either is needed).
	// Steps:
	//   1. List, in source order, the `unix.*` calls and the `/proc` path reads of the probe's kill
	//     function and of the shipped kill.
	// Expected:
	//   - The two ordered lists are equal: `PidfdOpen`, then the identity reads (`ns/pid`, `exe`,
	//     `cmdline`), then `PidfdSendSignal(…, SIGKILL)`.
	//   - The probe's doc comment says the sequence must stay identical to `dockerexec_linux.go`.
}

// nginx-docker-runtime TC-124: The spike probe's checks use a bounded on-thread dial and stoppable
// load goroutines
// Owner WI 1.4. Type: unit. Requirements: CON-6, NFR-4 (review F17; rules `custom-http-client-timeout`, `goroutine-exit-paths`).
func TestSpikeProbeDialAndGoroutineRules(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-124 (WI 1.4)")

	// Setup: The probe source, parsed with `go/parser` (portable).
	// Steps:
	//   1. List its imports, every `net.Dialer` composite literal, every `SetDeadline` call, and every
	//     `go` statement with the body of the function it starts.
	// Expected:
	//   - `net/http` is not imported.
	//   - Every `net.Dialer` literal sets a non-zero `Timeout`, and the function holding each `Dial`
	//     call also calls `SetDeadline` on the returned connection.
	//   - Every `go` statement in the load section starts a function whose loop has a `select` with a
	//     receive from a `stop` channel. The probe closes that channel, and waits on a
	//     `sync.WaitGroup`, before it writes `join.txt`.
	//   - A planted copy of the probe with an `http.Get`, and another with a `for { … }` load loop with
	//     no `stop` receive, are each reported (negative control).
}

// nginx-docker-runtime TC-125: The spike probe's D-13 sequences are the ones the shipped shadow
// child runs
// Owner WI 5.2. Type: unit. Requirements: CON-6, NFR-4, A-5, A-44, A-45, A-46, A-47 (D-13; the pattern of TC-118).
func TestSpikeProbeConfineMatchesShipped(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-125 (WI 5.2)")

	// Setup:
	//   - The files, parsed with `go/parser` (portable).
	//   - The functions compared, by name in both: `containerCgroups`, `setExecAppArmor`, `setupProc`,
	//     `enterCgroups`, `dropSetupProc`, `narrowCredentials`, `shadowFilter`, `installShadowFilter`,
	//     and the `ForkExec` call of `runNginxChild` (in the probe, the function that forks the
	//     stand-in and nginx).
	//   - The expected sequences are typed from the architecture's Data Flow 6 step 4 and A-47.
	// Steps:
	//   1. For each function except `shadowFilter`, list in source order every call to `unix.*`,
	//     `syscall.*` and `os.*`. Record each flag argument as the set of its `|`-joined identifiers,
	//     and each literal argument as written. Record the `ProcAttr` and `SysProcAttr` composite
	//     literal of the `ForkExec` call as its set of fields and values.
	//   2. For `shadowFilter`, list its rules as ordered `(syscall identifier, action, errno)` triples,
	//     its architecture constants, and the clone flag mask literal.
	//   3. Compare the probe's lists with the shipped ones, and both with the expected sequences.
	//   4. Repeat on planted copies in `t.TempDir()`.
	// Expected:
	//   - The lists are equal pairwise, and they are:
	//     - `setExecAppArmor`: a write of `exec <profile>` to `/proc/thread-self/attr/apparmor/exec`,
	//       falling back to `/proc/thread-self/attr/exec` on `ENOENT` of the file;
	//     - `setupProc`: a `statfs` of `/proc` (`PROC_SUPER_MAGIC` required) and its `st_dev`, then a
	//       `proc` mount on `/proc` with `MS_NOSUID|MS_NODEV|MS_NOEXEC`;
	//     - `enterCgroups`: per directory fd, `openat(fd, "cgroup.procs", O_WRONLY|O_CLOEXEC)`, a write
	//       of `getpid()`, closes, then a read of `/proc/self/cgroup`;
	//     - `dropSetupProc`: `umount2("/proc", MNT_DETACH)`, then a `stat` of `/proc` compared with the
	//       recorded `st_dev`;
	//     - `narrowCredentials`: `PR_SET_NO_NEW_PRIVS`, `PR_CAP_AMBIENT` with
	//       `PR_CAP_AMBIENT_CLEAR_ALL`, a loop from 0 to `capLast` calling `PR_CAPBSET_DROP` for each
	//       capability not in `capBnd`, then `Capset` (version 3) with effective and permitted `capBnd`
	//       and inheritable 0;
	//     - `installShadowFilter`: `seccomp(SECCOMP_SET_MODE_FILTER, 0, …)`, with flags `0` (no
	//       `SECCOMP_FILTER_FLAG_TSYNC`);
	//     - `shadowFilter`: the A-47 rules in order, `AUDIT_ARCH_X86_64` and `AUDIT_ARCH_AARCH64`, the
	//       x32 bit `0x40000000`, and the mask `0x7E020000`;
	//     - the `ForkExec` literal: `Dir: "/"`, `Files` of exactly fds 0, 1 and 2, and `Sys` with
	//       `Pdeathsig: SIGKILL` and no `UseCgroupFD`, `Cloneflags` or `Unshareflags`.
	//   - No D-12 function remains: neither file has `minimalProc` or `shadowCapAllow`.
	//   - **Negative control.** Each planted copy is reported, naming the function and the call:
	//     - `narrowCredentials` without `PR_SET_NO_NEW_PRIVS`;
	//     - `narrowCredentials` with a fixed allowlist `&` in the drop condition (D-12's);
	//     - `installShadowFilter` with `SECCOMP_FILTER_FLAG_TSYNC`;
	//     - `shadowFilter` without the `keyctl` rule, and separately with `clone3` given `EPERM`;
	//     - `dropSetupProc` with unmount flags `0` instead of `MNT_DETACH`;
	//     - `enterCgroups` opening `cgroup.procs` by an absolute path instead of `openat` on the
	//       directory fd;
	//     - the `ForkExec` literal with `Files` of 0 to 3, and separately with `UseCgroupFD: true`.
	//   - The probe's doc comment says the sequences must stay identical to `dockershadow_linux.go` and
	//     `shadowseccomp_linux.go`.
}
