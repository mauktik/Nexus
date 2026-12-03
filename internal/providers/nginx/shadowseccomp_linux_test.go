// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// planning/nginx-docker-runtime/test-cases.md TC-126, TC-127 and TC-136
// (WI 5.2): the docker shadow's seccomp filter, nginx's fork under it, and
// the child's SIGTERM guard. None needs root: no_new_privs makes the filter
// load unprivileged, and the guard's scenarios run no namespace step.

package nginx

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// ---- TC-126: the filter's rules ----

// seccompData is the kernel's struct seccomp_data, little-endian.
type seccompData struct {
	nr   uint32
	arch uint32
	ip   uint64
	args [6]uint64
}

func (d seccompData) bytes() []byte {
	b := make([]byte, 64)
	binary.LittleEndian.PutUint32(b[0:], d.nr)
	binary.LittleEndian.PutUint32(b[4:], d.arch)
	binary.LittleEndian.PutUint64(b[8:], d.ip)
	for i, a := range d.args {
		binary.LittleEndian.PutUint64(b[16+8*i:], a)
	}
	return b
}

// cbpfStatic checks the kernel's static rules for a seccomp program: at
// most 4096 instructions, every jump in range, every path ending in a
// return (classic BPF jumps only forward, so a fall-through past the end is
// the only other way out).
func cbpfStatic(prog []unix.SockFilter) error {
	if len(prog) == 0 || len(prog) > 4096 {
		return fmt.Errorf("%d instructions, not 1 to 4096", len(prog))
	}
	for i, in := range prog {
		switch {
		case in.Code&0x07 == unix.BPF_RET:
		case in.Code == unix.BPF_JMP|unix.BPF_JA:
			if i+1+int(in.K) >= len(prog) {
				return fmt.Errorf("instruction %d jumps out of range", i)
			}
		case in.Code&0x07 == unix.BPF_JMP:
			if i+1+int(in.Jt) >= len(prog) || i+1+int(in.Jf) >= len(prog) {
				return fmt.Errorf("instruction %d jumps out of range", i)
			}
		default:
			if i+1 >= len(prog) {
				return fmt.Errorf("instruction %d falls through past the end", i)
			}
		}
	}
	return nil
}

// cbpfRun interprets a classic-BPF seccomp program over d. It models exactly
// the opcodes a deny list needs; any other fails, naming it.
func cbpfRun(prog []unix.SockFilter, d seccompData) (uint32, error) {
	if err := cbpfStatic(prog); err != nil {
		return 0, err
	}
	data := d.bytes()
	var a uint32
	for pc := 0; pc < len(prog); pc++ {
		in := prog[pc]
		switch in.Code {
		case unix.BPF_LD | unix.BPF_W | unix.BPF_ABS:
			if in.K%4 != 0 || in.K+4 > uint32(len(data)) {
				return 0, fmt.Errorf("instruction %d loads at offset %d", pc, in.K)
			}
			a = binary.LittleEndian.Uint32(data[in.K:])
		case unix.BPF_JMP | unix.BPF_JA:
			pc += int(in.K)
		case unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, unix.BPF_JMP | unix.BPF_JGT | unix.BPF_K,
			unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K:
			var ok bool
			switch in.Code &^ (unix.BPF_JMP | unix.BPF_K) {
			case unix.BPF_JEQ:
				ok = a == in.K
			case unix.BPF_JGT:
				ok = a > in.K
			case unix.BPF_JGE:
				ok = a >= in.K
			case unix.BPF_JSET:
				ok = a&in.K != 0
			}
			if ok {
				pc += int(in.Jt)
			} else {
				pc += int(in.Jf)
			}
		case unix.BPF_ALU | unix.BPF_AND | unix.BPF_K:
			a &= in.K
		case unix.BPF_RET | unix.BPF_K:
			return in.K, nil
		default:
			return 0, fmt.Errorf("the interpreter does not model opcode 0x%x: extend it, do not skip it", in.Code)
		}
	}
	return 0, errors.New("the program ended without a return")
}

const (
	retAllow  = unix.SECCOMP_RET_ALLOW
	retKill   = unix.SECCOMP_RET_KILL_PROCESS
	retEPERM  = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
	retENOSYS = unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)
)

func retName(r uint32) string {
	switch r {
	case retAllow:
		return "ALLOW"
	case retKill:
		return "KILL_PROCESS"
	case retEPERM:
		return "ERRNO(EPERM)"
	case retENOSYS:
		return "ERRNO(ENOSYS)"
	}
	return fmt.Sprintf("0x%x", r)
}

// filterRow is one syscall the program is run on, and the action it must
// give.
type filterRow struct {
	name string
	data seccompData
	want uint32
}

// nativeArch is the build's AUDIT_ARCH, and otherArch one the filter must
// kill (the compat table of the same machine).
func nativeArch(t *testing.T) (native, other uint32) {
	switch runtime.GOARCH {
	case "amd64":
		return unix.AUDIT_ARCH_X86_64, unix.AUDIT_ARCH_I386
	case "arm64":
		return unix.AUDIT_ARCH_AARCH64, unix.AUDIT_ARCH_ARM
	}
	t.Skipf("no shadow seccomp filter for %s", runtime.GOARCH)
	return 0, 0
}

