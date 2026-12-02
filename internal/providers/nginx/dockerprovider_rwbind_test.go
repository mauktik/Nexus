// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	apitypes "github.com/mauktik/nexus/internal/apitypes"
)

// nginx-docker-runtime SEC-3: A read-write bind of the include directory is accepted with one logged
// warning per bind, and a read-only bind with none
// Owner WI 3.1. Type: integration. Requirements: FR-13 (item 4), ASM-2 (review SEC-3).
func TestDockerPreflightWritableBindWarns(t *testing.T) {
	for _, row := range []struct {
		name string
		rw   bool
	}{{"read-write", true}, {"read-only", false}} {
		t.Run(row.name, func(t *testing.T) {
			var logged bytes.Buffer
			r := newDockerRig(t, func(o *Options) {
				o.Logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))
			}, nil)
			ms := capturedMounts(t, r.srv)
			ms[0].RW = row.rw
			r.f.setMounts(ms)
			for range 3 {
				if st := r.p.Preflight(context.Background()); st.State != apitypes.ProviderEnabled {
					t.Fatalf("Preflight = %s %q; want available (a read-write bind is warned about, not refused)",
						st.State, st.Reason)
				}
			}
			n := strings.Count(logged.String(), "include-directory bind is read-write")
			switch {
			case row.rw && n != 1:
				t.Errorf("%d warnings over three preflights; want 1:\n%s", n, &logged)
			case row.rw && (!strings.Contains(logged.String(), "container=nginx") || !strings.Contains(logged.String(), ":ro")):
				t.Errorf("the warning does not name the container and the fix:\n%s", &logged)
			case !row.rw && n != 0:
				t.Errorf("a read-only bind was warned about:\n%s", &logged)
			}
		})
	}
}
