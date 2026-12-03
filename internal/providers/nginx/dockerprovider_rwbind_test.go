// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"

	apitypes "github.com/mauktik/nexus/internal/apitypes"
)

// nginx-docker-runtime SEC-3: A read-write bind of the include directory is accepted with one logged
// warning per bind, and a read-only bind with none
// Owner WI 3.1. Type: integration. Requirements: FR-13 (item 4), ASM-2 (review SEC-3).
func TestDockerPreflightWritableBindWarns(t *testing.T) {
	type extra struct {
		src, dst string
		rw       bool
	}
	for _, row := range []struct {
		name    string
		rw      bool
		extra   []extra
		warn    bool
		mention string // a bind the one warning must name
	}{
		{name: "read-write", rw: true, warn: true},
		{name: "read-only"},
		// SEC-6: the deciding bind is read-only, another bind of the host
		// includeDir's parent or of / is read-write.
		{name: "read-only with a read-write bind of the parent", extra: []extra{{"@SRV", "/data", true}},
			warn: true, mention: "/data"},
		{name: "read-only with a read-write bind of the host root", extra: []extra{{"/", "/host", true}},
			warn: true, mention: "/host"},
		{name: "read-only with a read-only bind of the parent", extra: []extra{{"@SRV", "/data", false}}},
		{name: "read-only with a read-write bind elsewhere", extra: []extra{{"/srv/unrelated", "/other", true}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var logged bytes.Buffer
			r := newDockerRig(t, func(o *Options) {
				o.Logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))
			}, nil)
			ms := capturedMounts(t, r.srv)
			ms[0].RW = row.rw
			for _, e := range row.extra {
				src := e.src
				if src == "@SRV" {
					src = r.srv
				}
				ms = append(ms, container.MountPoint{Type: mount.TypeBind, Source: src, Destination: e.dst, RW: e.rw})
			}
			r.f.setMounts(ms)
			for range 3 {
				if st := r.p.Preflight(context.Background()); st.State != apitypes.ProviderEnabled {
					t.Fatalf("Preflight = %s %q; want available (a read-write bind is warned about, not refused)",
						st.State, st.Reason)
				}
			}
			n := strings.Count(logged.String(), "include-directory bind is read-write")
			switch {
			case row.warn && n != 1:
				t.Errorf("%d warnings over three preflights; want 1:\n%s", n, &logged)
			case row.warn && (!strings.Contains(logged.String(), "container=nginx") || !strings.Contains(logged.String(), ":ro")):
				t.Errorf("the warning does not name the container and the fix:\n%s", &logged)
			case row.warn && row.mention != "" && !strings.Contains(logged.String(), row.mention):
				t.Errorf("the warning does not name the bind %s:\n%s", row.mention, &logged)
			case !row.warn && n != 0:
				t.Errorf("a bind that cannot write the include directory was warned about:\n%s", &logged)
			}
		})
	}
}
