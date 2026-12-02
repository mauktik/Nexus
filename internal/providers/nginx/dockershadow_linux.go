// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package nginx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/mauktik/nexus/internal/svcctl"
)

// The docker shadow child (D-13, Data Flow 6 step 4). It joins the
// container as `runc exec` does: on its locked thread it joins the
// container's mount, network, UTS, IPC and PID namespaces (never the user
// or cgroup namespace, CON-5, A-45), builds the include-directory copy in a
// private copy of the mount namespace, moves itself into the container's
// cgroup, and narrows the thread to the container's capability bounding set
// with no_new_privs, the container's AppArmor exec profile and shadowFilter.
// Last it forks nginx -t from that thread, so nginx is born in the
// container's PID namespace and cgroup with the thread's confinement, and it
// passes nginx's exit status on. The PID join applies to the thread's later
// children only, which is why nginx is forked and not exec'd (A-43).
//
// testdata/docker/spike/probe/main.go carries copies of containerCgroups,
// setExecAppArmor, setupProc, enterCgroups, dropSetupProc,
// narrowCredentials and runNginxChild's ForkExec attributes, run on a real
// container by WI 1.4. They must stay identical (TC-125).

// cgMount is one cgroup or cgroup2 mount of /proc/self/mountinfo.
type cgMount struct {
	root, point, fstype string
	opts                map[string]bool
}

// cgroupMounts reads the cgroup and cgroup2 mounts of /proc/self/mountinfo.
func cgroupMounts() ([]cgMount, error) {
	b, err := readCgroupFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	var ms []cgMount
	for _, line := range strings.Split(string(b), "\n") {
		pre, post, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		f, g := strings.Fields(pre), strings.Fields(post)
		if len(f) < 5 || len(g) < 3 || (g[0] != "cgroup" && g[0] != "cgroup2") {
			continue
		}
		m := cgMount{root: unescape(f[3]), point: unescape(f[4]), fstype: g[0], opts: map[string]bool{}}
		for _, o := range strings.Split(g[2], ",") {
			m.opts[o] = true
		}
		ms = append(ms, m)
	}
	return ms, nil
}

// unescape undoes mountinfo's octal escapes (\040 and the like).
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// containerCgroups is the helper's half of Data Flow 6 step 2.2: it selects
// the lines of /proc/<pid>/cgroup to enter, opens each line's directory under
// the helper's cgroup mounts (read from /proc/self/mountinfo), and returns the
// lines and the open directories in the same order. The caller closes the
// files after the child starts.
func containerCgroups(pid int) (lines []string, dirs []*os.File, err error) {
	b, err := readCgroupFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return nil, nil, err
	}
	mounts, err := cgroupMounts()
	if err != nil {
		return nil, nil, err
	}
	fail := func(err error) ([]string, []*os.File, error) {
		for _, d := range dirs {
			_ = d.Close() // read-only directory: a close error loses nothing
		}
		return nil, nil, err
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			return fail(fmt.Errorf("cgroup line %q is malformed", line))
		}
		ctrls, path := parts[1], parts[2]
		var m *cgMount
		hasV1 := false
		for i := range mounts {
			if mounts[i].fstype == "cgroup" {
				hasV1 = true
			}
		}
		if ctrls == "" {
			for i := range mounts {
				if mounts[i].fstype == "cgroup2" {
					m = &mounts[i]
					break
				}
			}
			if m == nil {
				if hasV1 {
					continue // hybrid mode's 0:: line, its hierarchy not mounted
				}
				return fail(fmt.Errorf("cgroup line %q: no cgroup2 mount", line))
			}
		} else {
			for i := range mounts {
				if mounts[i].fstype != "cgroup" {
					continue
				}
				all := true
				for _, c := range strings.Split(ctrls, ",") {
					if !mounts[i].opts[c] {
						all = false
						break
					}
				}
				if all {
					m = &mounts[i]
					break
				}
			}
			if m == nil {
				if strings.HasPrefix(ctrls, "name=") {
					continue // a tracking-only hierarchy that is not mounted
				}
				return fail(fmt.Errorf("cgroup line %q: no mount for its controllers", line))
			}
		}
		// The path must be the mount's root or lie below it: a string prefix
		// alone takes /dockerx for root /docker (CR-12).
		rel, ok := relBeneath(filepath.Clean(path), filepath.Clean(m.root))
		if !ok {
			return fail(fmt.Errorf("cgroup line %q is outside the mount root %s", line, m.root))
		}
		dir := filepath.Join(m.point, rel)
		f, err := os.OpenFile(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return fail(fmt.Errorf("cgroup line %q: %w", line, err))
		}
		lines = append(lines, line)
		dirs = append(dirs, f)
	}
	return lines, dirs, nil
}

// setExecAppArmor writes "exec <profile>" for the calling thread
// (/proc/thread-self/attr/apparmor/exec, else attr/exec): runc's changeOnExec.
func setExecAppArmor(profile string) error {
	data := []byte("exec " + profile)
	fd, err := unix.Open("/proc/thread-self/attr/apparmor/exec", unix.O_WRONLY|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		fd, err = unix.Open("/proc/thread-self/attr/exec", unix.O_WRONLY|unix.O_CLOEXEC, 0)
	}
	if err != nil {
		return err
	}
	_, werr := unix.Write(fd, data)
	cerr := unix.Close(fd)
	if werr != nil {
		return werr
	}
	return cerr
}

