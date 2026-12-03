// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"fmt"
	"strings"
	"syscall"
	"testing"

	"github.com/mauktik/nexus/internal/problem"
)

// nginx-docker-runtime CR-14, TC-71 rows: a kernel that refuses the pidfd
// send (ENOSYS below Linux 5.3, EPERM from an LSM or a capability check,
// EACCES) sends no HUP and says which refusal. The refusal is the error
// pidfdSignal returns (pidfdError), so the detail is the text an operator
// reads, with the Linux 5.3 clause once (CR-24). The fake ProcReader and
// Engine run on any host.
func TestDockerReloadKernelRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		call  string
		errno syscall.Errno
		want  func(master int) string
	}{
		{"ENOSYS", "pidfd_open", syscall.ENOSYS, func(m int) string {
			return fmt.Sprintf("pidfd_open of process %d: sending SIGHUP by pidfd needs pidfd_open (Linux 5.3 or "+
				"later); it was not sent: function not implemented; no HUP was sent", m)
		}},
		{"EPERM", "pidfd_open", syscall.EPERM, func(m int) string {
			return fmt.Sprintf("pidfd_open of process %d: refused; SIGHUP was not sent: operation not permitted; "+
				"no HUP was sent", m)
		}},
		{"EACCES", "pidfd_send_signal", syscall.EACCES, func(m int) string {
			return fmt.Sprintf("pidfd_send_signal of process %d: refused; SIGHUP was not sent: permission denied; "+
				"no HUP was sent", m)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReloadRig(t, capValid)
			r.sig.refuse = pidfdError(tc.call, r.master, syscall.SIGHUP, tc.errno)
			h := r.run(actionReload, nil, nil)
			d := h.failed(t, problem.DependencyUnavailable)
			if want := tc.want(r.master); !strings.Contains(d, want) || !strings.Contains(d, "could not run") ||
				!strings.Contains(d, "nothing was reloaded") {
				t.Errorf("detail %q; want could not run … %q … nothing was reloaded", d, want)
			}
			if n := strings.Count(d, "Linux 5.3 or later"); n > 1 {
				t.Errorf("detail %q says the Linux 5.3 requirement %d times", d, n)
			}
			if n := len(r.onHUPs()); n != 0 {
				t.Errorf("%d HUPs reached nginx; want none", n)
			}
			if n := r.readsAfterLastInspect(); n != 0 {
				t.Errorf("%d /proc reads after the pre-send inspect; want no Verify poll", n)
			}
			r.noEngineKill(t)
		})
	}
}

// nginx-docker-runtime CR-14, TC-ERR28 without Linux: a container replaced
// between the identification and the pre-send inspect is outcome-unknown
// naming both IDs, with no signal call, on a plain reload too (the Linux-only
// TC-ERR28 covers it through a write).
func TestDockerReloadReplacedBeforePreSendInspect(t *testing.T) {
	r := newReloadRig(t, capValid)
	r.execEnd = func(n int) {
		if n == 1 {
			r.f.replace()
		}
	}
	h := r.run(actionReload, nil, nil)
	d := h.failed(t, problem.OutcomeUnknown)
	now := inspectOf(t, mobyClient(t, r.f.socket), "nginx")
	for _, s := range []string{shortID(fakePlaceholderID), shortID(now.ID), "nothing was reloaded"} {
		if !strings.Contains(d, s) {
			t.Errorf("detail %q does not name %q", d, s)
		}
	}
	if n := len(r.signals()); n != 0 {
		t.Errorf("%d signal calls; want no HUP to either container", n)
	}
	r.noEngineKill(t)
}
