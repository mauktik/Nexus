// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// Stubs of planning/nginx-docker-runtime/test-cases.md TC-126, TC-127.
// Owner work items: 5.2. Each test's body comment is the case's
// Setup, Steps and Expected; the owning developer writes the
// test from it once the symbols it names exist and deletes the t.Skip
// line. An un-skipped passing test is the GREEN signal (test-strategy.md,
// RED Stub Style).

package nginx

import "testing"

// nginx-docker-runtime TC-126: shadowFilter denies exactly A-47's calls on the native architecture,
// and kills every other architecture
// Owner WI 5.2. Type: integration (T0-linux). Requirements: FR-11, CON-6, OQ-3 (revised) (D-13, A-47; review F28).
func TestShadowFilterRules(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-126 (WI 5.2)")

	// Setup:
	//   - **The table, over the program.** `cbpfRun(prog, data)` is a test-local classic-BPF
	//     interpreter over `seccomp_data` (`nr`, `arch`, `instruction_pointer`, `args[6]`,
	//     little-endian). It models exactly `BPF_LD|BPF_W|BPF_ABS`, `BPF_JMP|BPF_JA`,
	//     `BPF_JMP|{BPF_JEQ,BPF_JGT,BPF_JGE,BPF_JSET}|BPF_K`, `BPF_ALU|BPF_AND|BPF_K` and
	//     `BPF_RET|BPF_K`. Any other opcode fails the test, naming it ("the interpreter does not model
	//     opcode X: extend it, do not skip it"). It also checks the kernel's static rules: at most 4096
	//     instructions, every jump in range, every path ending in a return. The syscall numbers come
	//     from `golang.org/x/sys/unix` (`SYS_KEYCTL` and so on) for the build's `GOARCH`, and the
	//     architecture constants from `unix.AUDIT_ARCH_*`.
	//   - The rows, for the native architecture (`AUDIT_ARCH_X86_64` on amd64, `AUDIT_ARCH_AARCH64` on
	//     arm64):
	//     - `keyctl`, `add_key`, `request_key`, `userfaultfd`, `perf_event_open`, `bpf`,
	//       `io_uring_setup`, `io_uring_enter` and `io_uring_register`: `SECCOMP_RET_ERRNO|EPERM`;
	//     - `clone3`: `SECCOMP_RET_ERRNO|ENOSYS`;
	//     - `clone` and `unshare` with `args[0]` each of `CLONE_NEWNS`, `CLONE_NEWCGROUP`,
	//       `CLONE_NEWUTS`, `CLONE_NEWIPC`, `CLONE_NEWUSER`, `CLONE_NEWPID` and `CLONE_NEWNET`, alone
	//       and or'd with `SIGCHLD`: `ERRNO|EPERM`;
	//     - `clone` with Go's fork flags `CLONE_VM|CLONE_VFORK|SIGCHLD`, and with glibc's thread flags
	//       (`CLONE_VM|CLONE_FS|CLONE_FILES|CLONE_SIGHAND|CLONE_THREAD|CLONE_SYSVSEM|CLONE_SETTLS|CLONE_PARENT_SETTID|CLONE_CHILD_CLEARTID`),
	//       and `unshare` with `CLONE_FS` and with `CLONE_FILES`: `SECCOMP_RET_ALLOW`;
	//     - `personality` with `0`, `0x8`, `0x20000`, `0x20008` and `0xffffffff`: `ALLOW`; with
	//       `0x0040000` (`ADDR_NO_RANDOMIZE`) and `0x0400000` (`READ_IMPLIES_EXEC`): `ERRNO|EPERM`;
	//     - `getpid`, `read`, `write`, `openat`, `execve`, `wait4`, `mount`, `setns` and `prctl`:
	//       `ALLOW`;
	//     - `getpid` with `arch` `AUDIT_ARCH_I386` (on amd64) or `AUDIT_ARCH_ARM` (on arm64):
	//       `SECCOMP_RET_KILL_PROCESS`;
	//     - on amd64, `getpid`'s number with the x32 bit `0x40000000` set, native `arch`:
	//       `KILL_PROCESS`.
	//   - **Weaker programs (negative control).** A test-local assembler builds programs from a rule
	//     list in the same shape. Five weaker programs are built: allow-all (`RET ALLOW` alone); A-47
	//     without the `keyctl` rule; without the x32 check; with the clone mask `0x7E000000` (no
	//     `CLONE_NEWNS`); and with `clone3` given `EPERM` (glibc's fallback to `clone` needs `ENOSYS`).
	// Steps:
	//   1. Run every row through `cbpfRun(shadowFilter())`.
	//   2. Run the same rows through each weaker program.
	//   3. **Live.** On a fresh goroutine that calls `runtime.LockOSThread()` and exits without
	//     unlocking: `prctl(PR_SET_NO_NEW_PRIVS, 1)`, `installShadowFilter()`, then
	//     `keyctl(KEYCTL_GET_KEYRING_ID, KEY_SPEC_USER_KEYRING, 0)`, `add_key` of a `user` key,
	//     `unshare(CLONE_NEWUSER)`, a raw `clone3` with an invalid size,
	//     `personality(ADDR_NO_RANDOMIZE)`, `personality(0xffffffff)`, `userfaultfd(0)`,
	//     `io_uring_setup(0, nil)` and `getpid()`. Record `/proc/self/task/<tid>/status` `Seccomp` for
	//     that thread and for the test's own goroutine's thread.
	//   4. **Live negative control.** The same calls on a fresh locked goroutine with no filter, run
	//     through the same check function.
	//   5. On a fresh locked goroutine without `no_new_privs`, call `installShadowFilter()` (skipped
	//     with a reason when the test runs as root, since root's `CAP_SYS_ADMIN` permits the load).
	// Expected:
	//   - Step 1: every row gives its action. The program passes the static rules.
	//   - Step 2: each weaker program is reported for exactly the rows it weakens (allow-all for every
	//     deny and kill row; the others for `keyctl`, the x32 row, `clone(CLONE_NEWNS)` and
	//     `unshare(CLONE_NEWNS)`, and `clone3`), naming the row and the action it gave.
	//   - Step 3: `keyctl`, `add_key`, `unshare(CLONE_NEWUSER)`, `personality(ADDR_NO_RANDOMIZE)`,
	//     `userfaultfd` and `io_uring_setup` give `EPERM`, `clone3` gives `ENOSYS`, and
	//     `personality(0xffffffff)` and `getpid` succeed. The filtered thread's `Seccomp` is 2. The
	//     test goroutine's thread's `Seccomp` is 0: the filter was loaded without `TSYNC`, on that
	//     thread only.
	//   - Step 4 is reported for at least `keyctl` (not `EPERM`), `clone3` (`EINVAL`, not `ENOSYS`) and
	//     `personality` (it succeeds). Calls whose unfiltered result depends on the host
	//     (`unshare(CLONE_NEWUSER)`, `io_uring_setup` and `userfaultfd` under sysctls) are named in the
	//     test as excluded from the control's required list.
	//   - Step 5 fails with `EACCES`, so the order of Data Flow 6 steps 4.9 and 4.10 (`no_new_privs`
	//     first) is load-bearing for an unprivileged load.
}

