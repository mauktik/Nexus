// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// Stubs of planning/nginx-docker-runtime/test-cases.md TC-S1, TC-S2, TC-S3, TC-S4, TC-S5, TC-S6,
// TC-S7, TC-S8, TC-S9, TC-S10, TC-S11, TC-S13, TC-118, TC-119, TC-124, TC-125.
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
		//     `procfs.txt`, `devino.txt` and `tmpfs.txt`.
		//   2. Read the README's provenance table.
		// Expected:
		//   - All seven files exist, and every one has all seven header keys with non-empty values.
		//     `host-kind` is `harness-nested` or `real-host`.
		//   - Each file has exactly one README row, and the row's values equal its header's.
		//   - `env.txt`'s `security_options` contains neither `name=rootless` nor `name=userns`, and its
		//     `runc` is non-empty (the spike ran on a rootful Engine with runc).
		//   - Every file's `image-digest` is the same, and equals `env.txt`'s `image_digest`.
	})

	// nginx-docker-runtime TC-S2: A-7 is recomputed: the host reads the in-container exe path, for the
	// master and for an exec'd process
	// Owner WI 1.4. Type: unit. Requirements: FR-9, ASM-3, NFR-4 (A-7, F13).
	t.Run("A-7", func(t *testing.T) {
		t.Skip("not implemented: nginx-docker-runtime TC-S2 (WI 1.4)")

		// Setup: The committed readbacks.
		// Steps:
		//   1. Recompute the verdict from the two files.
		// Expected:
		//   - `confirmed` when `proc-master.txt`'s `exe` is `/usr/sbin/nginx` or `/usr/sbin/nginx
		//     (deleted)`, and `exec-pid.txt`'s `exe` equals its `exec_path` (or that path with `
		//     (deleted)`). Otherwise `falsified`.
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

	// nginx-docker-runtime TC-S4: A-1 is recomputed: 100 of 100 real-container joins succeeded with
	// every check true
	// Owner WI 1.4. Type: unit. Requirements: CON-6, FR-11, OQ-3 (A-1).
	t.Run("A-1", func(t *testing.T) {
		t.Skip("not implemented: nginx-docker-runtime TC-S4 (WI 1.4)")

		// Setup: The committed readback.
		// Steps:
		//   1. Recompute the verdict.
		// Expected:
		//   - `confirmed` when `joins`, `ok`, `hostname_ok`, `osrelease_ok` and `http_ok` are all `100`,
		//     `host_http` is `refused` (the negative control: the marker port is not reachable from the
		//     host's network namespace, so a joined dial that returns the marker was made inside the
		//     container's; review F17), `join_port` is an integer from 20000 to 29999 (WI 1.4 step 2), and
		//     there is no `error=` line. Otherwise `falsified`, with the error lines in the failure
		//     message. A `host_http` of `answered` is `falsified` with "the network check is vacuous: the
		//     host answers on the marker port".
		//   - `container_hostname` is the 12-hex scrubbed placeholder (TC-S9), and `image_os_id` is
		//     non-empty.
		//   - The recomputed verdict equals the README's A-1 row and is `confirmed`.
	})

	// nginx-docker-runtime TC-S5: A-3 and A-4 are recomputed: /proc/self is ENOENT until the minimal
	// /proc, which the container never sees
	// Owner WI 1.4. Type: unit. Requirements: FR-11 (D-7, D-12) (A-3, A-4).
	t.Run("A-3 and A-4", func(t *testing.T) {
		t.Skip("not implemented: nginx-docker-runtime TC-S5 (WI 1.4)")

		// Setup: The committed readbacks.
		// Steps:
		//   1. Recompute both verdicts.
		// Expected:
		//   - A-3 is `confirmed` when `pre_readlink_self` and `pre_open_errorlog` are both `ENOENT`, and
		//     `post_readlink_self` and `post_open_errorlog` are both `ok`, after the minimal `/proc`.
		//   - A-4 is `confirmed` when `mount_proc` is `ok`, which means every sub-step of the
		//     minimal-`/proc` build succeeded: the tmpfs, the staging procfs, the bind, the links, the
		//     detach and the read-only remount (Data Flow 6 step 4.3). Also, `ctr_mountinfo_before` equals
		//     `ctr_mountinfo_after`, and `host_mountinfo_before` equals `host_mountinfo_after`.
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
	// Owner WI 1.4. Type: unit. Requirements: NFR-4, NFR-5 (supporting) (F5).
	t.Run("gates", func(t *testing.T) {
		t.Skip("not implemented: nginx-docker-runtime TC-S7 (WI 1.4)")

		// Setup: The test's gate table, transcribed from the architecture's "Entry gates from the contract
		// spike":
		//   - WI 2.3: A-7, A-9;
		//   - WI 4.1 (Phase 4): A-7, A-9;
		//   - WI 5.1: A-1, A-3;
		//   - WI 5.2: A-1, A-3, A-4, A-27, A-28, A-40 and A-41 (D-12, review F16; TC-S13).
		// Steps:
		//   1. Compare the README's verdict table with the verdicts of TC-S2 to TC-S6 and TC-S13.
		//   2. For each gate row, read its assumptions' recomputed verdicts.
		// Expected:
		//   - The README lists exactly A-1, A-3, A-4, A-7, A-9, A-27, A-28, A-40 and A-41, each once, and
		//     each README verdict equals the recomputed one.
		//   - Every gate row's assumptions are `confirmed`. A `falsified` one fails the test with "WI <n>
		//     may not start: <A-x> is falsified; the architect revises WI <n> first". The test is the T0
		//     recompute gate: `make check` fails while a readback is missing or a gated verdict is not
		//     `confirmed`.
	})

	// nginx-docker-runtime TC-S13: D-12 is recomputed: the minimal /proc holds only the probe's own
	// process, the masks outside /proc stay, and the image's nginx -t
	// passes under the narrowed credentials
	// Owner WI 1.4. Type: unit. Requirements: FR-11, CON-6, A-5 (review F16, D-12; A-40, A-41).
	t.Run("A-40 and A-41", func(t *testing.T) {
		t.Skip("not implemented: nginx-docker-runtime TC-S13 (WI 1.4)")

		// Setup:
		//   - The committed readbacks. The spike container is a default, unprivileged one. On one joined
		//     thread the probe ran `minimalProc(getpid())`, the exact sequence of Data Flow 6 step 4.3,
		//     then took the D-12 readbacks, narrowed its credentials as step 4.7 does, and exec'd the
		//     image's own `/usr/sbin/nginx -t` (WI 1.4 step 6).
		//   - `allow` is a test-local literal typed from the architecture's `shadowCapAllow`:
		//     `1<<unix.CAP_CHOWN | 1<<unix.CAP_DAC_OVERRIDE | 1<<unix.CAP_FOWNER |
		//     1<<unix.CAP_NET_BIND_SERVICE`. WI 1.4 lands before WI 5.2's constant exists, and TC-125
		//     checks that the probe and the shipped constant name the same four.
		//   - `want = cap_bnd & allow`, with `cap_bnd` parsed as hex from `proc-master.txt`.
		// Steps:
		//   1. Recompute A-40 and A-41.
		// Expected:
		//   - A-40 is `confirmed` when all of these hold, otherwise `falsified` naming the key:
		//     - `proc_entries` is exactly `<probe_pid>`, `self` and `thread-self`. Any other entry, a host
		//       PID such as `1` among them, is `falsified` with "the shadow's /proc lists another process";
		//     - `post_core_pattern_wronly`, `post_sysrq_wronly` and `post_proc1_root` are `ENOENT`, and
		//       `post_proc_create` is `EROFS`. The probe is full root in the initial user namespace with
		//       every capability, so these values can come only from the minimal `/proc`, never from a
		//       permission check. An `EROFS` for `post_core_pattern_wronly` or `post_sysrq_wronly` is what
		//       the rejected mask replay gives, and it is `falsified`;
		//     - `masked_paths` contains `/proc/kcore`, `/proc/keys` and `/proc/timer_list`, and
		//       `readonly_paths` contains `/proc/sys` and `/proc/sysrq-trigger`. So the lists came from a
		//       real default inspect, not an empty or privileged one;
		//     - `outside_proc_masks` has exactly one entry for each entry of the two lists that is not
		//       under `/proc/`, in list order, and at least one (Docker's default `MaskedPaths` holds
		//       `/sys/firmware`). No entry is `exposed`;
		//     - `shadow_cap_bnd`, parsed as hex, equals `want`, and its `CAP_SYS_ADMIN` and
		//       `CAP_SYS_PTRACE` bits are clear.
		//   - A-41 is `confirmed` when `nginx_t_exit` is `0` and `nginx_t_tail` contains `test is
		//     successful`. Otherwise `falsified`, with the tail in the message.
		//   - Each recomputed verdict equals its README row (`A-40`, `A-41`) and is `confirmed`. Both are
		//     entry gates of WI 5.2 (TC-S7).
		//   - The two lists, parsed, equal the `HostConfig.MaskedPaths` and `HostConfig.ReadonlyPaths` of
		//     the captured running-container inspect fixture of WI 2.1, in order. That fixture is the
		//     real-shape source of TC-120's `mask-replay` control. If the capture's Engine differs from the
		//     spike's, the test logs both Engine versions and compares only the `/proc` entries.
		//   - **Negative control (through TC-S8's functions).** Each of these edits of `procfs.txt` turns
		//     A-40 or A-41 `falsified`, naming the key: `proc_entries` with `1` added (a `/proc` that lists
		//     host PIDs); `post_proc1_root=ok`; `post_core_pattern_wronly=EROFS` (the mask replay); one
		//     `outside_proc_masks` entry set to `exposed`; `shadow_cap_bnd` set to `cap_bnd` unnarrowed
		//     with bit 21 (`CAP_SYS_ADMIN`) added, and separately with bit 19 (`CAP_SYS_PTRACE`) added; and
		//     `nginx_t_exit=1`.
	})
}

// nginx-docker-runtime TC-S8: The recompute gate rejects defective readbacks (negative control)
// Owner WI 1.4. Type: unit. Requirements: NFR-4, CON-1 (F5).
func TestDockerSpikeGateRejectsDefects(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-S8 (WI 1.4)")

	// Setup: A copy of the committed spike directory in `t.TempDir()`. One subtest per defect, each
	// applied to a fresh copy:
	//   - a readback removed;
	//   - a blank `kernel` header in one file;
	//   - a README verdict changed from `confirmed` to `falsified`;
	//   - `proc-master.txt` `exe=/var/lib/docker/overlay2/x/merged/usr/sbin/nginx`;
	//   - `exec-pid.txt` `ns_pid` changed to `host_ns_pid`'s value, and separately `after_exit_code=0`;
	//   - `join.txt` `ok=99` with one `error=setns-mnt EINVAL` line, and separately
	//     `host_http=answered`;
	//   - `procfs.txt`, D-12, one subtest each: `proc_entries` with `1` added; `post_proc1_root=ok`;
	//     `post_core_pattern_wronly=EROFS`; `post_proc_create=ENOENT`; one `outside_proc_masks` entry
	//     set to `exposed`; `shadow_cap_bnd` with bit 21 (`CAP_SYS_ADMIN`) set; `shadow_cap_bnd` with
	//     bit 19 (`CAP_SYS_PTRACE`) set; `readonly_paths` without `/proc/sys`; and `nginx_t_exit=1`;
	//   - `procfs.txt` `pre_readlink_self=ok`;
	//   - `devino.txt` `ctr_ino` incremented;
	//   - `tmpfs.txt` `entries=` (empty) and separately `ctr_mountinfo_after` changed;
	//   - a non-placeholder 64-hex container ID added to `env.txt`.
	// Steps:
	//   1. Run the same checks as TC-S1 to TC-S7 and TC-S9 on each copy, through the functions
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
	//     <tmp>/probe ./internal/providers/nginx/testdata/docker/spike/probe`.
	//   2. Read the binary with `debug/elf`.
	//   3. Run `go list ./...` from the module root.
	// Expected:
	//   - Step 1 succeeds.
	//   - The ELF has no `PT_INTERP` program header and no `DT_NEEDED` entry (the `STATICCHECK` rule).
	//   - Step 3 lists no package under `testdata/`, so `go build ./...` and `go vet ./...` skip the
	//     probe.
	//   - `probe/main.go` has the SPDX header and the subcommands `hostdial`, `join`, `procfs`,
	//     `devino`, `tmpfs` and `pidfd-kill` (a `switch` over `os.Args[1]`, read with `go/parser`).
}

// nginx-docker-runtime TC-118: The spike probe's join sequence is the one nsjoin_linux.go ships
// Owner WI 5.1. Type: unit. Requirements: CON-6, NFR-4 (F5).
func TestSpikeProbeJoinMatchesShipped(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-118 (WI 5.1)")

	// Setup: Both files, parsed with `go/parser` (portable).
	// Steps:
	//   1. List, in source order, the `unix.*` calls of the probe's join function and of
	//     `joinContainer`, with their flag arguments.
	// Expected:
	//   - The two ordered lists are equal: `Unshare(CLONE_FS)`, `Setns(…, CLONE_NEWNS)`, `Setns(…,
	//     CLONE_NEWNET)`, `Setns(…, CLONE_NEWUTS)`, `Unshare(CLONE_NEWNS)`, `Mount("none", "/", "",
	//     MS_REC|MS_PRIVATE, "")`.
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

// nginx-docker-runtime TC-125: The spike probe's minimal-/proc and credential sequences are the
// ones the shipped shadow child runs
// Owner WI 5.2. Type: unit. Requirements: CON-6, NFR-4, A-5 (review F16, D-12; the pattern of TC-118).
func TestSpikeProbeMinimalProcMatchesShipped(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-125 (WI 5.2)")

	// Setup:
	//   - Both files, parsed with `go/parser` (portable).
	//   - In each file, the minimal-`/proc` function is the one named `minimalProc` (WI 1.4 step 6 runs
	//     `minimalProc(getpid())`). The credential function is the one that holds the `PR_CAPBSET_DROP`
	//     call.
	//   - The expected sequence is typed from the architecture's Data Flow 6 steps 4.3 and 4.7.
	// Steps:
	//   1. For each function, list in source order every call to `unix.*`, `os.Mkdir`, `os.Symlink`,
	//     `os.Remove`, `os.ReadDir` and `os.Readlink`. Record each flag argument as the set of its
	//     `|`-joined identifiers, and each literal argument as written.
	//   2. Compare the probe's lists with the shipped ones, and both with the expected sequence.
	//   3. Repeat on planted copies in `t.TempDir()`.
	// Expected:
	//   - The two `minimalProc` lists are equal, and they are, in order:
	//     1. a `tmpfs` mount on `/proc` with `MS_NOSUID|MS_NODEV|MS_NOEXEC` and data
	//       `size=64k,mode=0555`;
	//     2. a mkdir of `/proc/.nexus-stage`, mode `0500`;
	//     3. a `proc` mount on it with `MS_NOSUID|MS_NODEV|MS_NOEXEC`;
	//     4. a mkdir of `/proc/<pid>`, mode `0555`;
	//     5. an `MS_BIND` mount of `/proc/.nexus-stage/<pid>` on it;
	//     6. the symlinks `/proc/self` → `<pid>` and `/proc/thread-self` → `<pid>/task/<pid>`;
	//     7. an unmount of `/proc/.nexus-stage` with `MNT_DETACH`, then its removal;
	//     8. a remount of `/proc` with `MS_REMOUNT|MS_BIND|MS_RDONLY|MS_NOSUID|MS_NODEV|MS_NOEXEC`;
	//     9. the final check, a readdir of `/proc` and a readlink of `/proc/self`, after which a
	//       mismatch returns a non-nil error.
	//   - The two credential lists are equal: `PR_SET_NO_NEW_PRIVS`, `PR_CAP_AMBIENT` with
	//     `PR_CAP_AMBIENT_CLEAR_ALL`, a `Capset` with inheritable 0, then a loop from 0 to `capLast`
	//     that calls `PR_CAPBSET_DROP` for each capability not in `capBnd & <allowlist>`.
	//   - The probe's allowlist expression and the shipped `shadowCapAllow` name the same set of
	//     `unix.CAP_*` identifiers: exactly `CAP_CHOWN`, `CAP_DAC_OVERRIDE`, `CAP_FOWNER` and
	//     `CAP_NET_BIND_SERVICE`.
	//   - In neither file does `minimalProc` mount `proc` anywhere but `/proc/.nexus-stage`.
	//   - **Negative control.** Each planted copy is reported, naming the call:
	//     - `minimalProc` without the read-only remount;
	//     - with the unmount flags `0` instead of `MNT_DETACH`;
	//     - with `proc` mounted on `/proc` directly (the design before D-12);
	//     - without the final readdir check;
	//     - an allowlist with `CAP_SYS_PTRACE` added;
	//     - an allowlist with `CAP_SYS_ADMIN` added.
	//   - The probe's doc comment says both sequences must stay identical to `dockershadow_linux.go`.
}