// filterRows is TC-126's table for the native architecture.
func filterRows(t *testing.T) []filterRow {
	native, other := nativeArch(t)
	call := func(nr uint32, arg0 uint64) seccompData {
		return seccompData{nr: nr, arch: native, args: [6]uint64{arg0}}
	}
	var rows []filterRow
	for name, nr := range map[string]uint32{"keyctl": unix.SYS_KEYCTL, "add_key": unix.SYS_ADD_KEY,
		"request_key": unix.SYS_REQUEST_KEY, "userfaultfd": unix.SYS_USERFAULTFD,
		"perf_event_open": unix.SYS_PERF_EVENT_OPEN, "bpf": unix.SYS_BPF, "io_uring_setup": unix.SYS_IO_URING_SETUP,
		"io_uring_enter": unix.SYS_IO_URING_ENTER, "io_uring_register": unix.SYS_IO_URING_REGISTER} {
		rows = append(rows, filterRow{name, call(nr, 0), retEPERM})
	}
	rows = append(rows, filterRow{"clone3", call(unix.SYS_CLONE3, 0), retENOSYS})
	for _, ns := range []struct {
		name string
		flag uint64
	}{{"CLONE_NEWNS", unix.CLONE_NEWNS}, {"CLONE_NEWCGROUP", unix.CLONE_NEWCGROUP}, {"CLONE_NEWUTS", unix.CLONE_NEWUTS},
		{"CLONE_NEWIPC", unix.CLONE_NEWIPC}, {"CLONE_NEWUSER", unix.CLONE_NEWUSER}, {"CLONE_NEWPID", unix.CLONE_NEWPID},
		{"CLONE_NEWNET", unix.CLONE_NEWNET}} {
		for _, sc := range []struct {
			name string
			nr   uint32
		}{{"clone", unix.SYS_CLONE}, {"unshare", unix.SYS_UNSHARE}} {
			rows = append(rows,
				filterRow{sc.name + "(" + ns.name + ")", call(sc.nr, ns.flag), retEPERM},
				filterRow{sc.name + "(" + ns.name + "|SIGCHLD)", call(sc.nr, ns.flag|uint64(unix.SIGCHLD)), retEPERM})
		}
	}
	goFork := uint64(unix.CLONE_VM | unix.CLONE_VFORK | uint64(unix.SIGCHLD))
	glibcThread := uint64(unix.CLONE_VM | unix.CLONE_FS | unix.CLONE_FILES | unix.CLONE_SIGHAND | unix.CLONE_THREAD |
		unix.CLONE_SYSVSEM | unix.CLONE_SETTLS | unix.CLONE_PARENT_SETTID | unix.CLONE_CHILD_CLEARTID)
	rows = append(rows,
		filterRow{"clone(Go's fork flags)", call(unix.SYS_CLONE, goFork), retAllow},
		filterRow{"clone(glibc's thread flags)", call(unix.SYS_CLONE, glibcThread), retAllow},
		filterRow{"unshare(CLONE_FS)", call(unix.SYS_UNSHARE, unix.CLONE_FS), retAllow},
		filterRow{"unshare(CLONE_FILES)", call(unix.SYS_UNSHARE, unix.CLONE_FILES), retAllow})
	for _, p := range []uint64{0, 0x8, 0x20000, 0x20008, 0xffffffff} {
		rows = append(rows, filterRow{fmt.Sprintf("personality(0x%x)", p), call(unix.SYS_PERSONALITY, p), retAllow})
	}
	rows = append(rows,
		filterRow{"personality(ADDR_NO_RANDOMIZE)", call(unix.SYS_PERSONALITY, 0x0040000), retEPERM},
		filterRow{"personality(READ_IMPLIES_EXEC)", call(unix.SYS_PERSONALITY, 0x0400000), retEPERM})
	for name, nr := range map[string]uint32{"getpid": unix.SYS_GETPID, "read": unix.SYS_READ, "write": unix.SYS_WRITE,
		"openat": unix.SYS_OPENAT, "execve": unix.SYS_EXECVE, "wait4": unix.SYS_WAIT4, "mount": unix.SYS_MOUNT,
		"setns": unix.SYS_SETNS, "prctl": unix.SYS_PRCTL} {
		rows = append(rows, filterRow{name, call(nr, 0), retAllow})
	}
	rows = append(rows, filterRow{"getpid of another architecture",
		seccompData{nr: unix.SYS_GETPID, arch: other}, retKill})
	if runtime.GOARCH == "amd64" {
		rows = append(rows, filterRow{"x32 getpid", call(unix.SYS_GETPID|x32Bit, 0), retKill})
	}
	slices.SortFunc(rows, func(a, b filterRow) int { return strings.Compare(a.name, b.name) })
	return rows
}

// filterRowProblems runs every row through prog, naming each row whose
// action differs.
func filterRowProblems(prog []unix.SockFilter, rows []filterRow) (wrong []string, err error) {
	for _, r := range rows {
		got, err := cbpfRun(prog, r.data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", r.name, err)
		}
		if got != r.want {
			wrong = append(wrong, fmt.Sprintf("%s: %s, want %s", r.name, retName(got), retName(r.want)))
		}
	}
	return wrong, nil
}

// filterSpec is a deny list in shadowFilter's shape, for the test-local
// assembler of the weaker programs.
type filterSpec struct {
	x32    bool
	eperm  []uint32
	clone3 uint32
	mask   uint32
}