// setupProc mounts a fresh procfs over /proc in the private copy (step 4.5)
// and returns the st_dev of the container's procfs under it.
func setupProc() (ctrProcDev uint64, err error) {
	var sfs unix.Statfs_t
	if err := unix.Statfs("/proc", &sfs); err != nil {
		return 0, err
	}
	if sfs.Type != unix.PROC_SUPER_MAGIC {
		return 0, fmt.Errorf("/proc is not a procfs (magic 0x%x)", sfs.Type)
	}
	var st unix.Stat_t
	if err := unix.Stat("/proc", &st); err != nil {
		return 0, err
	}
	if err := unix.Mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return 0, err
	}
	return st.Dev, nil
}

// dropSetupProc detaches it and checks that /proc is ctrProcDev again (4.8).
func dropSetupProc(ctrProcDev uint64) error {
	if err := unix.Unmount("/proc", unix.MNT_DETACH); err != nil {
		return err
	}
	var st unix.Stat_t
	if err := unix.Stat("/proc", &st); err != nil {
		return err
	}
	if st.Dev != ctrProcDev {
		return fmt.Errorf("/proc is st_dev %d after the detach, not the container's %d", st.Dev, ctrProcDev)
	}
	return nil
}

// enterCgroups writes getpid() to cgroup.procs under each directory fd, closes
// them, and requires every line in /proc/self/cgroup (step 4.7).
func enterCgroups(dirs []int, lines []string) error {
	for i, fd := range dirs {
		p, err := unix.Openat(fd, "cgroup.procs", unix.O_WRONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("cgroup %s: %w", lines[i], err)
		}
		_, werr := unix.Write(p, []byte(strconv.Itoa(unix.Getpid())))
		cerr := unix.Close(p)
		if werr != nil {
			return fmt.Errorf("cgroup %s: %w", lines[i], werr)
		}
		if cerr != nil {
			return fmt.Errorf("cgroup %s: %w", lines[i], cerr)
		}
		if err := unix.Close(fd); err != nil {
			return fmt.Errorf("cgroup %s: %w", lines[i], err)
		}
	}
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		have[l] = true
	}
	for _, l := range lines {
		if !have[l] {
			return fmt.Errorf("cgroup line %s is not in /proc/self/cgroup", l)
		}
	}
	return nil
}

// fdHygiene marks every fd above 2 close-on-exec (F12): the image's binary
// runs in the container's confinement but is a child of a host-namespace
// process, so an inherited host directory fd would be a way out of the
// container's root. Before Linux 5.11 (EINVAL or ENOSYS) it walks
// /proc/self/fd, which the setup procfs makes readable.
func fdHygiene() error {
	err := unix.CloseRange(3, ^uint(0), unix.CLOSE_RANGE_CLOEXEC)
	if err == nil || (!errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOSYS)) {
		return err
	}
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return err
	}
	for _, e := range ents {
		fd, err := strconv.Atoi(e.Name())
		if err != nil || fd <= 2 {
			continue
		}
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, unix.FD_CLOEXEC); err != nil && !errors.Is(err, unix.EBADF) {
			return err
		}
	}
	return nil
}

// narrowCredentials: no_new_privs, ambient cleared, bounding set = capBnd,
// effective = permitted = capBnd, inheritable 0 (step 4.9).
func narrowCredentials(capBnd uint64, capLast int) error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		return fmt.Errorf("clearing the ambient set: %w", err)
	}
	for c := 0; c <= capLast; c++ {
		if capBnd&(1<<uint(c)) != 0 {
			continue
		}
		if err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(c), 0, 0, 0); err != nil {
			return fmt.Errorf("dropping capability %d from the bounding set: %w", c, err)
		}
	}
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	data := [2]unix.CapUserData{
		{Effective: uint32(capBnd), Permitted: uint32(capBnd)},
		{Effective: uint32(capBnd >> 32), Permitted: uint32(capBnd >> 32)},
	}
	if err := unix.Capset(&hdr, &data[0]); err != nil {
		return fmt.Errorf("capset: %w", err)
	}
	return nil
}

// termGuard is the docker shadow child's SIGTERM guard (Data Flow 6 step 4,
// "The guard"; A-50, the user's decision of 2026-11-30). The helper starts
// the child with Pdeathsig SIGTERM, and nginx is forked with no death signal
// (Go's pre-exec getppid() check would kill a child born in another PID
// namespace, WI 1.4), so when the helper dies it is this guard that kills
// and reaps nginx. Signals belong to the process, so there is one:
// shadowGuard. One mechanism, a flag checked after the fork: mu is held only
// briefly, never across ForkExec or a wait.
type termGuard struct {
	mu      sync.Mutex
	stopped bool // a SIGTERM has arrived
	pid     int  // nginx's host PID: published by forked, withdrawn by exited; else 0
}

var shadowGuard termGuard

