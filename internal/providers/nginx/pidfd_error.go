// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"errors"
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

// pidfdError says why sig was not sent to pid by call, wrapping the errno. It
// has no build tag, so the reload tests can build the error pidfdSignal returns
// on any host (nginx-docker-runtime CR-24).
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
