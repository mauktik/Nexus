// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"testing"
	"time"

	"github.com/mauktik/nexus/internal/svcctl"
)

// nginx-docker-runtime CR-6, TC-47 rows: any read between two running reads
// resets A-33's stability anchor. A container that reads running, then not
// running (restarting) or unreadable (a 5xx), then running again with the
// same StartedAt and RestartCount is stable only dockerStableWindow after
// the later running read: the pair comparison cannot reset the anchor, as
// StartedAt does not change, so only the `anchor = nil` lines do.
func TestDockerStabilityAnchorResets(t *testing.T) {
	for _, c := range []struct {
		name      string
		interrupt func(r *helperRig)
		restore   func(r *helperRig)
	}{
		{"restarting between", func(r *helperRig) { r.f.setStatus("restarting") },
			func(r *helperRig) { r.f.setStatus("running") }},
		{"a 5xx between", func(r *helperRig) { r.f.failWith5xx("/json", false) },
			func(r *helperRig) {
				defer r.f.lock()()
				delete(r.f.fail5xx, "/json")
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newHelperRig(t)
			r.f.start()
			r.f.stopFake()
			r.state = 8 * time.Second
			te := r.timed()
			// Inspect 1 is the state read before the start, 2 the first after
			// it (the anchor), 3 the one interrupted and 4 the one that
			// restores: the later anchor.
			te.beforeInspect = func(n int) {
				switch n {
				case 3:
					c.interrupt(r)
				case 4:
					c.restore(r)
				}
			}
			h := r.run(actionStart, nil, nil)
			res := h.service(t)
			if !res.Changed || res.State != string(svcctl.Running) {
				t.Fatalf("result %+v; want changed and running\n%s", res, h.log)
			}
			var interrupted bool
			for _, call := range te.of("inspect") {
				interrupted = interrupted || !call.running()
			}
			if !interrupted {
				t.Fatalf("no inspect read the container as not running: the row interrupted nothing")
			}
			// The success is at least the window after the later running
			// read, not after the first.
			stableCheck(t, te, h.ended)
		})
	}
}