// installTermGuard calls signal.Notify for SIGTERM, never stopped, and starts
// the handler. Under mu the handler sets stopped and, when a PID is
// published, sends kill(pid, SIGKILL) (ESRCH ignored). It never waits and
// never exits the process. Kill target: nginx's host PID, not the group the
// child leads, which a kill would end before it reaped nginx. Without this
// call shadowGuard never changes (TC-134's no-term-guard control, TC-136's
// no-guard scenario).
//
// The handler runs on another thread than the locked one. That thread keeps
// the child's original credentials, with no filter and no AppArmor exec
// label, and is in the host's PID namespace, as every thread of the child
// is (A-43), so the PID ForkExec returned names nginx there. The handler
// goroutine lives as long as the process: the child exits right after the
// fork and relay, and an unstopped Notify is what keeps a later SIGTERM from
// taking the default action.
func installTermGuard() {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM)
	go func() {
		for range sigs {
			shadowGuard.terminate()
		}
	}()
}

// terminate is the handler's body: it records the SIGTERM and kills a
// published nginx.
func (g *termGuard) terminate() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stopped = true
	if g.pid > 0 {
		// The PID is published only while nginx is unreaped, so it names
		// nginx. ESRCH is ignored, and no other error leaves anything to do
		// here: the locked thread's wait ends with nginx either way.
		_ = syscall.Kill(g.pid, syscall.SIGKILL)
	}
}

// stopping reports, under mu, whether a SIGTERM has arrived. runNginxChild
// checks it right before ForkExec, and forks nothing when it is true.
func (g *termGuard) stopping() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stopped
}

// forked publishes pid under mu, unless a SIGTERM arrived during the fork.
// Then it returns false, and the caller kills pid, waits for it and stops.
func (g *termGuard) forked(pid int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		return false
	}
	g.pid = pid
	return true
}

// exited withdraws the PID under mu. The caller calls it after waitid(WNOWAIT)
// saw nginx exit and before Wait4 reaps it, so the handler never kills a PID
// that Wait4 has reaped.
func (g *termGuard) exited() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pid = 0
}

// errShadowStopped and shadowTermExit end the child after a SIGTERM: a last
// line "error <text>" on fd 3, nothing on fds 1 and 2, and exit status 143
// (128 + SIGTERM; the child's error exit is 1). Tests read the constant,
// never a typed number.
var errShadowStopped = errors.New("the shadow test's child received SIGTERM")

const shadowTermExit = 143

// Test-only hooks: nil in production, set only from _test.go files, like the
// pidfdOpen and managedUID seams. runNginxChild calls beforeNginxFork right
// before the guard's check before the fork, and afterNginxForkReturn right
// after ForkExec returns and before forked(pid) (TC-136).
var (
	beforeNginxFork      func()
	afterNginxForkReturn func(pid int)
)

// statusReported marks an error whose "error" status line runNginxChild has
// already written on fd 3, so shadowChild writes no second one.
type statusReported struct{ err error }

func (e statusReported) Error() string { return e.err.Error() }
func (e statusReported) Unwrap() error { return e.err }

// nginxForkAttr is runNginxChild's ForkExec attributes (Data Flow 6 step
// 4.11): only fds 0, 1 and 2 cross (the helper's output pipes and its
// /dev/null; F12), the cwd is the container's root, the environment is
// nginxEnv(), and Sys is nil. No Pdeathsig: with it, Go's forked child
// compares getppid() with its parent's PID before execve, and a child born
// in the container's PID namespace reads 0 and kills itself (A-2; Go 1.26.11
// src/syscall/exec_linux.go lines 281-282 and 549-561; Replanning (spike,
// WI 1.4)). No other SysProcAttr field either: UseCgroupFD would make Go
// fork with clone3, which shadowFilter answers ENOSYS (A-44, A-45).
func nginxForkAttr() *syscall.ProcAttr {
	return &syscall.ProcAttr{
		Dir:   "/",
		Env:   nginxEnv(),
		Files: []uintptr{0, 1, 2},
	}
}

// runNginxChild forks nginx -t from the calling (locked) thread with
// syscall.ForkExec (Files 0, 1, 2; Dir "/"; Sys nil, so no Pdeathsig: Go's
// pre-exec getppid() check would kill a child born in another PID namespace,
// WI 1.4) and waits for it on the same goroutine (steps 4.11 and 4.12). In
// order: beforeNginxFork, shadowGuard.stopping(), ForkExec,
// afterNginxForkReturn(pid), shadowGuard.forked(pid), the exec line on
// status, waitid(WNOWAIT), shadowGuard.exited(), Wait4. A failure after the
// fork kills nginx before the wait. It writes on status only, never on fds 1
// and 2. After a SIGTERM, once nginx is reaped or was never forked, it writes
// the last line "error <errShadowStopped>" on status and returns
// (shadowTermExit, errShadowStopped).
//
// On a normal exit of nginx the exit code is nginx's, and nothing follows
// the exec line: the helper reads "exec, then the exit code" as the verdict.
// Any other error is returned as statusReported, its "error" line written,
// with exit code 1.
//
// Between the fork and the reap nothing is written on fds 1 and 2: their
// reader is the helper, and Go ends a process that writes to a broken pipe
// on fd 1 or 2 with SIGPIPE (Go 1.26.11 src/os/signal/doc.go), which would
// kill the child before it could kill nginx.
func runNginxChild(nginx string, status io.Writer) (exitCode int, err error) {
	if beforeNginxFork != nil {
		beforeNginxFork()
	}
	if shadowGuard.stopping() {
		return shadowStop(status)
	}
	pid, err := syscall.ForkExec(nginx, []string{nginx, "-t"}, nginxForkAttr())
	if err != nil {
		if shadowGuard.stopping() {
			return shadowStop(status)
		}
		if errors.Is(err, syscall.EAGAIN) {
			return 1, reportStatus(status, fmt.Errorf("the nginx binary %s cannot be run: %v (the container's "+
				"pids limit may be reached)", nginx, err))
		}
		return 1, reportStatus(status, fmt.Errorf("the nginx binary %s cannot be run: %v", nginx, err))
	}
	if afterNginxForkReturn != nil {
		afterNginxForkReturn(pid)
	}
	if !shadowGuard.forked(pid) {
		// A SIGTERM landed while ForkExec ran: the handler found no PID to
		// kill. ForkExec returned after nginx's exec, so this reaches nginx.
		killUnreaped(pid)
		_, _ = reapNginx(pid) // the stop is the outcome: a reap error changes nothing the helper reads
		return shadowStop(status)
	}
	if _, werr := io.WriteString(status, shadowExec+"\n"); werr != nil {
		killUnreaped(pid)
		_, rerr := reapNginx(pid)
		if shadowGuard.stopping() {
			return shadowStop(status)
		}
		return 1, reportStatus(status, errors.Join(fmt.Errorf("status: %w", werr), rerr))
	}
	ws, err := reapNginx(pid)
	switch {
	case shadowGuard.stopping():
		return shadowStop(status)
	case err != nil:
		return 1, reportStatus(status, err)
	case ws.Signaled():
		name := unix.SignalName(ws.Signal())
		if name == "" {
			name = strconv.Itoa(int(ws.Signal()))
		}
		return 1, reportStatus(status, fmt.Errorf("the shadow nginx -t was killed by signal %s", name))
	}
	return ws.ExitStatus(), nil
}

