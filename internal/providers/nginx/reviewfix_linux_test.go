// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestContainerCgroupsBoundary is CR-12, added beside TC-128: the mount
// root is matched on a path boundary, a name= hierarchy that is not mounted
// is skipped, and a mount point with a \040 escape is unescaped.
func TestContainerCgroupsBoundary(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, row := range []struct {
		name      string
		line      string
		root      string
		pointDir  string // the mount point's directory under the temp dir
		pointEsc  string // the same, as mountinfo spells it ("" is pointDir)
		mkdirs    []string
		wantLines int
		refused   string
	}{
		{name: "sibling prefix of the root", line: "0::/dockerx/" + id, root: "/docker", pointDir: "cg",
			mkdirs: []string{"x/" + id}, refused: "outside the mount root /docker"},
		{name: "the root itself", line: "0::/docker", root: "/docker", pointDir: "cg", wantLines: 1},
		{name: "below the root", line: "0::/docker/" + id, root: "/docker", pointDir: "cg",
			mkdirs: []string{id}, wantLines: 1},
		{name: "unmounted name= hierarchy is skipped", line: "1:name=other:/" + id, root: "/", pointDir: "cg",
			wantLines: 0},
		{name: "mount point with an escaped space", line: "0::/" + id, root: "/", pointDir: "cg dir",
			pointEsc: `cg\040dir`, mkdirs: []string{id}, wantLines: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := t.TempDir()
			point := filepath.Join(base, row.pointDir)
			if err := os.MkdirAll(point, 0o755); err != nil {
				t.Fatal(err)
			}
			if row.line == "0::/docker" {
				row.mkdirs = []string{"."}
			}
			for _, d := range row.mkdirs {
				if err := os.MkdirAll(filepath.Join(point, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			esc := point
			if row.pointEsc != "" {
				esc = filepath.Join(base, row.pointEsc)
			}
			mi := fmt.Sprintf("30 23 0:26 %s %s rw,nosuid shared:4 - cgroup2 cgroup2 rw,nsdelegate\n", row.root, esc)
			if strings.HasPrefix(row.line, "1:name=") {
				// A line for a hierarchy with no mount, beside a v2 mount that
				// the name= line must not be matched to.
				mi = fmt.Sprintf("30 23 0:26 %s %s rw,nosuid shared:4 - cgroup cgroup rw,memory\n", row.root, esc)
			}
			old := readCgroupFile
			readCgroupFile = func(name string) ([]byte, error) {
				switch name {
				case "/proc/self/mountinfo":
					return []byte(mi), nil
				case "/proc/4242/cgroup":
					return []byte(row.line + "\n"), nil
				}
				return nil, fmt.Errorf("unexpected read of %s", name)
			}
			defer func() { readCgroupFile = old }()
			fdsBefore, err := rawFds()
			if err != nil {
				t.Fatal(err)
			}
			lines, dirs, err := containerCgroups(4242)
			defer closeFiles(dirs)
			if row.refused != "" {
				if err == nil || !strings.Contains(err.Error(), row.refused) {
					t.Errorf("containerCgroups: %v; want a refusal saying %q", err, row.refused)
				}
				if len(lines) != 0 || len(dirs) != 0 {
					t.Errorf("a refusal returned lines %q and %d dirs", lines, len(dirs))
				}
				if after, _ := rawFds(); !slices.Equal(after, fdsBefore) {
					t.Errorf("descriptors %v after the refusal, %v before", after, fdsBefore)
				}
				return
			}
			if err != nil || len(lines) != row.wantLines || len(dirs) != row.wantLines {
				t.Errorf("containerCgroups = %q, %d dirs, %v; want %d lines", lines, len(dirs), err, row.wantLines)
			}
		})
	}
}

// TestUnescape is the mountinfo octal-escape decoder of CR-12.
func TestUnescape(t *testing.T) {
	for in, want := range map[string]string{
		`/a\040b`: "/a b", `plain`: "plain", `\011x`: "\tx", `/end\134`: `/end\`, `a\04`: `a\04`, `\9zz`: `\9zz`,
	} {
		if got := unescape(in); got != want {
			t.Errorf("unescape(%q) = %q; want %q", in, got, want)
		}
	}
}
