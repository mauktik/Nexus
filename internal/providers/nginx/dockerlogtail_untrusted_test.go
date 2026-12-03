// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"strings"
	"testing"
	"time"

	"github.com/mauktik/nexus/internal/problem"
	"github.com/mauktik/nexus/internal/providers/nginx/spec"
)

// nginx-docker-runtime SEC-5: The container's log lines in a failure detail show control characters
// as escapes and the lifecycle actions' descriptions call them untrusted
// Owner WI 3.2. Type: unit. Requirements: FR-8, A-12 (review SEC-5).
func TestPlainLogText(t *testing.T) {
	for _, row := range []struct{ name, in, want string }{
		{"plain", "2026/12/01 [emerg] 1#1: bad\n\tnext", "2026/12/01 [emerg] 1#1: bad\n\tnext"},
		{"escape", "GET /\x1b]0;owned\x07 HTTP/1.1", `GET /\x1b]0;owned\x07 HTTP/1.1`},
		{"carriage return", "ok\rovertype", `ok\x0dovertype`},
		{"nul and del", "a\x00b\x7fc", `a\x00b\x7fc`},
		{"C1", "a\u009bb", `a\u009bb`},
		{"bidi override", "a\u202eb", `a\u202eb`},
		{"unicode text", "héllo wörld ✓", "héllo wörld ✓"},
	} {
		if got := plainLogText(row.in); got != row.want {
			t.Errorf("%s: plainLogText(%q) = %q; want %q", row.name, row.in, got, row.want)
		}
	}
}

func TestDockerStartFailureLogsAreEscaped(t *testing.T) {
	r := newHelperRig(t)
	r.f.setLogs([]fakeLogLine{{1, "10.0.0.1 - - \"GET /\x1b[2J\x1b]0;pwned\x07 HTTP/1.1\" 400\n"},
		{2, "nginx: [emerg] bad\n"}})
	r.f.setModel(fakeExitsOnStart(1, 50*time.Millisecond, ""))
	h := r.run(actionStart, nil, nil)
	d := h.failed(t, problem.DependencyUnavailable)
	if strings.ContainsAny(d, "\x1b\x07") || strings.ContainsAny(h.log, "\x1b\x07") {
		t.Errorf("a control character reached the detail or the operation log:\ndetail %q\nlog %q", d, h.log)
	}
	if !strings.Contains(d, `GET /\x1b[2J\x1b]0;pwned\x07 HTTP/1.1`) {
		t.Errorf("the detail does not show the escaped request line: %q", d)
	}
}

func TestDockerLifecycleDescriptionsCallLogLinesUntrusted(t *testing.T) {
	for name, desc := range map[string]string{"start": spec.Start.Op().Description, "stop": spec.Stop.Op().Description,
		"restart": spec.Restart.Op().Description} {
		if !strings.Contains(desc, "last log lines, which are container-originated and untrusted") {
			t.Errorf("the %s description does not call the container's log lines untrusted:\n%s", name, desc)
		}
	}
}