// assembleFilter builds spec in exactly shadowFilter's instruction shape;
// with spec the shipped rules it must give the shipped program.
func assembleFilter(arch uint32, spec filterSpec) []unix.SockFilter {
	const (
		ld   = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
		jeq  = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
		jge  = unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K
		jset = unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K
		ret  = unix.BPF_RET | unix.BPF_K
	)
	p := []unix.SockFilter{bpfStmt(ld, offArch), bpfJump(jeq, arch, 1, 0), bpfStmt(ret, retKill), bpfStmt(ld, offNr)}
	if spec.x32 {
		p = append(p, bpfJump(jge, x32Bit, 0, 1), bpfStmt(ret, retKill))
	}
	for _, nr := range spec.eperm {
		p = append(p, bpfJump(jeq, nr, 0, 1), bpfStmt(ret, retEPERM))
	}
	p = append(p, bpfJump(jeq, unix.SYS_CLONE3, 0, 1), bpfStmt(ret, spec.clone3))
	for _, nr := range []uint32{unix.SYS_CLONE, unix.SYS_UNSHARE} {
		p = append(p, bpfJump(jeq, nr, 0, 4), bpfStmt(ld, offArg0), bpfJump(jset, spec.mask, 0, 1),
			bpfStmt(ret, retEPERM), bpfStmt(ret, retAllow))
	}
	return append(p,
		bpfJump(jeq, unix.SYS_PERSONALITY, 0, 8), bpfStmt(ld, offArg0),
		bpfJump(jeq, 0x0, 5, 0), bpfJump(jeq, 0x8, 4, 0), bpfJump(jeq, 0x20000, 3, 0), bpfJump(jeq, 0x20008, 2, 0),
		bpfJump(jeq, 0xffffffff, 1, 0), bpfStmt(ret, retEPERM), bpfStmt(ret, retAllow), bpfStmt(ret, retAllow))
}

var shippedDenials = []uint32{unix.SYS_KEYCTL, unix.SYS_ADD_KEY, unix.SYS_REQUEST_KEY, unix.SYS_USERFAULTFD,
	unix.SYS_PERF_EVENT_OPEN, unix.SYS_BPF, unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER}

// liveFilterCalls makes TC-126 step 3's calls on the calling thread and
// returns each one's errno (nil when it succeeded), in a fixed order.
func liveFilterCalls() [][2]any {
	errOf := func(_ uintptr, e error) error { return e }
	raw := func(nr uintptr, a ...uintptr) (uintptr, error) {
		a = append(a, 0, 0, 0)
		r, _, e := unix.Syscall(nr, a[0], a[1], a[2])
		if e != 0 {
			return r, e
		}
		return r, nil
	}
	var out [][2]any
	rec := func(name string, err error) { out = append(out, [2]any{name, err}) }
	_, err := unix.KeyctlInt(unix.KEYCTL_GET_KEYRING_ID, unix.KEY_SPEC_USER_KEYRING, 0, 0, 0)
	rec("keyctl", err)
	// The thread keyring ends with the thread, which exits locked.
	_, err = unix.AddKey("user", "nexus-tc126", []byte("x"), unix.KEY_SPEC_THREAD_KEYRING)
	rec("add_key", err)
	rec("unshare(CLONE_NEWUSER)", unix.Unshare(unix.CLONE_NEWUSER))
	rec("clone3", errOf(raw(unix.SYS_CLONE3, 0, 0))) // size 0: EINVAL, never a clone
	rec("personality(ADDR_NO_RANDOMIZE)", errOf(raw(unix.SYS_PERSONALITY, 0x0040000)))
	rec("personality(0xffffffff)", errOf(raw(unix.SYS_PERSONALITY, 0xffffffff)))
	fd, err := raw(unix.SYS_USERFAULTFD, 0)
	if err == nil {
		_ = unix.Close(int(fd)) // only its creation was checked
	}
	rec("userfaultfd", err)
	rec("io_uring_setup", errOf(raw(unix.SYS_IO_URING_SETUP, 0, 0)))
	rec("getpid", errOf(raw(unix.SYS_GETPID)))
	return out
}

// liveFilterWant is step 3's expected result per call.
var liveFilterWant = map[string]error{
	"keyctl": unix.EPERM, "add_key": unix.EPERM, "unshare(CLONE_NEWUSER)": unix.EPERM, "clone3": unix.ENOSYS,
	"personality(ADDR_NO_RANDOMIZE)": unix.EPERM, "personality(0xffffffff)": nil, "userfaultfd": unix.EPERM,
	"io_uring_setup": unix.EPERM, "getpid": nil,
}

// liveFilterProblems names each call whose result is not step 3's.
func liveFilterProblems(got [][2]any) []string {
	var p []string
	for _, g := range got {
		name, _ := g[0].(string)
		err, _ := g[1].(error)
		if want := liveFilterWant[name]; !errors.Is(err, want) || (want == nil && err != nil) {
			p = append(p, fmt.Sprintf("%s: %v, want %v", name, err, want))
		}
	}
	return p
}

