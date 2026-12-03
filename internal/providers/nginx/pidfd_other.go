// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

//go:build !linux

package nginx

import (
	"errors"
	"fmt"
	"syscall"
)

// pidfdOpen stands for pidfd_open(2), which only Linux has. It is a seam for
// tests only, as on Linux, and is never called here.
var pidfdOpen = func(int, int) (int, error) { return -1, errors.ErrUnsupported }

// pidfdSignal sends nothing where there is no pidfd: nginx is managed only on
// Linux, and this keeps the package building on the macOS dev host.
func pidfdSignal(pid int, sig syscall.Signal, _ func() error) error {
	return fmt.Errorf("sending %v to process %d by pidfd needs Linux; it was not sent: %w", sig, pid,
		errors.ErrUnsupported)
}
