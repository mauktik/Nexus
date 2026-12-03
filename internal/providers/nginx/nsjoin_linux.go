// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package nginx

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// nsFiles are open descriptors of a container's mount, network, UTS, IPC
// and PID namespaces (/proc/<pid>/ns/{mnt,net,uts,ipc,pid}). The user and
// cgroup namespaces are never joined (CON-5, A-45), so there is no field
// for them.
type nsFiles struct{ mnt, net, uts, ipc, pid int }

// joinContainer moves the calling thread into the container's mount,
// network, UTS, IPC and PID namespaces, in that order, then gives it a
// private copy of the container's mount namespace with every mount private,
// so nothing the thread mounts afterwards reaches the container or the host
// (CON-6, OQ-3 revised, D-13). The PID join changes only the thread's
// pid_ns_for_children: the caller keeps its own PID and PID namespace, and a
// process forked from this thread afterwards is born in the container's PID
// namespace (A-43).
//
// The locked-thread contract: the caller has called runtime.LockOSThread
// on the goroutine that runs joinContainer, before the call, and never
// unlocks it. The thread ends with the goroutine (Go terminates a thread
// whose goroutine exits locked; the main thread it parks forever instead,
// so a caller that must not leave the process's thread-group leader in the
// container's namespaces joins on another thread) or with the process. It
// must never be
// returned to the scheduler, whether the join succeeded or failed part way:
// its namespaces are no longer the process's, and after the PID join its
// pid_ns_for_children differs from its PID namespace, so a CLONE_THREAD
// clone from it fails (A-44).
//
// Why this mechanism (CON-6). The kernel refuses a mount-namespace join only
// while the caller's fs_struct is shared (fs/namespace.c mntns_install:
// current->fs->users != 1 gives EINVAL; setns(2)). Go's threads share it,
// because the runtime clones them with CLONE_FS, and unshare(CLONE_FS) on
// the locked thread ends that sharing however many threads the process has
// (prior art: cpuguy83/gonso Set.set). The IPC and PID joins have no
// threading condition (A-43); a PID join applies to children only, which is
// why the shadow child forks nginx from this thread (runc's nsexec forks
// again after its joins for the same reason). The alternatives are
// rejected: a cgo constructor, as runc's nsenter uses, would end the static
// CGO_ENABLED=0 single binary for glibc and musl (FR-38); nsenter(1) can only
// exec a program reachable in the target's mount namespace, so building the
// shadow there would need a second program or a shell (CON-4), and it is not
// guaranteed on Alpine; and Go's SysProcAttr has no setns.
func joinContainer(ns nsFiles) error {
	if err := unix.Unshare(unix.CLONE_FS); err != nil {
		return fmt.Errorf("unsharing the joining thread's filesystem attributes: %w", err)
	}
	if err := unix.Setns(ns.mnt, unix.CLONE_NEWNS); err != nil {
		return fmt.Errorf("setns into the container's mount namespace: %w", err)
	}
	if err := unix.Setns(ns.net, unix.CLONE_NEWNET); err != nil {
		return fmt.Errorf("setns into the container's network namespace: %w", err)
	}
	if err := unix.Setns(ns.uts, unix.CLONE_NEWUTS); err != nil {
		return fmt.Errorf("setns into the container's UTS namespace: %w", err)
	}
	if err := unix.Setns(ns.ipc, unix.CLONE_NEWIPC); err != nil {
		return fmt.Errorf("setns into the container's IPC namespace: %w", err)
	}
	if err := unix.Setns(ns.pid, unix.CLONE_NEWPID); err != nil {
		return fmt.Errorf("setns into the container's PID namespace: %w", err)
	}
	if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
		return fmt.Errorf("making a private copy of the container's mount namespace: %w", err)
	}
	if err := unix.Mount("none", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("making every mount of the copied mount namespace private: %w", err)
	}
	return nil
}