// reapNginx waits for nginx on the locked goroutine, in three calls, each
// retried on EINTR: waitid(P_PID, pid, WEXITED|WNOWAIT) until nginx exits,
// without reaping it; then shadowGuard.exited(), which withdraws the PID
// from the handler; then Wait4, which reaps it. So the handler can kill only
// an unreaped nginx. A waitid failure kills nginx first, so Wait4 never
// waits on a running one; Wait4 runs on every path.
func reapNginx(pid int) (syscall.WaitStatus, error) {
	var info unix.Siginfo
	werr := ignoringEINTR(func() error {
		return unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
	})
	if werr != nil {
		killUnreaped(pid)
		werr = fmt.Errorf("waiting for the shadow nginx -t: %w", werr)
	}
	shadowGuard.exited()
	var ws syscall.WaitStatus
	rerr := ignoringEINTR(func() error {
		_, err := syscall.Wait4(pid, &ws, 0, nil)
		return err
	})
	if rerr != nil {
		rerr = fmt.Errorf("reaping the shadow nginx -t: %w", rerr)
	}
	return ws, errors.Join(werr, rerr)
}

// killUnreaped sends SIGKILL to the forked nginx, which the caller has not
// reaped, so its PID cannot name another process. An error means it is
// already gone, and the wait that follows ends either way.
func killUnreaped(pid int) {
	_ = syscall.Kill(pid, syscall.SIGKILL) // ESRCH: already exited; the wait reaps it
}

// shadowStop ends the child after a SIGTERM (the guard's stop): the last
// status line names errShadowStopped. A write error is ignored: an EPIPE
// means the helper is dead, and there is no one left to tell.
func shadowStop(status io.Writer) (int, error) {
	_, _ = io.WriteString(status, shadowError+" "+errShadowStopped.Error()+"\n") // EPIPE: the helper is gone
	return shadowTermExit, errShadowStopped
}

// reportStatus writes err as the last "error" status line and returns it as
// statusReported. A write error is joined to err, which shadowChild then
// reports on stderr.
func reportStatus(status io.Writer, err error) error {
	if _, werr := io.WriteString(status, shadowError+" "+strings.ReplaceAll(err.Error(), "\n", " ")+"\n"); werr != nil {
		err = errors.Join(err, fmt.Errorf("status: %w", werr))
	}
	return statusReported{err}
}

// shadowExecNginxDocker is the docker child path, Data Flow 6 step 4. Its
// first call is installTermGuard(), before runtime.LockOSThread(). The
// thread it locks joins the container and narrows its credentials, so it
// is never unlocked (joinContainer's locked-thread contract): it ends with
// the process. It returns nginx's exit code, or a step's error, after which
// nothing was forked; each step's error is named.
func shadowExecNginxDocker(dir string, status io.Writer) (exitCode int, err error) {
	installTermGuard()
	runtime.LockOSThread()
	in, err := readShadowInput(dir)
	if err != nil {
		return 1, err
	}
	if in.Docker == nil {
		return 1, fmt.Errorf("%s has no docker member", shadowInputFile)
	}
	d := *in.Docker
	ctrProcDev, err := dockerShadowCopy(dir, in)
	if err != nil {
		return 1, err
	}
	dirs := make([]int, len(d.Cgroups))
	for i := range dirs {
		dirs[i] = shadowCgroupFd + i
	}
	if err := enterCgroups(dirs, d.Cgroups); err != nil {
		return 1, fmt.Errorf("entering the container's cgroup: %w", err)
	}
	if err := fdHygiene(); err != nil {
		return 1, fmt.Errorf("marking every descriptor above 2 close-on-exec: %w", err)
	}
	if err := dropSetupProc(ctrProcDev); err != nil {
		return 1, fmt.Errorf("detaching the setup procfs: %w", err)
	}
	if err := narrowCredentials(d.CapBnd, d.CapLast); err != nil {
		return 1, fmt.Errorf("narrowing the credentials to the container's bounding set %016x: %w", d.CapBnd, err)
	}
	if err := installShadowFilter(); err != nil {
		return 1, fmt.Errorf("installing the shadow seccomp filter: %w", err)
	}
	return runNginxChild(in.Nginx, status)
}

