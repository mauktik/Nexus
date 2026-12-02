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
// EACCES) sends no HUP and says which refusal, in the words docs/nginx.md
// gives. The fake ProcReader and Engine run on any host.
func TestDockerReloadKernelRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		errno syscall.Errno
		want  func(master int) string
	}{
		{"ENOSYS", syscall.ENOSYS, func(int) string {
			return "sending the HUP needs pidfd_open (Linux 5.3 or later): function not implemented; no HUP was sent"
		}},
		{"EPERM", syscall.EPERM, func(m int) string {
			return fmt.Sprintf("the kernel refused the HUP to nginx master %d: operation not permitted; no HUP was sent", m)
		}},
		{"EACCES", syscall.EACCES, func(m int) string {
			return fmt.Sprintf("the kernel refused the HUP to nginx master %d: permission denied; no HUP was sent", m)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReloadRig(t, capValid)
			r.sig.refuse = tc.errno
			h := r.run(actionReload, nil, nil)
			d := h.failed(t, problem.DependencyUnavailable)
			if want := tc.want(r.master); !strings.Contains(d, want) || !strings.Contains(d, "could not run") ||
				!strings.Contains(d, "nothing was reloaded") {
				t.Errorf("detail %q; want could not run … %q … nothing was reloaded", d, want)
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
