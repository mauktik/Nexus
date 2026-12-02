// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package nginx

import (
	"fmt"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// joinContainerNoRemount is joinContainer without its last step, the private
// remount of the copied mount namespace: the negative control of
// TestJoinRemountIsolatesSharedBind. It is test code only, with no
// production seam.
func joinContainerNoRemount(ns nsFiles) error {
	if err := unix.Unshare(unix.CLONE_FS); err != nil {
		return fmt.Errorf("unshare(CLONE_FS): %w", err)
	}
	for _, j := range []struct {
		fd    int
		flag  int
		label string
	}{{ns.mnt, unix.CLONE_NEWNS, "mnt"}, {ns.net, unix.CLONE_NEWNET, "net"}, {ns.uts, unix.CLONE_NEWUTS, "uts"},
		{ns.ipc, unix.CLONE_NEWIPC, "ipc"}, {ns.pid, unix.CLONE_NEWPID, "pid"}} {
		if err := unix.Setns(j.fd, j.flag); err != nil {
			return fmt.Errorf("setns %s: %w", j.label, err)
		}
	}
	return unix.Unshare(unix.CLONE_NEWNS)
}

// nginx-docker-runtime CR-7, TC-76 rows: the fake's includeDir bind is a
// shared mount with a peer, as `-v …:…:rshared` makes it, so the copied mount
// namespace stays a peer of the container's. A shadow tmpfs mounted over
// conf.d in the joined copy then changes the container's mount table unless
// joinContainer's MS_REC|MS_PRIVATE remount cut the propagation. The
// control joins without that remount and must change the table, so the
// hazard is real and the check can fail.
func TestJoinRemountIsolatesSharedBind(t *testing.T) {
	requireShadowRoot(t)
	for _, tc := range []struct {
		name       string
		join       func(nsFiles) error
		wantChange bool
	}{
		{"joinContainer keeps a shared bind untouched", joinContainer, false},
		{"control: without the remount the mount propagates", joinContainerNoRemount, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := startFakeContainerWith(t, fakeOptions{sharedIncludeDir: true})
			before := fc.mountinfo(t)
			if conf := mountinfoLine(before, fakeContainerIncludeDir); !strings.Contains(conf, " shared:") {
				t.Fatalf("the fake's %s is not a shared mount, so the case proves nothing:\n%s", fakeContainerIncludeDir,
					before)
			}
			if peer := mountinfoLine(before, "/nexus-peer"); !strings.Contains(peer, " shared:") {
				t.Fatalf("the fake's /nexus-peer is not a peer of the includeDir's bind:\n%s", before)
			}
			err := onLockedThread(func() error {
				ns, err := openNSFiles(fc.pid)
				if err != nil {
					return err
				}
				defer closeNSFiles(ns)
				if err := tc.join(ns); err != nil {
					return err
				}
				return unix.Mount("tmpfs", fakeContainerIncludeDir, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV,
					"size=1m,mode=0700")
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			after := fc.mountinfo(t)
			if changed := after != before; changed != tc.wantChange {
				t.Errorf("the container's mount table changed: %v; want %v\nbefore:\n%s\nafter:\n%s", changed,
					tc.wantChange, before, after)
			}
		})
	}
}

// mountinfoLine is the first line of table whose mount point is dir.
func mountinfoLine(table, dir string) string {
	for _, l := range strings.Split(table, "\n") {
		if f := strings.Fields(l); len(f) > 4 && f[4] == dir {
			return l
		}
	}
	return ""
}