// dockerShadowCopy runs Data Flow 6 steps 4.1 to 4.6 on the locked thread:
// it opens the candidate and the host includeDir, sets the AppArmor exec
// profile, joins the container, opens the container's includeDir under the
// container's own /proc and checks it is the host includeDir's bind, mounts
// the setup procfs, and builds the copy on a tmpfs over the container's
// includeDir in the private mount namespace. It returns the st_dev of the
// container's procfs for dropSetupProc. Every file it opens is closed when
// it returns.
func dockerShadowCopy(dir string, in shadowInput) (ctrProcDev uint64, err error) {
	d := in.Docker
	candidate, err := os.OpenFile(filepath.Join(dir, shadowCandidateFile), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return 0, fmt.Errorf("the candidate: %w", err)
	}
	defer candidate.Close()
	host, err := shadowOpenDir(unix.AT_FDCWD, in.IncludeDir, false)
	if err != nil {
		return 0, fmt.Errorf("includeDir %s cannot be opened as a directory (not through a symlink): %w",
			in.IncludeDir, err)
	}
	defer unix.Close(host)
	var hostSt unix.Stat_t
	if err := unix.Fstat(host, &hostSt); err != nil {
		return 0, fmt.Errorf("includeDir %s: %w", in.IncludeDir, err)
	}

	if d.AppArmor != "" {
		if err := setExecAppArmor(d.AppArmor); errors.Is(err, unix.ENOENT) {
			return 0, fmt.Errorf("setting the AppArmor exec profile %s: %w (the profile is not loaded)", d.AppArmor, err)
		} else if err != nil {
			return 0, fmt.Errorf("setting the AppArmor exec profile %s: %w", d.AppArmor, err)
		}
	}

	jerr := joinContainer(nsFiles{mnt: shadowNSFd, net: shadowNSFd + 1, uts: shadowNSFd + 2, ipc: shadowNSFd + 3,
		pid: shadowNSFd + 4})
	var cerr error
	for fd := shadowNSFd; fd < shadowCgroupFd; fd++ {
		cerr = errors.Join(cerr, unix.Close(fd))
	}
	switch {
	case errors.Is(jerr, unix.EPERM):
		return 0, fmt.Errorf("joining the container: %w (the shadow test needs root, with CAP_SYS_ADMIN)", jerr)
	case jerr != nil:
		return 0, fmt.Errorf("joining the container: %w", jerr)
	case cerr != nil:
		return 0, fmt.Errorf("closing the container's namespace descriptors: %w", cerr)
	}

	// Under the container's own /proc, before the setup procfs: a path
	// through /proc never reaches a host process (F29).
	inc, err := shadowOpenDir(unix.AT_FDCWD, d.ContainerIncludeDir, false)
	if err != nil {
		return 0, fmt.Errorf("the container's includeDir %s cannot be opened as a directory (not through a "+
			"symlink): %w", d.ContainerIncludeDir, err)
	}
	defer unix.Close(inc)
	var incSt unix.Stat_t
	if err := unix.Fstat(inc, &incSt); err != nil {
		return 0, fmt.Errorf("the container's includeDir %s: %w", d.ContainerIncludeDir, err)
	}
	if incSt.Dev != hostSt.Dev || incSt.Ino != hostSt.Ino {
		return 0, fmt.Errorf("the container's includeDir %s is not includeDir %s: device and inode differ "+
			"(%d:%d, not %d:%d)", d.ContainerIncludeDir, in.IncludeDir, incSt.Dev, incSt.Ino, hostSt.Dev, hostSt.Ino)
	}

	ctrProcDev, err = setupProc()
	if err != nil {
		return 0, fmt.Errorf("mounting the setup procfs: %w", err)
	}
	// The tmpfs is made detached and attached to inc by descriptor, and
	// the shadow descriptor is the mount's own root. No path is resolved
	// again after the setup procfs is mounted: a path walk then goes through
	// container-controlled directories under a procfs that shows the
	// host's processes (a swapped ancestor of the includeDir could lead
	// /proc/<pid>/root into the host), while the child still holds every
	// capability.
	shadow, err := mountShadowTmpfs(inc, in.SizeBytes)
	if err != nil {
		return 0, fmt.Errorf("the shadow tmpfs on the container's includeDir %s: %w", d.ContainerIncludeDir, err)
	}
	defer unix.Close(shadow)
	var sfs unix.Statfs_t
	if err := unix.Fstatfs(shadow, &sfs); err != nil {
		return 0, fmt.Errorf("the shadow tmpfs: %w", err)
	}
	if sfs.Type != unix.TMPFS_MAGIC {
		return 0, fmt.Errorf("the container's includeDir %s is not the shadow tmpfs after its mount (magic 0x%x)",
			d.ContainerIncludeDir, sfs.Type)
	}
	var shSt unix.Stat_t
	if err := unix.Fstat(shadow, &shSt); err != nil {
		return 0, fmt.Errorf("the shadow tmpfs: %w", err)
	}
	if shSt.Dev == incSt.Dev {
		return 0, fmt.Errorf("the shadow tmpfs is on the includeDir's device %d", incSt.Dev)
	}
	if err := unix.Fchown(shadow, int(incSt.Uid), int(incSt.Gid)); err != nil {
		return 0, fmt.Errorf("the shadow's owner: %w", err)
	}
	if err := unix.Fchmod(shadow, incSt.Mode&0o7777); err != nil {
		return 0, fmt.Errorf("the shadow's mode: %w", err)
	}
	if err := copyTopLevel(inc, shadow, in); err != nil {
		return 0, shadowFull(err, in)
	}
	if err := placeCandidateFrom(candidate, shadow, in.Name); err != nil {
		return 0, shadowFull(err, in)
	}
	return ctrProcDev, nil
}

