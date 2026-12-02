// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package nginx

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The docker shadow's seccomp filter (D-13, A-47). The shadow nginx runs the
// image's own binary under the container's capability bounding set and
// no_new_privs; this deny-list closes what Docker's default profile denies
// that a root process with those capabilities could still reach: the kernel
// keyrings, userfaultfd, perf, BPF and io_uring, a new namespace, a
// personality that weakens ASLR, and every other architecture's syscall
// table. It is classic BPF over seccomp_data, built from unix.SockFilter
// values: no new module and no cgo (CON-6, FR-38).
//
// testdata/docker/spike/probe/main.go carries a copy of shadowFilter and
// installShadowFilter, run on a real container by WI 1.4; the two must stay
// identical (TC-125).

func bpfStmt(code uint16, k uint32) unix.SockFilter {
	return unix.SockFilter{Code: code, K: k}
}

func bpfJump(code uint16, k uint32, jt, jf uint8) unix.SockFilter {
	return unix.SockFilter{Code: code, Jt: jt, Jf: jf, K: k}
}

// seccomp_data offsets: nr at 0, arch at 4, args[0] at 16 (its low word on
// these little-endian architectures).
const (
	offNr   = 0
	offArch = 4
	offArg0 = 16
	// cloneNSMask is Docker's: CLONE_NEWNS, NEWCGROUP, NEWUTS, NEWIPC,
	// NEWUSER, NEWPID and NEWNET.
	cloneNSMask = 0x7E020000
	x32Bit      = 0x40000000
)

// shadowFilter is the deny-list cBPF program for the native architecture
// (AUDIT_ARCH_X86_64 on amd64, AUDIT_ARCH_AARCH64 on arm64). An error for any
// other GOARCH: the docker shadow test then refuses, naming the architecture.
// In order:
//  1. any other architecture, and on amd64 an x32 syscall number, kills the
//     process;
//  2. keyctl, add_key, request_key, userfaultfd, perf_event_open, bpf and the
//     three io_uring calls give EPERM;
//  3. clone3 gives ENOSYS, so libc falls back to clone, whose flags rule 4
//     can see (Docker's profile does the same);
//  4. clone and unshare with any flag of cloneNSMask give EPERM;
//  5. personality with a value other than Docker's allowed five gives EPERM;
//  6. everything else is allowed.
func shadowFilter() ([]unix.SockFilter, error) {
	var arch uint32
	switch runtime.GOARCH {
	case "amd64":
		arch = unix.AUDIT_ARCH_X86_64
	case "arm64":
		arch = unix.AUDIT_ARCH_AARCH64
	default:
		return nil, fmt.Errorf("no shadow seccomp filter for %s", runtime.GOARCH)
	}
	const (
		ld    = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
		jeq   = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
		jge   = unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K
		jset  = unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K
		ret   = unix.BPF_RET | unix.BPF_K
		kill  = unix.SECCOMP_RET_KILL_PROCESS
		allow = unix.SECCOMP_RET_ALLOW
		eperm = unix.SECCOMP_RET_ERRNO | (uint32(unix.EPERM) & unix.SECCOMP_RET_DATA)
		enosy = unix.SECCOMP_RET_ERRNO | (uint32(unix.ENOSYS) & unix.SECCOMP_RET_DATA)
	)
	p := []unix.SockFilter{
		bpfStmt(ld, offArch),
		bpfJump(jeq, arch, 1, 0),
		bpfStmt(ret, kill),
		bpfStmt(ld, offNr),
	}
	if runtime.GOARCH == "amd64" {
		p = append(p, bpfJump(jge, x32Bit, 0, 1), bpfStmt(ret, kill))
	}
	for _, nr := range []uint32{
		unix.SYS_KEYCTL, unix.SYS_ADD_KEY, unix.SYS_REQUEST_KEY, unix.SYS_USERFAULTFD,
		unix.SYS_PERF_EVENT_OPEN, unix.SYS_BPF,
		unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER,
	} {
		p = append(p, bpfJump(jeq, nr, 0, 1), bpfStmt(ret, eperm))
	}
	p = append(p, bpfJump(jeq, unix.SYS_CLONE3, 0, 1), bpfStmt(ret, enosy))
	for _, nr := range []uint32{unix.SYS_CLONE, unix.SYS_UNSHARE} {
		p = append(p,
			bpfJump(jeq, nr, 0, 4),
			bpfStmt(ld, offArg0),
			bpfJump(jset, cloneNSMask, 0, 1),
			bpfStmt(ret, eperm),
			bpfStmt(ret, allow),
		)
	}
	p = append(p,
		bpfJump(jeq, unix.SYS_PERSONALITY, 0, 8),
		bpfStmt(ld, offArg0),
		bpfJump(jeq, 0x0, 5, 0),
		bpfJump(jeq, 0x8, 4, 0),
		bpfJump(jeq, 0x20000, 3, 0),
		bpfJump(jeq, 0x20008, 2, 0),
		bpfJump(jeq, 0xffffffff, 1, 0),
		bpfStmt(ret, eperm),
		bpfStmt(ret, allow),
		bpfStmt(ret, allow),
	)
	return p, nil
}

// installShadowFilter loads it on the calling thread: seccomp(2)
// SECCOMP_SET_MODE_FILTER, flags 0 (no TSYNC). no_new_privs must already be set.
func installShadowFilter() error {
	prog, err := shadowFilter()
	if err != nil {
		return err
	}
	fprog := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	_, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&fprog)))
	runtime.KeepAlive(prog)
	if errno != 0 {
		return errno
	}
	return nil
}
