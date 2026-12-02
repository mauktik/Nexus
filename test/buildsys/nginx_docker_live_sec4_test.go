// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package buildsys

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNginxDockerCheckTranscriptDirOwnership is SEC-4 (security-review.md):
// the default transcript directory is made 0700, and an existing one is
// trusted only when it is a real directory this user owns that group and
// others cannot write. The transcript is appended through one descriptor.
func TestNginxDockerCheckTranscriptDirOwnership(t *testing.T) {
	root := repoRoot(t)
	script := filepath.Join(root, nginxDockerCheck)

	t.Run("fresh directory is 0700", func(t *testing.T) {
		sh := ndShims(t)
		out, code := run(t, sh.work, ndEnv(sh, sh.state), "sh", script)
		if code != 0 {
			t.Fatalf("plan-only exit %d\n%s", code, out)
		}
		fi, err := os.Stat(filepath.Join(sh.work, "nexus-live"))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o700 {
			t.Errorf("nexus-live is %v; want 0700", fi.Mode().Perm())
		}
	})
	t.Run("an own 0700 directory is reused", func(t *testing.T) {
		sh := ndShims(t)
		if err := os.Mkdir(filepath.Join(sh.work, "nexus-live"), 0o700); err != nil {
			t.Fatal(err)
		}
		if out, code := run(t, sh.work, ndEnv(sh, sh.state), "sh", script); code != 0 {
			t.Errorf("exit %d\n%s", code, out)
		}
	})
	for _, row := range []struct {
		name  string
		setup func(t *testing.T, dir string)
	}{
		{"group- or world-writable", func(t *testing.T, dir string) {
			if err := os.Mkdir(dir, 0o777); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o777); err != nil {
				t.Fatal(err)
			}
		}},
		{"group-writable", func(t *testing.T, dir string) {
			if err := os.Mkdir(dir, 0o770); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o770); err != nil {
				t.Fatal(err)
			}
		}},
		{"a symlink to a private directory", func(t *testing.T, dir string) {
			target := filepath.Join(filepath.Dir(dir), "elsewhere")
			if err := os.Mkdir(target, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, dir); err != nil {
				t.Fatal(err)
			}
		}},
		{"owned by another user", func(t *testing.T, dir string) {
			if os.Geteuid() != 0 {
				t.Skip("changing the owner needs root")
			}
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(dir, 4242, 4242); err != nil {
				t.Skipf("chown: %v", err)
			}
		}},
	} {
		t.Run("refused: "+row.name, func(t *testing.T) {
			sh := ndShims(t)
			dir := filepath.Join(sh.work, "nexus-live")
			row.setup(t, dir)
			out, code := run(t, sh.work, ndEnv(sh, sh.state), "sh", script)
			if code != 2 || !strings.Contains(out, "not a real directory owned by you") {
				t.Errorf("exit %d; want 2 and a refusal naming the directory\n%s", code, out)
			}
			if m, _ := filepath.Glob(filepath.Join(dir, "nginx-docker-check-*.txt")); len(m) != 0 {
				t.Errorf("a transcript was written into the refused directory: %v", m)
			}
		})
	}
	t.Run("the transcript is appended through its descriptor", func(t *testing.T) {
		b, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(b), `tee -a "$TRANSCRIPT"`); n != 0 {
			t.Errorf("%d appends re-open the transcript by path (tee -a \"$TRANSCRIPT\")", n)
		}
		if !strings.Contains(string(b), `exec 4>>"$TRANSCRIPT"`) {
			t.Error("the transcript is not opened on a descriptor")
		}
	})
}