// mountShadowTmpfs mounts a fresh tmpfs of size bytes over the directory inc
// with the new mount API (Linux 5.2 or later), so that no path names the
// mountpoint or the new mount: fsopen/fsmount make the tmpfs detached,
// move_mount attaches it to the directory inc is open on, and the returned
// descriptor is the tmpfs's root. A kernel without the API refuses (ENOSYS),
// it does not fall back to mount(2) on a path.
func mountShadowTmpfs(inc int, size int64) (shadow int, err error) {
	fsfd, err := unix.Fsopen("tmpfs", unix.FSOPEN_CLOEXEC)
	if errors.Is(err, unix.ENOSYS) {
		return -1, fmt.Errorf("fsopen: %w (the shadow test needs the new mount API, Linux 5.2 or later; it never "+
			"mounts by path)", err)
	}
	if err != nil {
		return -1, fmt.Errorf("fsopen: %w", err)
	}
	defer unix.Close(fsfd)
	if err := unix.FsconfigSetString(fsfd, "size", strconv.FormatInt(size, 10)); err != nil {
		return -1, fmt.Errorf("fsconfig size: %w", err)
	}
	if err := unix.FsconfigSetString(fsfd, "mode", "0700"); err != nil {
		return -1, fmt.Errorf("fsconfig mode: %w", err)
	}
	if err := unix.FsconfigCreate(fsfd); err != nil {
		return -1, fmt.Errorf("fsconfig create: %w", err)
	}
	mfd, err := unix.Fsmount(fsfd, unix.FSMOUNT_CLOEXEC, unix.MOUNT_ATTR_NOSUID|unix.MOUNT_ATTR_NODEV)
	if err != nil {
		return -1, fmt.Errorf("fsmount: %w", err)
	}
	defer unix.Close(mfd)
	if err := unix.MoveMount(mfd, "", inc, "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH); err != nil {
		return -1, fmt.Errorf("move_mount: %w", err)
	}
	// fsmount's descriptor is O_PATH, which fchown and fchmod refuse; "."
	// of that descriptor is the same root, opened for use, with no walk.
	shadow, err = shadowOpenDir(mfd, ".", false)
	if err != nil {
		return -1, fmt.Errorf("open the shadow tmpfs: %w", err)
	}
	return shadow, nil
}

// statStartTime is the start time (field 22, in clock ticks since boot) of
// /proc/<pid>/stat, a string: the comm field can hold spaces and parentheses,
// so the fields are counted after its last closing parenthesis.
func statStartTime(pid int) (string, error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", err
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return "", fmt.Errorf("/proc/%d/stat has no comm field", pid)
	}
	f := strings.Fields(string(b[i+1:])) // f[0] is field 3, the state
	if len(f) < 20 {
		return "", fmt.Errorf("/proc/%d/stat has %d fields after comm, want 20 or more", pid, len(f))
	}
	return f[19], nil
}

// ---- The helper's side (Data Flow 6 steps 1 to 3) ----

// readCgroupFile reads /proc/<pid>/cgroup and /proc/self/mountinfo for
// containerCgroups. It is a test seam, set only from _test.go files, like
// pidfdOpen.
var readCgroupFile = os.ReadFile

// dockerShadow is the docker mode's ShadowTester (D-13): the shadow child
// joins the container t pins, instead of making a mount namespace of its
// own. Its shadowBin fields are the host side: includeDir is the host's
// include directory, and nginx is container.nginx, which the child runs
// inside the container.
type dockerShadow struct {
	shadowBin
	t                   *dockerTarget
	containerIncludeDir string
}

// dockerShadowFor is newDockerShadowTester's tester on Linux.
func dockerShadowFor(dir string, in helperInput, out io.Writer, d *dockerEnv) ShadowTester {
	s := dockerShadow{shadowBin: shadowBin{exe: shadowExe, dir: dir, includeDir: in.Settings.IncludeDir,
		testTimeout: in.Settings.TestTimeout, log: out}, t: d.target}
	if in.Container != nil {
		s.nginx, s.containerIncludeDir = in.Container.Nginx, in.Container.IncludeDir
	}
	return s
}

