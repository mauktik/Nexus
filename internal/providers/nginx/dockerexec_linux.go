// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// killExec is execTester.kill in the helper, which runs as host root in the
// host PID namespace. It sends SIGKILL to pid through pidfdSignal: a pidfd
// is opened first, then execIs checks the identity in host /proc, then the
// signal goes through the pidfd, so it can never reach a process that
// reused the PID (A-9). It needs pidfd_open (Linux 5.3 or later, A-31):
// without it the error wraps ENOSYS and the caller leaves the exec.
//
// The probe's pidfdKill (testdata/docker/spike/probe/main.go) is a copy of
// this sequence and must stay identical to it (TC-119).
func killExec(pid int, id execIdentity) error {
	ns, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/pid", id.master))
	if err != nil {
		return fmt.Errorf("the PID namespace of the container master %d cannot be read; nothing was killed: %w",
			id.master, err)
	}
	return pidfdSignal(pid, unix.SIGKILL, func() error { return execIs(pid, ns, id.exe, id.cmdline) })
}

// execIs reports whether pid is the exec: its PID namespace is ns, its exe
// link is exe (or exe's " (deleted)" form), and its cmdline is cmdline. A
// mismatch is an error that says it is not ours.
func execIs(pid int, ns, exe, cmdline string) error {
	if l, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/pid", pid)); err != nil {
		return err
	} else if l != ns {
		return fmt.Errorf("process %d is not ours: its ns/pid is %s, not %s", pid, l, ns)
	}
	l, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return err
	}
	if l != exe && l != exe+" (deleted)" {
		return fmt.Errorf("process %d is not ours: its exe is %s, not %s", pid, l, exe)
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", " ")); got != cmdline {
		return fmt.Errorf("process %d is not ours: its cmdline is %q, not %q", pid, got, cmdline)
	}
	return nil
}