// threadStatus reads a field of /proc/thread-self/status ("" when absent).
func threadStatus(field string) string {
	b, err := os.ReadFile("/proc/thread-self/status")
	if err != nil {
		return "error " + err.Error()
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, field+":"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// onFreshThread runs f on a fresh goroutine that locks its thread and exits
// without unlocking, so the thread, and anything f did to it, ends with it.
func onFreshThread(f func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		f()
	}()
	<-done
}

// nginx-docker-runtime TC-126: shadowFilter denies exactly A-47's calls on the native architecture,
// and kills every other architecture
// Owner WI 5.2. Type: integration (T0-linux). Requirements: FR-11, CON-6, OQ-3 (revised) (D-13, A-47; review F28).
func TestShadowFilterRules(t *testing.T) {
	native, _ := nativeArch(t)
	rows := filterRows(t)
	prog, err := shadowFilter()
	if err != nil {
		t.Fatal(err)
	}

	// Step 1: every row through the shipped program.
	if err := cbpfStatic(prog); err != nil {
		t.Fatalf("shadowFilter breaks the kernel's static rules: %v", err)
	}
	wrong, err := filterRowProblems(prog, rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range wrong {
		t.Errorf("shadowFilter: %s", w)
	}

	// Step 2: the weaker programs, each reported for exactly the rows it
	// weakens. The assembler gives the shipped program from the shipped
	// rules, so each weaker one differs from it only where it is meant to.
	shipped := filterSpec{x32: runtime.GOARCH == "amd64", eperm: shippedDenials, clone3: retENOSYS, mask: cloneNSMask}
	if got := assembleFilter(native, shipped); !slices.Equal(got, prog) {
		t.Fatalf("the test's assembler does not rebuild shadowFilter's program from its rules:\n%v\n%v", got, prog)
	}
	rowNames := func(keep func(filterRow) bool) []string {
		var n []string
		for _, r := range rows {
			if keep(r) {
				n = append(n, r.name)
			}
		}
		return n
	}
	weaker := []struct {
		name string
		prog []unix.SockFilter
		rows []string
	}{
		{"allow-all", []unix.SockFilter{bpfStmt(unix.BPF_RET|unix.BPF_K, retAllow)},
			rowNames(func(r filterRow) bool { return r.want != retAllow })},
		{"without keyctl", assembleFilter(native, filterSpec{x32: shipped.x32, eperm: shippedDenials[1:],
			clone3: retENOSYS, mask: cloneNSMask}), []string{"keyctl"}},
		{"clone mask 0x7E000000", assembleFilter(native, filterSpec{x32: shipped.x32, eperm: shippedDenials,
			clone3: retENOSYS, mask: 0x7E000000}),
			rowNames(func(r filterRow) bool { return strings.Contains(r.name, "(CLONE_NEWNS") })},
		{"clone3 EPERM", assembleFilter(native, filterSpec{x32: shipped.x32, eperm: shippedDenials, clone3: retEPERM,
			mask: cloneNSMask}), []string{"clone3"}},
	}
	if runtime.GOARCH == "amd64" {
		weaker = append(weaker, struct {
			name string
			prog []unix.SockFilter
			rows []string
		}{"without the x32 check", assembleFilter(native, filterSpec{eperm: shippedDenials, clone3: retENOSYS,
			mask: cloneNSMask}), []string{"x32 getpid"}})
	} else {
		t.Logf("the weaker program without the x32 check is amd64's only: %s has no x32 ABI", runtime.GOARCH)
	}
	for _, w := range weaker {
		wrong, err := filterRowProblems(w.prog, rows)
		if err != nil {
			t.Fatalf("%s: %v", w.name, err)
		}
		var names []string
		for _, x := range wrong {
			name, _, _ := strings.Cut(x, ": ")
			names = append(names, name)
		}
		slices.Sort(names)
		slices.Sort(w.rows)
		if len(names) == 0 || !slices.Equal(names, w.rows) {
			t.Errorf("the weaker program %s is reported for %q, want exactly %q", w.name, names, w.rows)
		}
	}

	// Step 3: live, on a fresh locked thread with no_new_privs.
	baseline := threadStatus("Seccomp_filters")
	var live [][2]any
	var liveErr error
	var filtered, filteredCount string
	onFreshThread(func() {
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			liveErr = err
			return
		}
		if err := installShadowFilter(); err != nil {
			liveErr = fmt.Errorf("installShadowFilter: %w", err)
			return
		}
		live = liveFilterCalls()
		filtered, filteredCount = threadStatus("Seccomp"), threadStatus("Seccomp_filters")
	})
	if liveErr != nil {
		t.Fatal(liveErr)
	}
	for _, p := range liveFilterProblems(live) {
		t.Errorf("under shadowFilter: %s", p)
	}
	if filtered != "2" {
		t.Errorf("the filtered thread's Seccomp is %q, want 2", filtered)
	}
	runtime.LockOSThread()
	own, ownCount := threadStatus("Seccomp"), threadStatus("Seccomp_filters")
	runtime.UnlockOSThread()
	// Under a seccomp filter of the environment's own the mode is 2
	// everywhere; the filter count then shows the load stayed on one thread.
	if baseline != "" {
		b, _ := strconv.Atoi(baseline)
		if filteredCount != strconv.Itoa(b+1) || ownCount != baseline {
			t.Errorf("Seccomp_filters: %s on the filtered thread and %s on the test's, from %s: want one more on the "+
				"filtered thread only (no TSYNC)", filteredCount, ownCount, baseline)
		}
	} else if own != "0" {
		t.Errorf("the test goroutine's thread has Seccomp %q, want 0: the filter must load without TSYNC", own)
	}

	// Step 4: the same calls with no filter, through the same check.
	var control [][2]any
	onFreshThread(func() { control = liveFilterCalls() })
	reported := strings.Join(liveFilterProblems(control), "\n")
	// unshare(CLONE_NEWUSER), io_uring_setup and userfaultfd are excluded
	// from the required list: unfiltered, their results depend on the host's
	// sysctls and threading, so they may give EPERM or EINVAL anyway.
	if baseline != "" && baseline != "0" {
		logUnlessRequired(t, requireSeccompEnv, "the test runs under %s seccomp filters of its own environment: "+
			"the control's results are the environment's, so its required list is not checked:\n%s", baseline,
			reported)
	} else {
		for _, name := range []string{"keyctl", "clone3", "personality(ADDR_NO_RANDOMIZE)"} {
			if !strings.Contains(reported, name+":") {
				t.Errorf("the unfiltered control is not reported for %s, so the live check cannot fail:\n%s", name,
					reported)
			}
		}
	}

	// Step 5: without no_new_privs the load is refused to a process without
	// CAP_SYS_ADMIN, so no_new_privs must come first (steps 4.9 and 4.10).
	if os.Geteuid() == 0 {
		t.Log("step 5 skipped: as root, CAP_SYS_ADMIN permits the load without no_new_privs")
		return
	}
	var noNNP error
	onFreshThread(func() { noNNP = installShadowFilter() })
	if !errors.Is(noNNP, unix.EACCES) {
		t.Errorf("installShadowFilter without no_new_privs: %v, want EACCES", noNNP)
	}
}

// ---- TC-127: the fork under the filter, and the relay ----

// readStatus reads what was written on the pipe r after its writer closed.
func readStatus(t *testing.T, r *os.File) []string {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

// procField reads a field of /proc/<pid>/status.
func procField(pid int, field string) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return "error " + err.Error()
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, field+":"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// reaped reports whether pid is no child of the test left to reap: wait4
// with WNOHANG gives ECHILD.
func reaped(pid int) bool {
	var ws syscall.WaitStatus
	_, err := syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)
	return errors.Is(err, syscall.ECHILD)
}

// filteredThread runs f on a fresh locked thread with no_new_privs and
// shadowFilter, the docker child's state at its fork. Its error is the
// setup's, and then f did not run.
func filteredThread(f func()) error {
	var setup error
	onFreshThread(func() {
		if setup = unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); setup != nil {
			return
		}
		if setup = installShadowFilter(); setup != nil {
			return
		}
		f()
	})
	return setup
}