// nginx-docker-runtime TC-127: syscall.ForkExec with runNginxChild's attributes works under the
// filter, and runNginxChild relays nginx's exit
// Owner WI 5.2. Type: integration (T0-linux). Requirements: FR-11, CON-6 (D-13, A-2, A-44, A-47, A-48).
func TestForkExecUnderShadowFilter(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-127 (WI 5.2)")

	// Setup:
	//   - Each step runs on a fresh goroutine that calls `runtime.LockOSThread()`, sets `no_new_privs`,
	//     calls `installShadowFilter()`, and exits without unlocking.
	//   - The attributes are `runNginxChild`'s: `Dir: "/"`, `Env: nginxEnv()`, `Files: [0, 1, 2]` (a
	//     pipe the test reads as 1 and 2), `Sys: &SysProcAttr{Pdeathsig: SIGKILL}`.
	//   - A temp script `killself` (`#!/bin/sh` then `kill -KILL $$`), mode 0755.
	// Steps:
	//   1. `syscall.ForkExec("/bin/true", ["true"], attrs)`, then `Wait4`.
	//   2. `syscall.ForkExec("/bin/sleep", ["sleep", "30"], attrs)`. Read the child's
	//     `/proc/<pid>/status` `NoNewPrivs` and `Seccomp`, then `SIGKILL` and reap it.
	//   3. `runNginxChild("/bin/true", status)`, `runNginxChild("/bin/false", status)` and
	//     `runNginxChild(<killself>, status)`, each with a pipe as `status`.
	//   4. **Negative control.** As step 1, with `Sys.UseCgroupFD: true` and `CgroupFD` an
	//     `O_RDONLY|O_DIRECTORY` fd of `/sys/fs/cgroup`, which makes Go fork with `clone3`.
	// Expected:
	//   - Step 1 forks, and the child exits 0. The fork uses the legacy `clone` that the filter allows
	//     (A-44): this case fails if a Go upgrade moves `forkExec` to `clone3`.
	//   - Step 2's child has `NoNewPrivs` 1 and `Seccomp` 2: the fork inherits the thread's filter and
	//     `no_new_privs` (A-2).
	//   - Step 3: `/bin/true` gives exit code 0 and `/bin/false` exit code 1, with `exec` the last
	//     status line; `killself` gives an error and the status line `error the shadow nginx -t was
	//     killed by signal SIGKILL` (or its number, as the architecture's text fixes it), with no
	//     zombie left (`Wait4` reaped it on every path).
	//   - Step 4's `ForkExec` fails with `ENOSYS`. So the check bites on a `clone3` fork, which is also
	//     why `CLONE_INTO_CGROUP` is not used (A-45).
}
