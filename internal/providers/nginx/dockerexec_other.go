// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

//go:build !linux

package nginx

import (
	"errors"
	"fmt"
)

// killExec kills nothing where there is no pidfd: the caller leaves the
// exec and logs it. nginx is managed only on Linux; this keeps the package
// building on the macOS dev host.
func killExec(pid int, _ execIdentity) error {
	return fmt.Errorf("killing exec process %d needs Linux; nothing was killed: %w", pid, errors.ErrUnsupported)
}