// withOutputPipe points fds 1 and 2 at a pipe while f runs (the fork's Files
// are 0, 1 and 2), then restores them and returns what was written. f must
// not log.
func withOutputPipe(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	save1, err := unix.FcntlInt(1, unix.F_DUPFD_CLOEXEC, 10)
	if err != nil {
		t.Fatal(err)
	}
	save2, err := unix.FcntlInt(2, unix.F_DUPFD_CLOEXEC, 10)
	if err != nil {
		t.Fatal(err)
	}
	derr := errors.Join(unix.Dup3(int(w.Fd()), 1, 0), unix.Dup3(int(w.Fd()), 2, 0))
	func() {
		// Restored even if f ends the goroutine.
		defer func() {
			derr = errors.Join(derr, unix.Dup3(save1, 1, 0), unix.Dup3(save2, 2, 0), unix.Close(save1),
				unix.Close(save2), w.Close())
		}()
		if derr == nil {
			f()
		}
	}()
	if derr != nil {
		t.Fatal(derr)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// nginx-docker-runtime TC-127: syscall.ForkExec with runNginxChild's attributes (no Sys) works under
// the filter, and runNginxChild relays nginx's exit
// Owner WI 5.2. Type: integration (T0-linux). Requirements: FR-11, CON-6 (D-13, A-2, A-44, A-47, A-48).
func TestForkExecUnderShadowFilter(t *testing.T) {
	attrs := nginxForkAttr()
	if attrs.Sys != nil {
		t.Fatalf("runNginxChild's ForkExec has SysProcAttr: the fork must have no Sys (A-2, Replanning (spike, "+
			"WI 1.4)): %+v", *attrs.Sys)
	}
	if attrs.Dir != "/" || !slices.Equal(attrs.Env, nginxEnv()) || !slices.Equal(attrs.Files, []uintptr{0, 1, 2}) {
		t.Fatalf("runNginxChild's ForkExec attributes are %+v, want Dir /, Env nginxEnv() and Files 0, 1 and 2", *attrs)
	}

	t.Run("step 1: /bin/true forks and exits 0 under the filter", func(t *testing.T) {
		var pid int
		var ws syscall.WaitStatus
		var ferr, werr, serr error
		out := withOutputPipe(t, func() {
			serr = filteredThread(func() {
				if pid, ferr = syscall.ForkExec("/bin/true", []string{"true"}, nginxForkAttr()); ferr == nil {
					_, werr = syscall.Wait4(pid, &ws, 0, nil)
				}
			})
		})
		if serr != nil {
			t.Fatal(serr)
		}
		if ferr != nil || werr != nil {
			t.Fatalf("ForkExec /bin/true under shadowFilter: %v, %v (a clone3 fork is answered ENOSYS: A-44)", ferr, werr)
		}
		if !ws.Exited() || ws.ExitStatus() != 0 {
			t.Errorf("/bin/true ended %v, want exit 0 (output %q)", ws, out)
		}
	})

	t.Run("step 2: the forked child is live, with no_new_privs and the filter", func(t *testing.T) {
		var pid int
		var ferr, serr error
		var state, nnp, sec, exe string
		withOutputPipe(t, func() {
			serr = filteredThread(func() {
				if pid, ferr = syscall.ForkExec("/bin/sleep", []string{"sleep", "30"}, nginxForkAttr()); ferr != nil {
					return
				}
				// The exec completed before ForkExec returned.
				state, nnp, sec = procField(pid, "State"), procField(pid, "NoNewPrivs"), procField(pid, "Seccomp")
				exe, _ = os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
				_ = syscall.Kill(pid, syscall.SIGKILL) // reaped just below
				var ws syscall.WaitStatus
				_, _ = syscall.Wait4(pid, &ws, 0, nil)
			})
		})
		if serr != nil || ferr != nil {
			t.Fatalf("ForkExec /bin/sleep: %v, %v", serr, ferr)
		}
		wantExe, err := filepath.EvalSymlinks("/bin/sleep")
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X") || (exe != "/bin/sleep" && exe != wantExe) {
			t.Errorf("the child is not live (the spike's liveness rule): State %q, exe %q, want %s", state, exe, wantExe)
		}
		if nnp != "1" || sec != "2" {
			t.Errorf("the child has NoNewPrivs %q and Seccomp %q, want 1 and 2: the fork inherits the thread's", nnp, sec)
		}
		if !reaped(pid) {
			t.Errorf("the child %d is left unreaped", pid)
		}
	})

	t.Run("step 3: runNginxChild relays the exit", func(t *testing.T) {
		killself := filepath.Join(t.TempDir(), "killself")
		if err := os.WriteFile(killself, []byte("#!/bin/sh\nkill -KILL $$\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		var forked int
		afterNginxForkReturn = func(pid int) { forked = pid }
		t.Cleanup(func() { afterNginxForkReturn = nil })
		for _, c := range []struct {
			nginx string
			code  int
			last  string
			fail  bool
		}{
			{"/bin/true", 0, shadowExec, false},
			{"/bin/false", 1, shadowExec, false},
			{killself, 1, "error the shadow nginx -t was killed by signal SIGKILL", true},
		} {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			forked = 0
			var code int
			var rerr, serr error
			withOutputPipe(t, func() {
				serr = filteredThread(func() { code, rerr = runNginxChild(c.nginx, w) })
			})
			if serr != nil {
				t.Fatal(serr)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			lines := readStatus(t, r)
			r.Close()
			if code != c.code || (rerr != nil) != c.fail {
				t.Errorf("runNginxChild(%s) = %d, %v; want %d with an error %v", c.nginx, code, rerr, c.code, c.fail)
			}
			if lines[0] != shadowExec || lines[len(lines)-1] != c.last {
				t.Errorf("runNginxChild(%s)'s status lines are %q; want exec first and %q last", c.nginx, lines, c.last)
			}
			if forked == 0 || !reaped(forked) {
				t.Errorf("runNginxChild(%s) forked %d and left it unreaped", c.nginx, forked)
			}
		}
	})

	t.Run("step 4: negative control, a clone3 fork gets ENOSYS", func(t *testing.T) {
		cg, err := unix.Open("/sys/fs/cgroup", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Skipf("no /sys/fs/cgroup to name: %v", err)
		}
		defer unix.Close(cg)
		attrs := nginxForkAttr()
		attrs.Sys = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: cg}
		var ferr, serr error
		withOutputPipe(t, func() {
			serr = filteredThread(func() {
				var pid int
				if pid, ferr = syscall.ForkExec("/bin/true", []string{"true"}, attrs); ferr == nil {
					var ws syscall.WaitStatus
					_, _ = syscall.Wait4(pid, &ws, 0, nil) // unexpected: reported below
				}
			})
		})
		if serr != nil {
			t.Fatal(serr)
		}
		if !errors.Is(ferr, syscall.ENOSYS) {
			t.Errorf("a clone3 fork under shadowFilter: %v, want ENOSYS: the check would not catch a forkExec moved "+
				"to clone3", ferr)
		}
	})
}

// ---- TC-136: the SIGTERM guard ----

const (
	// termGuardEnv makes a re-exec of the test binary one TC-136 scenario.
	termGuardEnv = "NEXUS_TERM_GUARD"
	// termGuardDirEnv is the scenario's directory: blocknginx, forked.pid
	// and nginx.pid.
	termGuardDirEnv = "NEXUS_TERM_GUARD_DIR"
	// termGuardInstalled is the line the scenario writes on stderr once the
	// guard is installed.
	termGuardInstalled = "guard-installed"
)

// termGuardScenario is a TC-136 scenario re-exec: the docker child's
// fork-and-relay stage, with no other step of Data Flow 6 step 4. It locks
// its thread, installs the guard with the shipped call (not in no-guard),
// says so on stderr, and exits with runNginxChild's code. fd 3 is the
// status pipe.
func termGuardScenario(scenario, dir string) {
	runtime.LockOSThread()
	waitStopping := func() {
		deadline := time.Now().Add(5 * time.Second)
		for !shadowGuard.stopping() {
			if time.Now().After(deadline) {
				os.Exit(97)
			}
			time.Sleep(50 * time.Microsecond)
		}
	}
	record := func(pid int) {
		if err := os.WriteFile(filepath.Join(dir, "forked.pid"), []byte(strconv.Itoa(pid)), 0o600); err != nil {
			os.Exit(98)
		}
	}
	signalSelf := func() {
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			os.Exit(99)
		}
		waitStopping()
	}
	switch scenario {
	case "before-fork":
		beforeNginxFork = signalSelf
	case "during-fork":
		afterNginxForkReturn = func(pid int) { record(pid); signalSelf() }
	case "race":
		// The pause widens the window before the guard's pre-fork check, so
		// that random delays land on both sides of the fork.
		beforeNginxFork = func() { time.Sleep(time.Millisecond) }
		afterNginxForkReturn = record
	default: // after-fork, no-guard
		afterNginxForkReturn = record
	}
	if scenario != "no-guard" {
		installTermGuard()
	}
	// As shadowChild does: the status pipe must not reach nginx, or the
	// test's read of it would wait for nginx's end.
	syscall.CloseOnExec(shadowStatusFd)
	fmt.Fprintln(os.Stderr, termGuardInstalled)
	code, _ := runNginxChild(filepath.Join(dir, "blocknginx"), os.NewFile(shadowStatusFd, "status"))
	os.Exit(code)
}

// adopted is a process the test, as child subreaper, came to parent.
type adopted struct {
	pid int
	exe string
	ws  syscall.WaitStatus
}

// childrenOf lists the PIDs whose PPid is ppid, by a scan of /proc.
func childrenOf(ppid int) map[int]bool {
	out := map[int]bool{}
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return out
	}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if procField(pid, "PPid") == strconv.Itoa(ppid) {
			out[pid] = true
		}
	}
	return out
}

