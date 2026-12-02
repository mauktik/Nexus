// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Regression tests of the code-review fixes of nginx-docker-runtime (CR-3,
// CR-13). They sit in their own file so the base test files stay as they were.

package nginx

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// resolvingEngine resolves a container reference the way Docker does: an
// exact ID, then a name, then a unique ID prefix. Only ContainerInspect is
// implemented; the embedded nil interface panics on anything else.
type resolvingEngine struct {
	engineAPI
	id, name string
}

func (e *resolvingEngine) ContainerInspect(_ context.Context, ref string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
	if ref == e.id || "/"+strings.TrimPrefix(ref, "/") == e.name || (ref != "" && strings.HasPrefix(e.id, ref)) {
		return client.ContainerInspectResult{Container: container.InspectResponse{ID: e.id, Name: e.name}}, nil
	}
	return client.ContainerInspectResult{}, errNotFoundStub{ref}
}

type errNotFoundStub struct{ ref string }

func (e errNotFoundStub) Error() string { return "No such container: " + e.ref }
func (errNotFoundStub) NotFound()       {}

// TestPinnedInspectByIDPrefix is CR-3: container.name may be any ID prefix
// the Engine resolves, not only 12 to 64 hex digits, and every pinned
// inspect after the first must still accept the container.
func TestPinnedInspectByIDPrefix(t *testing.T) {
	const id = "3f2a9b0c3f2a1111222233334444555566667777888899990000aaaabbbbcccc"
	for _, ref := range []string{"3f2a9b", "3f2a9b0c", "3f2a9b0c3f2a", id, "/3f2a9b"} {
		t.Run(ref, func(t *testing.T) {
			tg := &dockerTarget{eng: &resolvingEngine{id: id, name: "/web"}, name: ref, timeout: time.Second, pin: true}
			for i := range 3 {
				r, err := tg.Inspect(context.Background())
				if err != nil {
					t.Fatalf("inspect %d: %v", i+1, err)
				}
				if r.ID != id {
					t.Errorf("inspect %d: ID %q; want %q", i+1, r.ID, id)
				}
			}
		})
	}
}

// TestPinnedInspectRenamedHexName keeps FR-5 for a name made of hex digits
// that is not an ID prefix: once the container is renamed, it is replaced.
func TestPinnedInspectRenamedHexName(t *testing.T) {
	const id = "aaaaaaaaaaaa1111222233334444555566667777888899990000aaaabbbbcccc"
	eng := &resolvingEngine{id: id, name: "/cafe"}
	tg := &dockerTarget{eng: eng, name: "cafe", timeout: time.Second, pin: true}
	if _, err := tg.Inspect(context.Background()); err != nil {
		t.Fatal(err)
	}
	eng.name = "/other"
	if _, err := tg.Inspect(context.Background()); !errors.Is(err, errContainerReplaced) {
		t.Fatalf("after a rename: %v; want errContainerReplaced", err)
	}
}

// TestExecRuntimeCouldNotStart is CR-13: an exec the runtime could not start
// (exit 126 or 127) is an error, not "valid: false"; a plain nginx -t
// failure (exit 1) still is.
func TestExecRuntimeCouldNotStart(t *testing.T) {
	for _, row := range []struct {
		name, out, errText string
		code               int
		wantErr            bool
	}{
		{"127, the runtime's message", "", "OCI runtime exec failed: exec failed: unable to start container process: exec: \"/usr/sbin/nginx\": stat /usr/sbin/nginx: no such file or directory: unknown\n", 127, true},
		{"126, the runtime's message", "", "OCI runtime exec failed: permission denied\n", 126, true},
		{"127, no output", "", "", 127, true},
		{"1, an invalid configuration", "", "nginx: [emerg] unexpected end of file\nnginx: configuration file /etc/nginx/nginx.conf test failed\n", 1, false},
		{"127, nginx's own text", "", "nginx: [emerg] something else\n", 127, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newFakeEngine(t)
			f.start()
			f.setExecHook(writeHook(row.out, row.errText, row.code))
			out, err := newExecRig(t, f, 10*time.Second).x.Test(context.Background())
			if row.wantErr {
				if err == nil || !strings.Contains(err.Error(), "could not run in container nginx") {
					t.Errorf("Test = %+v, %v; want a could-not-run error", out, err)
				}
				return
			}
			if err != nil || out.Valid {
				t.Errorf("Test = %+v, %v; want Valid false and no error", out, err)
			}
		})
	}
}
