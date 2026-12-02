// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"errors"
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

// pidfdOpen is pidfd_open(2). It is a seam for tests only (N-3): it is set
// only from _test.go files, which restore it.
var pidfdOpen = unix.PidfdOpen

// pidfdSignal opens a pidfd for pid, calls same, and sends sig through the
// pidfd only when same returns nil (D-15; A-9, A-54). A pidfd names one
// process for its whole life, so a process that same saw after the open is
// the one the signal reaches, never a later process that reused the PID.
// The exec kill (SIGKILL) and the reload (SIGHUP) both send through it, so
// the open, check and send order exists once.
//
// The pidfd is closed on every path. Every error means the signal was not
// sent, and it keeps the errno for callers to name: ESRCH (the process is
// gone), ENOSYS (no pidfd support: Linux 5.3 or later is needed, A-31), EPERM
// or EACCES (refused, A-55). same's own error is returned as it is.
func pidfdSignal(pid int, sig syscall.Signal, same func() error) error {
	fd, err := pidfdOpen(pid, 0)
	if err != nil {
		return pidfdError("pidfd_open", pid, sig, err)
	}
	// Closing a pidfd releases only the descriptor: there is nothing to
	// report from it once the signal was sent or refused.
	defer func() { _ = unix.Close(fd) }()
	if err := same(); err != nil {
		return err
	}
	if err := unix.PidfdSendSignal(fd, sig, nil, 0); err != nil {
		return pidfdError("pidfd_send_signal", pid, sig, err)
	}
	return nil
}

// pidfdError says why sig was not sent to pid by call, wrapping the errno.
func pidfdError(call string, pid int, sig syscall.Signal, err error) error {
	switch {
	case errors.Is(err, unix.ESRCH):
		return fmt.Errorf("%s of process %d: the process is gone; %s was not sent: %w", call, pid, unix.SignalName(sig), err)
	case errors.Is(err, unix.ENOSYS):
		return fmt.Errorf("%s of process %d: sending %s by pidfd needs pidfd_open (Linux 5.3 or later); it was not "+
			"sent: %w", call, pid, unix.SignalName(sig), err)
	case errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES):
		return fmt.Errorf("%s of process %d: refused; %s was not sent: %w", call, pid, unix.SignalName(sig), err)
	}
	return fmt.Errorf("%s of process %d: %s was not sent: %w", call, pid, unix.SignalName(sig), err)
}