// adopt reaps every child of the test not in before and not the scenario
// re-exec: the orphans the kernel handed the subreaper.
func adopt(before map[int]bool, reexec int) []adopted {
	var out []adopted
	for pid := range childrenOf(os.Getpid()) {
		if before[pid] || pid == reexec {
			continue
		}
		a := adopted{pid: pid}
		a.exe, _ = os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
		_ = syscall.Kill(pid, syscall.SIGKILL) // an adopted sleep would run 30 s
		_, _ = syscall.Wait4(pid, &a.ws, 0, nil)
		out = append(out, a)
	}
	return out
}

// pidAlive reports whether pid names a running process: not gone, and not a
// zombie.
func pidAlive(pid int) bool {
	s := procField(pid, "State")
	return s != "" && !strings.HasPrefix(s, "error") && !strings.HasPrefix(s, "Z") && !strings.HasPrefix(s, "X")
}

// termGuardRun is one scenario's outcome.
type termGuardRun struct {
	ws         syscall.WaitStatus
	elapsed    time.Duration // from the SIGTERM the test sent, or from the start
	status     []string
	forked     int // forked.pid, or 0
	nginx      int // nginx.pid, or 0
	adopted    []adopted
	nginxAlive bool
}

// runTermGuard starts one scenario re-exec, and signals it as the scenario
// asks: after-fork and no-guard once nginx is a live sleep, race after
// delay once the guard is installed.
func runTermGuard(t *testing.T, scenario string, delay time.Duration) termGuardRun {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\necho $$ >\"" + filepath.Join(dir, "nginx.pid") + "\"\nexec sleep 30\n"
	if err := os.WriteFile(filepath.Join(dir, "blocknginx"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sleepExe, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	if sleepExe, err = filepath.EvalSymlinks(sleepExe); err != nil {
		t.Fatal(err)
	}
	status, sw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer status.Close()
	er, ew, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer er.Close()
	before := childrenOf(os.Getpid())
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunNginxChildTermGuard$", "-test.count=1")
	cmd.Env = append(os.Environ(), termGuardEnv+"="+scenario, termGuardDirEnv+"="+dir)
	cmd.ExtraFiles = []*os.File{sw}
	cmd.Stderr = ew
	start := time.Now()
	err = cmd.Start()
	sw.Close()
	ew.Close()
	if err != nil {
		t.Fatal(err)
	}
	statusDone := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(status) // the pipe's write end is the re-exec's: EOF when it exits
		statusDone <- b
	}()
	installed := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(er)
		seen := false
		for sc.Scan() {
			if !seen && sc.Text() == termGuardInstalled {
				seen = true
				close(installed)
			}
		}
		if !seen {
			close(installed)
		}
	}()
	readPid := func(name string) int {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return 0
		}
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return n
	}
	switch scenario {
	case "after-fork", "no-guard":
		deadline := time.Now().Add(10 * time.Second)
		for {
			if pid := readPid("nginx.pid"); pid > 0 {
				if exe, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe"); exe == sleepExe {
					break
				}
			}
			if time.Now().After(deadline) {
				_ = cmd.Process.Kill() // the case fails: the re-exec must not outlive it
				_ = cmd.Wait()
				t.Fatalf("%s: nginx did not become a live sleep within 10 s", scenario)
			}
			time.Sleep(time.Millisecond)
		}
		start = time.Now()
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			_ = cmd.Process.Kill() // the re-exec must not outlive the failed case
			_ = cmd.Wait()
			t.Fatal(err)
		}
	case "race":
		<-installed
		time.Sleep(delay)
		start = time.Now()
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			_ = cmd.Process.Kill() // the re-exec must not outlive the failed case
			_ = cmd.Wait()
			t.Fatal(err)
		}
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	bound := time.Second + boundSlack
	select {
	case <-waited:
	case <-time.After(bound + 30*time.Second):
		_ = cmd.Process.Kill() // the case fails below
		<-waited
	}
	run := termGuardRun{elapsed: time.Since(start), forked: readPid("forked.pid"), nginx: readPid("nginx.pid")}
	if cmd.ProcessState != nil {
		run.ws, _ = cmd.ProcessState.Sys().(syscall.WaitStatus)
	}
	run.status = strings.Split(strings.TrimRight(string(<-statusDone), "\n"), "\n")
	for _, pid := range []int{run.forked, run.nginx} {
		if pid > 0 && pidAlive(pid) {
			run.nginxAlive = true
			// The case fails on this; the forked sleep must not outlive it
			// (CR-19), whether the guard or a timeout left it.
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	run.adopted = adopt(before, cmd.Process.Pid)
	return run
}

// guardedStopProblems checks a scenario that the guard must stop: WIFEXITED
// with shadowTermExit within the bound, nothing adopted, nginx not alive,
// and never exec as the last status line.
func guardedStopProblems(run termGuardRun) []string {
	var p []string
	if !run.ws.Exited() || run.ws.ExitStatus() != shadowTermExit {
		p = append(p, fmt.Sprintf("the re-exec ended %v (exited %v, status %d), want exit %d", run.ws, run.ws.Exited(),
			run.ws.ExitStatus(), shadowTermExit))
	}
	if bound := time.Second + boundSlack; run.elapsed > bound {
		p = append(p, fmt.Sprintf("the re-exec took %s, more than %s", run.elapsed, bound))
	}
	if len(run.adopted) > 0 {
		p = append(p, fmt.Sprintf("the test adopted %+v: nginx was orphaned, not reaped by the child", run.adopted))
	}
	if run.nginxAlive {
		p = append(p, fmt.Sprintf("nginx (forked %d, nginx.pid %d) is still alive", run.forked, run.nginx))
	}
	if last := run.status[len(run.status)-1]; last == shadowExec {
		p = append(p, fmt.Sprintf("fd 3's last line is %q: a living helper would read the exit status as nginx's "+
			"verdict (status %q)", last, run.status))
	}
	return p
}

// nginx-docker-runtime TC-136: The docker shadow child's SIGTERM guard: before the fork nothing is
// started, after it nginx is killed and reaped, and a signal during ForkExec is caught by the
// post-fork check
// Owner WI 5.2. Type: integration (T0-linux). Requirements: FR-11, NFR-2 (A-50; the A-50 decision "Add the
// fallback", 2026-11-30; A-42 item 5).
func TestRunNginxChildTermGuard(t *testing.T) {
	if s := os.Getenv(termGuardEnv); s != "" {
		termGuardScenario(s, os.Getenv(termGuardDirEnv))
		return
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Fatalf("PR_SET_CHILD_SUBREAPER: %v", err)
	}
	t.Cleanup(func() {
		if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 0, 0, 0, 0); err != nil {
			t.Error(err)
		}
	})
	stopLine := shadowError + " " + errShadowStopped.Error()
	if !strings.Contains(stopLine, "SIGTERM") {
		t.Fatalf("the stop line %q does not name SIGTERM", stopLine)
	}

	t.Run("before-fork", func(t *testing.T) {
		run := runTermGuard(t, "before-fork", 0)
		for _, p := range guardedStopProblems(run) {
			t.Error(p)
		}
		if run.forked != 0 || run.nginx != 0 {
			t.Errorf("ForkExec ran: forked.pid %d, nginx.pid %d", run.forked, run.nginx)
		}
		for _, l := range run.status {
			if l != "" && !strings.HasPrefix(l, shadowError) {
				t.Errorf("fd 3 carries %q before any fork; want only error lines (status %q)", l, run.status)
			}
		}
	})

	t.Run("during-fork", func(t *testing.T) {
		run := runTermGuard(t, "during-fork", 0)
		for _, p := range guardedStopProblems(run) {
			t.Error(p)
		}
		if run.forked == 0 {
			t.Errorf("afterNginxForkReturn recorded no PID: the scenario did not fork")
		}
		if run.status[len(run.status)-1] != stopLine {
			t.Errorf("fd 3's last line is %q, want %q (status %q)", run.status[len(run.status)-1], stopLine, run.status)
		}
	})

	t.Run("after-fork", func(t *testing.T) {
		run := runTermGuard(t, "after-fork", 0)
		for _, p := range guardedStopProblems(run) {
			t.Error(p)
		}
		if len(run.status) < 2 || run.status[0] != shadowExec || run.status[len(run.status)-1] != stopLine {
			t.Errorf("fd 3 carries %q, want exec then a last line %q", run.status, stopLine)
		}
	})

	t.Run("race", func(t *testing.T) {
		window := 3 * time.Millisecond
		forked, notForked := 0, 0
		for round := 0; round < 5; round++ {
			for i := 0; i < 200; i++ {
				delay := time.Duration(rand.Int64N(int64(window) + 1))
				run := runTermGuard(t, "race", delay)
				for _, p := range guardedStopProblems(run) {
					t.Errorf("iteration %d (delay %s): %s", i, delay, p)
				}
				if run.forked != 0 {
					forked++
				} else {
					notForked++
				}
				// Both outcomes seen: 20 re-execs in the round are plenty (CR-15).
				if forked > 0 && notForked > 0 && i >= 19 {
					break
				}
			}
			if forked > 0 && notForked > 0 || t.Failed() {
				break
			}
			window *= 2
		}
		t.Logf("forked %d, not forked %d", forked, notForked)
		if forked == 0 || notForked == 0 {
			t.Errorf("the race window was not exercised: %d/%d", forked, notForked)
		}
	})

	t.Run("no-guard (negative control)", func(t *testing.T) {
		run := runTermGuard(t, "no-guard", 0)
		if !run.ws.Signaled() || run.ws.Signal() != syscall.SIGTERM {
			t.Errorf("without the guard the re-exec ended %v, want killed by SIGTERM", run.ws)
		}
		found := false
		for _, a := range run.adopted {
			if a.pid == run.nginx {
				found = true
			}
		}
		if !run.nginxAlive {
			t.Errorf("without the guard nginx %d did not survive the re-exec", run.nginx)
		}
		if !found {
			t.Errorf("without the guard nginx %d was not left to the test (adopted %+v): the case cannot fail against "+
				"a child without the guard", run.nginx, run.adopted)
		}
	})
}