// Test runs `nginx -t` inside the container with candidatePath's bytes at
// container.includeDir/presentedName, bounded by one testTimeout context
// that covers the inspects and the child (Data Flow 6). Nothing in the host
// includeDir, the host's mounts, or the container's own mount namespace or
// root changes. An invalid configuration is a TestOutput with Valid false;
// the error is for a test that could not run.
func (s dockerShadow) Test(ctx context.Context, presentedName, candidatePath string) (TestOutput, error) {
	if err := checkBaseName(presentedName); err != nil {
		return TestOutput{}, fmt.Errorf("shadow test: %w", err)
	}
	if !filepath.IsAbs(s.nginx) {
		return TestOutput{}, fmt.Errorf("refusing to run nginx %q: the path must be absolute", s.nginx)
	}
	if err := s.cleanup(); err != nil {
		return TestOutput{}, fmt.Errorf("shadow test: a previous test's files remain: %v", err)
	}
	defer func() {
		if err := s.cleanup(); err != nil && s.log != nil {
			say(s.log, "nginx-op: shadow test: %v", err)
		}
	}()
	bounded, cancel := context.WithTimeout(ctx, s.testTimeout)
	defer cancel()
	docker, files, err := s.prepare(bounded)
	if err != nil {
		return TestOutput{}, err
	}
	if err := s.stage(presentedName, candidatePath, &docker); err != nil {
		closeFiles(files)
		return TestOutput{}, err
	}
	return s.run(ctx, bounded, files)
}

// prepare is the inspect, open, inspect sandwich (Data Flow 6 step 2; ASM-4,
// D-4) on the pinned container, within ctx. It returns shadow.json's docker
// member and the files the child gets after the status pipe: the
// container's mnt, net, uts, ipc and pid namespaces, then one cgroup
// directory per cgroups line. On a refusal every file it opened is closed,
// and nothing was started.
func (s dockerShadow) prepare(ctx context.Context) (dockerShadowInput, []*os.File, error) {
	name := s.t.ref()
	first, err := s.t.Inspect(ctx)
	if err != nil {
		return dockerShadowInput{}, nil, fmt.Errorf("container %s could not be inspected for the shadow test: %v; "+
			"nothing was tested", name, err)
	}
	st := dockerStatus(first)
	switch {
	case st.State != svcctl.Running || first.State == nil || first.State.Pid <= 0:
		return dockerShadowInput{}, nil, fmt.Errorf("container %s is %s (docker: %s): the shadow test runs inside "+
			"the running container; nothing was tested", name, st.State, st.Raw)
	case first.ProcessLabel != "":
		// A-49: the child cannot apply an SELinux label, and a test
		// without it would run outside the container's confinement.
		return dockerShadowInput{}, nil, fmt.Errorf("container %s runs with the SELinux label %s; the docker shadow "+
			"test does not apply SELinux labels; nothing was tested", name, first.ProcessLabel)
	}
	pid, started := first.State.Pid, first.State.StartedAt
	d := dockerShadowInput{ContainerIncludeDir: s.containerIncludeDir}
	if p := first.AppArmorProfile; p != "unconfined" {
		d.AppArmor = p
	}
	var files []*os.File
	fail := func(err error) (dockerShadowInput, []*os.File, error) {
		closeFiles(files)
		return dockerShadowInput{}, nil, err
	}
	// Pin the process, not the number (SEC-2). The pidfd does not keep the
	// number from being reused: the kernel frees the PID when the process is
	// reaped, whatever pidfds remain. What makes this safe is the liveness
	// check through the pidfd below (signal 0 after the reads): if the pinned
	// process is still unreaped then, the number named it for every
	// /proc/<pid> file read before. Do not drop that check as redundant. The
	// Engine's second inspect, which can lag the kernel, is no longer the
	// only guard.
	pfd, err := pidfdOpen(pid, 0)
	if err != nil {
		if errors.Is(err, unix.ENOSYS) {
			err = fmt.Errorf("%w (the shadow test pins the container's main process by pidfd: Linux 5.3 or later)", err)
		}
		return fail(fmt.Errorf("the main process %d of container %s cannot be pinned: %v; nothing was tested", pid,
			name, err))
	}
	defer func() { _ = unix.Close(pfd) }()
	startTime, err := statStartTime(pid)
	if err != nil {
		return fail(fmt.Errorf("the start time of container %s's main process %d: %v; nothing was tested", name, pid,
			err))
	}
	for _, ns := range []string{"mnt", "net", "uts", "ipc", "pid"} {
		f, err := os.OpenFile(fmt.Sprintf("/proc/%d/ns/%s", pid, ns), os.O_RDONLY|syscall.O_CLOEXEC, 0)
		if err != nil {
			return fail(fmt.Errorf("the %s namespace of container %s's main process %d cannot be opened: %v; "+
				"nothing was tested", ns, name, pid, err))
		}
		files = append(files, f)
	}
	if d.CapBnd, err = statusCapBnd(pid); err != nil {
		return fail(fmt.Errorf("the capability bounding set of container %s's main process %d: %v; nothing was "+
			"tested", name, pid, err))
	}
	if d.CapLast, err = capLastCap(); err != nil {
		return fail(fmt.Errorf("the host's last capability: %v; nothing was tested", err))
	}
	lines, dirs, err := containerCgroups(pid)
	files = append(files, dirs...)
	if err != nil {
		return fail(fmt.Errorf("the cgroup of container %s's main process %d: %v; nothing was tested", name, pid,
			err))
	}
	d.Cgroups = lines
	if err := unix.PidfdSendSignal(pfd, 0, nil, 0); err != nil {
		return fail(fmt.Errorf("the main process %d of container %s exited while the shadow test was being "+
			"prepared: %v; nothing was tested", pid, name, err))
	}
	if now, err := statStartTime(pid); err != nil || now != startTime {
		return fail(fmt.Errorf("process %d is not the one the shadow test pinned (start time %q, then %q, %v): "+
			"the container's main process exited and its PID was reused; nothing was tested", pid, startTime, now, err))
	}
	again, err := s.t.Inspect(ctx)
	if err != nil {
		return fail(fmt.Errorf("container %s could not be inspected again for the shadow test: %v; nothing was "+
			"tested", name, err))
	}
	if dockerStatus(again).State != svcctl.Running || again.State == nil || again.State.Pid != pid ||
		again.State.StartedAt != started {
		return fail(fmt.Errorf("container %s restarted while the shadow test was being prepared; nothing was "+
			"tested", name))
	}
	return d, files, nil
}

