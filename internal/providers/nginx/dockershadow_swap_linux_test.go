// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// The regression test of SEC-1 (planning/nginx-docker-runtime/security-review.md):
// a compromised container swaps an ancestor of container.includeDir for a
// symlink through /proc/<pid>/root while the docker shadow child runs.

package nginx

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// nginx-docker-runtime SEC-1: An ancestor of container.includeDir swapped for a symlink through
// /proc/<pid>/root while the shadow child runs leaves the host directory it points at untouched
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, NFR-2 (D-13, A-27, review F29).
//
// The container's root renames /etc/nginx and a symlink to
// /proc/<test pid>/root/<host tmpfs>, back and forth (renameat2
// RENAME_EXCHANGE), as fast as it can, while whatIfs run. Before the fix the
// child opened container.includeDir a second time by path under the setup
// procfs, which shows the host's processes; when the exchange landed
// between its two opens the path led to <host tmpfs>/conf.d, and the child
// (root, every capability) chowned, chmodded and filled that directory. The
// directory is a decoy with its own mode; the shadow's would be the
// includeDir's.
func TestDockerShadowIncludeDirAncestorSwap(t *testing.T) {
	requireShadowRoot(t)
	r := newDShadowRig(t, fakeOptions{caps: "docker-default", deviceDeny: true})

	hostTmpfs := t.TempDir()
	if err := unix.Mount("tmpfs", hostTmpfs, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "size=1m"); err != nil {
		t.Skipf("cannot mount a host tmpfs for the decoy: %v", err)
	}
	t.Cleanup(func() {
		if err := unix.Unmount(hostTmpfs, unix.MNT_DETACH); err != nil {
			t.Errorf("unmount the decoy tmpfs: %v", err)
		}
	})
	decoy := filepath.Join(hostTmpfs, "conf.d")
	if err := os.Mkdir(decoy, 0o701); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(decoy, 0o701); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(decoy, 4242, 4242); err != nil {
		t.Fatal(err)
	}
	decoyState := func() string {
		var st unix.Stat_t
		if err := unix.Stat(decoy, &st); err != nil {
			return err.Error()
		}
		names, err := os.ReadDir(decoy)
		if err != nil {
			return err.Error()
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "mode %o uid %d gid %d entries", st.Mode&0o7777, st.Uid, st.Gid)
		for _, n := range names {
			sb.WriteString(" " + n.Name())
		}
		return sb.String()
	}
	want := decoyState()
	if !strings.HasPrefix(want, "mode 701 uid 4242 gid 4242 entries") || strings.Contains(want, "conf") {
		t.Fatalf("the decoy starts as %q", want)
	}
	incBefore := treeHashes(t, r.fc.includeDir)

	// /etc/nginx is a directory of the container's root filesystem (the
	// includeDir's bind is under it); /etc/nginx-l is the attacker's link.
	etc := filepath.Join(r.fc.rootfs, "etc")
	dir, link := filepath.Join(etc, "nginx"), filepath.Join(etc, "nginx-l")
	if err := os.Symlink(fmt.Sprintf("/proc/%d/root%s", os.Getpid(), hostTmpfs), link); err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), sync.WaitGroup{}
	done.Add(1)
	go func() {
		defer done.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = unix.Renameat2(unix.AT_FDCWD, dir, unix.AT_FDCWD, link, unix.RENAME_EXCHANGE)
		}
	}()
	stopSwapping := func() {
		select {
		case <-stop:
		default:
			close(stop)
		}
		done.Wait()
	}
	defer stopSwapping()

	const attempts = 250
	deadline := time.Now().Add(150 * time.Second)
	ran, ok := 0, 0
	for i := 0; i < attempts && time.Now().Before(deadline); i++ {
		r.log = &syncBuffer{}
		out, err := r.whatIf(t, validSite)
		ran++
		if err == nil && out.Valid {
			ok++
		}
		if got := decoyState(); got != want {
			stopSwapping()
			t.Fatalf("attempt %d: the host directory %s, which a symlink through /proc/%d/root pointed container.includeDir "+
				"at, changed:\n got  %s\n want %s\n(whatIf: err %v, log:\n%s)", i, decoy, os.Getpid(), got, want, err, r.log)
		}
	}
	stopSwapping()
	t.Logf("%d whatIfs ran under the swap; %d reached a valid verdict", ran, ok)
	if got := decoyState(); got != want {
		t.Errorf("the host directory %s changed:\n got  %s\n want %s", decoy, got, want)
	}
	if got := treeHashes(t, r.fc.includeDir); len(got) != len(incBefore) {
		t.Errorf("the host includeDir changed: %v, was %v", got, incBefore)
	}
}