// statusCapBnd is the CapBnd of /proc/<pid>/status.
func statusCapBnd(pid int) (uint64, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, err
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "CapBnd:"); ok {
			return strconv.ParseUint(strings.TrimSpace(v), 16, 64)
		}
	}
	return 0, errors.New("no CapBnd line")
}

// capLastCap is /proc/sys/kernel/cap_last_cap.
func capLastCap() (int, error) {
	b, err := os.ReadFile("/proc/sys/kernel/cap_last_cap")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(b)))
}

// closeFiles closes the helper's copies of the child's descriptors. They
// are read-only namespace and directory handles, so a close error loses
// nothing.
func closeFiles(files []*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}

// command builds the docker shadow child's command without starting it:
// nexusd nginx-op shadow-test --dir D, with Setpgid, Pdeathsig SIGTERM,
// ExtraFiles extra ([status, mnt, net, uts, ipc, pid, cgroup dirs…]), Cancel
// kill(-pid, SIGKILL) and WaitDelay (Data Flow 6 step 3). No Unshareflags:
// the child joins the container's namespaces instead. The SIGTERM is what
// the child's guard catches to kill and reap its nginx when the helper dies
// (A-50); the child shares the helper's PID namespace, so Go's pre-exec
// getppid() check passes (A-2).
func (s dockerShadow) command(ctx context.Context, extra []*os.File) *exec.Cmd {
	cmd := exec.CommandContext(ctx, s.exe, HelperCommand, "shadow-test", "--dir", s.dir)
	cmd.Env = nginxEnv()
	cmd.Dir = "/"
	cmd.ExtraFiles = extra
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = waitDelay
	return cmd
}

// run starts the child with files after the status pipe, closes the
// helper's copies of files right after the start, whatever it returned, and
// reads the verdict once reapGroup has reaped the child.
//
// The child's death signal fires when the thread that forked it exits, not
// the process (Go 1.26.11 src/syscall/exec_linux.go lines 92-95,
// go.dev/issue/27505). So the thread is locked before the start and stays
// locked, with no other goroutine on it, until reapGroup has returned: it
// ends before the reap only with the whole helper, the case the death
// signal is for (A-50).
func (s dockerShadow) run(ctx, bounded context.Context, files []*os.File) (TestOutput, error) {
	r, w, err := os.Pipe()
	if err != nil {
		closeFiles(files)
		return TestOutput{}, fmt.Errorf("shadow test: %w", err)
	}
	defer r.Close()
	out := &capWriter{max: TestOutputCap, tee: s.log}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cmd := s.command(bounded, append([]*os.File{w}, files...))
	cmd.Stdout, cmd.Stderr = out, out
	err = cmd.Start()
	if cerr := w.Close(); err == nil && cerr != nil {
		err = cerr
	}
	closeFiles(files)
	if err != nil {
		if cmd.Process != nil {
			_ = reapGroup(cmd) // the pipe's close failed after the start: nothing may outlive the test
		}
		return TestOutput{}, fmt.Errorf("the shadow test could not start: %v", err)
	}
	werr := reapGroup(cmd)
	return shadowVerdict(ctx, bounded, cmd, werr, r, out, s.testTimeout)
}

// reapGroup is the helper's wait for the docker shadow child (Data Flow 6
// step 3, A-48). It blocks in waitid(P_PID, pid, WEXITED|WNOWAIT) until the
// child exits, for any reason, without reaping it; sends SIGKILL to the
// child's process group (-pid; ESRCH ignored); then returns cmd.Wait(). The
// unreaped child pins its PID, so -pid names only its own group, which
// still holds any nginx the child forked: a fork keeps the caller's process
// group whatever its PID namespace. So cmd.Wait never waits out WaitDelay
// for an orphaned nginx that holds the output pipes, and nothing the child
// started outlives it while the helper lives. The host shadow does not call
// it: its child execs nginx itself.
func reapGroup(cmd *exec.Cmd) error {
	pid := cmd.Process.Pid
	var info unix.Siginfo
	werr := ignoringEINTR(func() error {
		return unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
	})
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		werr = errors.Join(werr, fmt.Errorf("killing the shadow test's process group %d: %w", pid, err))
	}
	if werr != nil {
		// The child may still run: the group kill above ends it, and the
		// Wait below reaps it.
		return errors.Join(fmt.Errorf("waiting for the shadow test's child: %w", werr), cmd.Wait())
	}
	return cmd.Wait()
}
