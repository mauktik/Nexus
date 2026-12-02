// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Command probe is the root probe of the nginx-docker-runtime contract spike
// (WI 1.4). spike.sh runs it as root on the Docker host against a real
// official-image container; see ../README.md. Each subcommand prints one
// key=value per line, which spike.sh scrubs before it writes a readback:
//
//	probe hostdial --port N
//	probe join --pid P --joins 100 --busy 32 --port N --marker M
//	probe confine --pid P --apparmor PROFILE --sleep PATH [--neg-pdeathsig]
//	probe devino --pid P --host-dir DIR --ctr-dir DIR
//	probe tmpfs --pid P --dir DIR --marker M
//	probe pidfd-kill --pid X --ns pid:[N] --exe PATH --cmdline 'sleep 30'
//
// The sequences below are copies of the shipped ones and must stay
// identical to them:
//   - joinContainer is nsjoin_linux.go's (WI 5.1; TC-118);
//   - pidfdKill is the kill of dockerexec_linux.go (WI 2.3; TC-119);
//   - containerCgroups, setExecAppArmor, setupProc, enterCgroups,
//     dropSetupProc, narrowCredentials and runNginxChild's ForkExec
//     attributes are dockershadow_linux.go's, and shadowFilter and
//     installShadowFilter are shadowseccomp_linux.go's (WI 5.2; TC-125).
//
// The /tmp block node of confine and its sacrificial filter goroutine are
// spike-only, with no shipped counterpart. So is forkNegPdeathsig, the
// negative control's fork under --neg-pdeathsig, which carries the
// attribute the first run falsified and is excluded from TC-125's parity.
//
// Every reachability check dials synchronously on the goroutine that holds
// the joined thread (review F17): a socket belongs to the network namespace
// of the thread that creates it, and net/http dials on goroutines of its
// own, so it is not used.
//
// It lives under testdata so that go build ./... and go vet ./... skip it.
// Build it with CGO_ENABLED=0 GOOS=linux go build -trimpath.
package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: probe hostdial|join|confine|devino|tmpfs|pidfd-kill [flags]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "hostdial":
		err = cmdHostdial(os.Args[2:])
	case "join":
		err = cmdJoin(os.Args[2:])
	case "confine":
		err = cmdConfine(os.Args[2:])
	case "devino":
		err = cmdDevino(os.Args[2:])
	case "tmpfs":
		err = cmdTmpfs(os.Args[2:])
	case "pidfd-kill":
		err = cmdPidfdKill(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "probe: unknown subcommand %q\n", os.Args[1])
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "probe %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}

// kv collects the output lines. The joined and confined goroutines add to
// it too, so it is locked; it is written once, at the end.
type kv struct {
	mu    sync.Mutex
	lines []string
}

func (o *kv) add(key, value string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.lines = append(o.lines, key+"="+value)
}

func (o *kv) write() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, err := io.WriteString(os.Stdout, strings.Join(o.lines, "\n")+"\n")
	return err
}

// errName is "ok" for nil, the errno's name for a system call error, and
// the error text otherwise.
func errName(err error) string {
	if err == nil {
		return "ok"
	}
	var se stepError
	if errors.As(err, &se) {
		return errName(se.err)
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		if n := unix.ErrnoName(errno); n != "" {
			return n
		}
		return "errno-" + strconv.Itoa(int(errno))
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "ETIMEDOUT"
	}
	return strings.ReplaceAll(err.Error(), "\n", " ")
}

// stepError names the step of a sequence that failed.
type stepError struct {
	step string
	err  error
}

func (e stepError) Error() string { return e.step + ": " + e.err.Error() }
func (e stepError) Unwrap() error { return e.err }

func stepOf(err error) string {
	var se stepError
	if errors.As(err, &se) {
		return se.step
	}
	return "unknown"
}

// ---- namespaces and the join (nsjoin_linux.go) ----

type nsFiles struct{ mnt, net, uts, ipc, pid int }

// openNS opens /proc/<pid>/ns/{mnt,net,uts,ipc,pid} O_RDONLY|O_CLOEXEC.
func openNS(pid int) (nsFiles, error) {
	var ns nsFiles
	for _, x := range []struct {
		name string
		fd   *int
	}{{"mnt", &ns.mnt}, {"net", &ns.net}, {"uts", &ns.uts}, {"ipc", &ns.ipc}, {"pid", &ns.pid}} {
		fd, err := unix.Open(fmt.Sprintf("/proc/%d/ns/%s", pid, x.name), unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			ns.close()
			return nsFiles{}, stepError{"open-ns-" + x.name, err}
		}
		*x.fd = fd
	}
	return ns, nil
}

func (ns nsFiles) close() {
	for _, fd := range []int{ns.mnt, ns.net, ns.uts, ns.ipc, ns.pid} {
		if fd > 0 {
			_ = unix.Close(fd) // read-only namespace fds: a close error loses nothing
		}
	}
}

// joinContainer must be called on a goroutine locked to its OS thread that
// never unlocks it: the thread ends with the goroutine or with the process.
// Order: unshare(CLONE_FS); setns mnt, net, uts, ipc, pid;
// unshare(CLONE_NEWNS); mount("none", "/", MS_REC|MS_PRIVATE). The pid join
// sets only the thread's pid_ns_for_children: the caller stays in its own
// PID namespace (A-43). It must stay identical to nsjoin_linux.go.
func joinContainer(ns nsFiles) error {
	if err := unix.Unshare(unix.CLONE_FS); err != nil {
		return stepError{"unshare-fs", err}
	}
	if err := unix.Setns(ns.mnt, unix.CLONE_NEWNS); err != nil {
		return stepError{"setns-mnt", err}
	}
	if err := unix.Setns(ns.net, unix.CLONE_NEWNET); err != nil {
		return stepError{"setns-net", err}
	}
	if err := unix.Setns(ns.uts, unix.CLONE_NEWUTS); err != nil {
		return stepError{"setns-uts", err}
	}
	if err := unix.Setns(ns.ipc, unix.CLONE_NEWIPC); err != nil {
		return stepError{"setns-ipc", err}
	}
	if err := unix.Setns(ns.pid, unix.CLONE_NEWPID); err != nil {
		return stepError{"setns-pid", err}
	}
	if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
		return stepError{"unshare-newns", err}
	}
	if err := unix.Mount("none", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return stepError{"mount-private", err}
	}
	return nil
}

// ---- the dial rule (review F17) ----

// dialMarker makes one synchronous dial to 127.0.0.1:port from the calling
// goroutine's thread, so from that thread's network namespace: a literal
// IPv4 address and "tcp4" give one serial dial with no resolver and no
// parallel dial goroutine. It returns the HTTP body.
func dialMarker(port int) (string, error) {
	d := net.Dialer{Timeout: 2 * time.Second}
	conn, err := d.Dial("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return "", err
	}
	if _, err := io.WriteString(conn, "GET / HTTP/1.0\r\n\r\n"); err != nil {
		return "", err
	}
	resp, err := io.ReadAll(io.LimitReader(conn, 4096))
	if err != nil {
		return "", err
	}
	i := bytes.Index(resp, []byte("\r\n\r\n"))
	if i < 0 {
		return "", fmt.Errorf("no HTTP header end in %d bytes", len(resp))
	}
	return string(resp[i+4:]), nil
}

// dialClass is refused, answered, or the dial's errno.
func dialClass(port int) string {
	_, err := dialMarker(port)
	switch {
	case err == nil:
		return "answered"
	case errors.Is(err, unix.ECONNREFUSED):
		return "refused"
	default:
		return errName(err)
	}
}

func cmdHostdial(args []string) error {
	fs := flag.NewFlagSet("hostdial", flag.ContinueOnError)
	port := fs.Int("port", 0, "TCP port on 127.0.0.1")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *port <= 0 || *port > 65535 {
		return errors.New("--port is required")
	}
	out := &kv{}
	out.add("result", dialClass(*port))
	return out.write()
}

// ---- join (A-1, A-43) ----

type joinResult struct {
	tid      int
	err      error
	hostname string
	osID     string
	body     string
	httpErr  error
}

// startLoad starts n allocating goroutines, so the joins run while the
// scheduler moves goroutines between threads. Each exits when stop closes,
// and wg counts them (rule goroutine-exit-paths).
func startLoad(n int, stop <-chan struct{}, wg *sync.WaitGroup) {
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var sink [][]byte
			for {
				select {
				case <-stop:
					return
				default:
					sink = append(sink, make([]byte, 4096))
					if len(sink) > 64 {
						sink = sink[:0]
					}
					runtime.Gosched()
				}
			}
		}()
	}
}

// joinOnce runs on a fresh goroutine that locks its thread and never
// unlocks it. It reports, then waits for release, so that the main
// goroutine can read this thread's ns links while the thread exists.
func joinOnce(pid, port int, res chan<- joinResult, release <-chan struct{}) {
	runtime.LockOSThread()
	r := joinResult{tid: unix.Gettid()}
	defer func() {
		res <- r
		<-release
	}()
	ns, err := openNS(pid)
	if err != nil {
		r.err = err
		return
	}
	defer ns.close()
	if err := joinContainer(ns); err != nil {
		r.err = err
		return
	}
	var u unix.Utsname
	if err := unix.Uname(&u); err == nil {
		r.hostname = unix.ByteSliceToString(u.Nodename[:])
	}
	r.osID, _ = osReleaseID("/etc/os-release") // an empty ID fails osrelease_ok
	r.body, r.httpErr = dialMarker(port)
}

func osReleaseID(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "ID="); ok {
			return strings.Trim(v, `"'`), nil
		}
	}
	return "", errors.New("no ID= line")
}

func cmdJoin(args []string) error {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	pid := fs.Int("pid", 0, "the container master's host PID")
	joins := fs.Int("joins", 100, "number of joins")
	busy := fs.Int("busy", 32, "number of allocating goroutines")
	port := fs.Int("port", 0, "the marker site's port")
	marker := fs.String("marker", "", "the marker site's body")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *pid <= 0 || *port <= 0 || *marker == "" {
		return errors.New("--pid, --port and --marker are required")
	}
	runtime.GOMAXPROCS(8)
	wantHost, err := os.ReadFile(fmt.Sprintf("/proc/%d/root/etc/hostname", *pid))
	if err != nil {
		return err
	}
	wantOS, err := osReleaseID(fmt.Sprintf("/proc/%d/root/etc/os-release", *pid))
	if err != nil {
		return err
	}
	masterIPC, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/ipc", *pid))
	if err != nil {
		return err
	}
	masterPID, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/pid", *pid))
	if err != nil {
		return err
	}
	selfPID, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return err
	}
	out := &kv{}
	// The negative control, from this unjoined goroutine: the marker port
	// must not answer in the host's network namespace.
	hostHTTP := dialClass(*port)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	startLoad(*busy, stop, &wg)
	var ok, hostOK, osOK, httpOK, ipcOK, pidOK int
	var errs []string
	for i := 0; i < *joins; i++ {
		res := make(chan joinResult)
		release := make(chan struct{})
		go joinOnce(*pid, *port, res, release)
		r := <-res
		task := fmt.Sprintf("/proc/self/task/%d/ns/", r.tid)
		ipc, ipcErr := os.Readlink(task + "ipc")
		pfc, pfcErr := os.Readlink(task + "pid_for_children")
		own, ownErr := os.Readlink(task + "pid")
		close(release)
		if r.err != nil {
			errs = append(errs, fmt.Sprintf("%s %s", stepOf(r.err), errName(r.err)))
			continue
		}
		ok++
		if r.hostname == strings.TrimSpace(string(wantHost)) {
			hostOK++
		} else {
			errs = append(errs, "hostname mismatch")
		}
		if r.osID == wantOS {
			osOK++
		} else {
			errs = append(errs, "osrelease mismatch")
		}
		switch {
		case r.httpErr != nil:
			errs = append(errs, "http "+errName(r.httpErr))
		case r.body != *marker:
			errs = append(errs, "http wrong-body")
		default:
			httpOK++
		}
		if ipcErr == nil && ipc == masterIPC {
			ipcOK++
		} else {
			errs = append(errs, "ipcns "+mismatch(ipcErr))
		}
		if pfcErr == nil && ownErr == nil && pfc == masterPID && own == selfPID {
			pidOK++
		} else {
			errs = append(errs, "pidns "+mismatch(errors.Join(pfcErr, ownErr)))
		}
	}
	close(stop)
	wg.Wait()
	out.add("joins", strconv.Itoa(*joins))
	out.add("ok", strconv.Itoa(ok))
	out.add("hostname_ok", strconv.Itoa(hostOK))
	out.add("osrelease_ok", strconv.Itoa(osOK))
	out.add("http_ok", strconv.Itoa(httpOK))
	out.add("ipcns_ok", strconv.Itoa(ipcOK))
	out.add("pidns_ok", strconv.Itoa(pidOK))
	out.add("host_http", hostHTTP)
	out.add("join_port", strconv.Itoa(*port))
	out.add("container_hostname", strings.TrimSpace(string(wantHost)))
	out.add("image_os_id", wantOS)
	for _, e := range errs {
		out.add("error", e)
	}
	return out.write()
}

// mismatch names a failed comparison: the read's errno, or "mismatch".
func mismatch(err error) string {
	if err == nil {
		return "mismatch"
	}
	return errName(err)
}

// ---- confine (D-13: dockershadow_linux.go and shadowseccomp_linux.go) ----

type cgMount struct {
	root, point, fstype string
	opts                map[string]bool
}

// cgroupMounts reads the cgroup and cgroup2 mounts of /proc/self/mountinfo.
func cgroupMounts() ([]cgMount, error) {
	b, err := os.ReadFile("/proc/self/mountinfo")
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

// relBeneath is p's path relative to dir when p is dir or lies under it;
// both are clean (the shipped copy is in dockerprovider.go).
func relBeneath(p, dir string) (string, bool) {
	switch {
	case p == dir:
		return ".", true
	case dir == "/":
		return strings.TrimPrefix(p, "/"), true
	case strings.HasPrefix(p, dir+"/"):
		return p[len(dir)+1:], true
	}
	return "", false
}

// containerCgroups is the helper's half of Data Flow 6 step 2.2: it selects
// the lines of /proc/<pid>/cgroup to enter, opens each line's directory under
// the helper's cgroup mounts (read from /proc/self/mountinfo), and returns the
// lines and the open directories in the same order. The caller closes the
// files after the child starts.
func containerCgroups(pid int) (lines []string, dirs []*os.File, err error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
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

// fdHygiene marks every fd above 2 close-on-exec (F12).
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

func bpfStmt(code uint16, k uint32) unix.SockFilter {
	return unix.SockFilter{Code: code, K: k}
}

func bpfJump(code uint16, k uint32, jt, jf uint8) unix.SockFilter {
	return unix.SockFilter{Code: code, Jt: jt, Jf: jf, K: k}
}

// seccomp_data offsets: nr at 0, arch at 4, args[0] at 16 (its low word on
// these little-endian architectures).
const (
	offNr   = 0
	offArch = 4
	offArg0 = 16
	// cloneNSMask is Docker's: CLONE_NEWNS, NEWCGROUP, NEWUTS, NEWIPC,
	// NEWUSER, NEWPID and NEWNET.
	cloneNSMask = 0x7E020000
	x32Bit      = 0x40000000
)

// shadowFilter is the deny-list cBPF program for the native architecture
// (AUDIT_ARCH_X86_64 on amd64, AUDIT_ARCH_AARCH64 on arm64). An error for any
// other GOARCH: the docker shadow test then refuses, naming the architecture.
func shadowFilter() ([]unix.SockFilter, error) {
	var arch uint32
	switch runtime.GOARCH {
	case "amd64":
		arch = unix.AUDIT_ARCH_X86_64
	case "arm64":
		arch = unix.AUDIT_ARCH_AARCH64
	default:
		return nil, fmt.Errorf("no shadow seccomp filter for %s", runtime.GOARCH)
	}
	const (
		ld    = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
		jeq   = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
		jge   = unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K
		jset  = unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K
		ret   = unix.BPF_RET | unix.BPF_K
		kill  = unix.SECCOMP_RET_KILL_PROCESS
		allow = unix.SECCOMP_RET_ALLOW
		eperm = unix.SECCOMP_RET_ERRNO | (uint32(unix.EPERM) & unix.SECCOMP_RET_DATA)
		enosy = unix.SECCOMP_RET_ERRNO | (uint32(unix.ENOSYS) & unix.SECCOMP_RET_DATA)
	)
	p := []unix.SockFilter{
		bpfStmt(ld, offArch),
		bpfJump(jeq, arch, 1, 0),
		bpfStmt(ret, kill),
		bpfStmt(ld, offNr),
	}
	if runtime.GOARCH == "amd64" {
		p = append(p, bpfJump(jge, x32Bit, 0, 1), bpfStmt(ret, kill))
	}
	for _, nr := range []uint32{
		unix.SYS_KEYCTL, unix.SYS_ADD_KEY, unix.SYS_REQUEST_KEY, unix.SYS_USERFAULTFD,
		unix.SYS_PERF_EVENT_OPEN, unix.SYS_BPF,
		unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER,
	} {
		p = append(p, bpfJump(jeq, nr, 0, 1), bpfStmt(ret, eperm))
	}
	p = append(p, bpfJump(jeq, unix.SYS_CLONE3, 0, 1), bpfStmt(ret, enosy))
	for _, nr := range []uint32{unix.SYS_CLONE, unix.SYS_UNSHARE} {
		p = append(p,
			bpfJump(jeq, nr, 0, 4),
			bpfStmt(ld, offArg0),
			bpfJump(jset, cloneNSMask, 0, 1),
			bpfStmt(ret, eperm),
			bpfStmt(ret, allow),
		)
	}
	p = append(p,
		bpfJump(jeq, unix.SYS_PERSONALITY, 0, 8),
		bpfStmt(ld, offArg0),
		bpfJump(jeq, 0x0, 5, 0),
		bpfJump(jeq, 0x8, 4, 0),
		bpfJump(jeq, 0x20000, 3, 0),
		bpfJump(jeq, 0x20008, 2, 0),
		bpfJump(jeq, 0xffffffff, 1, 0),
		bpfStmt(ret, eperm),
		bpfStmt(ret, allow),
		bpfStmt(ret, allow),
	)
	return p, nil
}

// installShadowFilter loads it on the calling thread: seccomp(2)
// SECCOMP_SET_MODE_FILTER, flags 0 (no TSYNC). no_new_privs must already be set.
func installShadowFilter() error {
	prog, err := shadowFilter()
	if err != nil {
		return err
	}
	fprog := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	_, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&fprog)))
	runtime.KeepAlive(prog)
	if errno != 0 {
		return errno
	}
	return nil
}

// nginxEnv is the whole environment nginx runs with (nginxbin.go).
func nginxEnv() []string { return []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"} }

// runNginxChild forks path from the calling (locked) thread with
// syscall.ForkExec, with the shipped attributes: Files 0, 1 and 2, Dir "/",
// Env nginxEnv() and no Sys, so no Pdeathsig (Data Flow 6 step 4.11;
// Replanning (spike, WI 1.4)). With Pdeathsig set, Go's forked child
// compares getppid() with its parent's PID before execve; a child born in
// the container's PID namespace reads 0 and kills itself. The spike waits
// for it separately (waitChild), so that the stand-in can be read while it
// lives.
func runNginxChild(path string, argv []string) (int, error) {
	return syscall.ForkExec(path, argv, &syscall.ProcAttr{
		Dir:   "/",
		Env:   nginxEnv(),
		Files: []uintptr{0, 1, 2},
	})
}

// forkNegPdeathsig is runNginxChild with the attribute WI 1.4's first run
// falsified, SysProcAttr{Pdeathsig: SIGKILL}. It is not a shipped sequence
// and not part of TC-125's parity: only confine --neg-pdeathsig uses it, for
// the negative control confine-pdeathsig.txt, which shows on a real Engine
// that the liveness rule rejects a child that killed itself before its
// execve.
func forkNegPdeathsig(path string, argv []string) (int, error) {
	return syscall.ForkExec(path, argv, &syscall.ProcAttr{
		Dir:   "/",
		Env:   nginxEnv(),
		Files: []uintptr{0, 1, 2},
		Sys:   &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL},
	})
}

// waitChild reaps pid with Wait4, retrying on EINTR.
func waitChild(pid int) (syscall.WaitStatus, error) {
	var ws syscall.WaitStatus
	for {
		_, err := syscall.Wait4(pid, &ws, 0, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		return ws, err
	}
}

// blkCheck opens a block node read-only and closes it at once: nothing is
// read.
func blkCheck(path string) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	return unix.Close(fd)
}

type blockDev struct {
	name       string
	major, min uint32
}

// firstBlockDevice is the first entry of the host's /sys/class/block.
func firstBlockDevice() (blockDev, error) {
	ents, err := os.ReadDir("/sys/class/block")
	if err != nil {
		return blockDev{}, err
	}
	if len(ents) == 0 {
		return blockDev{}, errors.New("/sys/class/block is empty")
	}
	name := ents[0].Name()
	b, err := os.ReadFile("/sys/class/block/" + name + "/dev")
	if err != nil {
		return blockDev{}, err
	}
	ma, mi, ok := strings.Cut(strings.TrimSpace(string(b)), ":")
	if !ok {
		return blockDev{}, fmt.Errorf("%s/dev is %q", name, b)
	}
	major, err1 := strconv.ParseUint(ma, 10, 32)
	minor, err2 := strconv.ParseUint(mi, 10, 32)
	if err := errors.Join(err1, err2); err != nil {
		return blockDev{}, err
	}
	return blockDev{name, uint32(major), uint32(minor)}, nil
}

// statusField is a field of /proc/<pid>/status, its value trimmed.
func statusField(pid int, field string) (string, error) {
	f, err := os.Open(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), field+":"); ok {
			return strings.TrimSpace(v), nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("no %s: line in /proc/%d/status", field, pid)
}

// statField returns field n (1-based, n >= 3) of /proc/<pid>/stat. The
// command name, field 2, is parenthesized and may hold spaces, so the
// fields are counted from its closing parenthesis.
func statField(pid, n int) (string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return "", fmt.Errorf("/proc/%d/stat has no command name", pid)
	}
	f := strings.Fields(string(b[i+1:]))
	if n < 3 || n-3 >= len(f) {
		return "", fmt.Errorf("/proc/%d/stat has no field %d", pid, n)
	}
	return f[n-3], nil
}

func lastField(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[len(f)-1]
}

// apparmorLabel reads a process's label as spike.sh does for the master.
func apparmorLabel(pid int) string {
	for _, p := range []string{"attr/apparmor/current", "attr/current"} {
		if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/%s", pid, p)); err == nil {
			return strings.TrimSpace(strings.TrimRight(string(b), "\x00"))
		}
	}
	return "-"
}

func cgroupJoined(pid int) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return errName(err)
	}
	return strings.Join(strings.Split(strings.TrimSpace(string(b)), "\n"), ";")
}

func sortedPIDs(dir string) (string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var ns []int
	for _, e := range ents {
		if n, err := strconv.Atoi(e.Name()); err == nil {
			ns = append(ns, n)
		}
	}
	return joinInts(ns), nil
}

func joinInts(ns []int) string {
	sort.Ints(ns)
	s := make([]string, len(ns))
	for i, n := range ns {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ",")
}

// ctrPIDs is the sorted last NSpid field of every host process whose ns/pid
// is nsPID.
func ctrPIDs(nsPID string) string {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return errName(err)
	}
	var ns []int
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if l, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/pid", pid)); err != nil || l != nsPID {
			continue
		}
		v, err := statusField(pid, "NSpid")
		if err != nil {
			continue // the process exited
		}
		if n, err := strconv.Atoi(lastField(v)); err == nil {
			ns = append(ns, n)
		}
	}
	return joinInts(ns)
}

type confineRun struct {
	out      *kv
	ns       nsFiles
	cgDirs   []int
	cgLines  []string
	capBnd   uint64
	capLast  int
	apparmor string
	sleep    string
	blk      blockDev
	stand    chan<- int
	readDone <-chan struct{}
	fork     func(path string, argv []string) (int, error)
}

// confineThread runs Data Flow 6 steps 4.2, 4.3, 4.5 and 4.7 to 4.11 on the
// calling goroutine, which has locked its thread and never unlocks it.
func confineThread(c confineRun) {
	defer close(c.stand)
	if c.apparmor != "" && c.apparmor != "unconfined" {
		err := setExecAppArmor(c.apparmor)
		c.out.add("exec_apparmor", errName(err))
		if err != nil {
			return
		}
	} else {
		c.out.add("exec_apparmor", "skipped")
	}
	err := joinContainer(c.ns)
	c.ns.close()
	c.out.add("join", errName(err))
	if err != nil {
		c.out.add("error", stepOf(err)+" "+errName(err))
		return
	}
	_, err = os.Readlink("/proc/self")
	c.out.add("pre_readlink_self", errName(err))
	ctrDev, err := setupProc()
	c.out.add("setup_proc", errName(err))
	if err != nil {
		return
	}
	_, err = os.Readlink("/proc/self")
	c.out.add("setup_readlink_self", errName(err))

	// A-45: a host block node, opened outside and then inside the cgroup.
	const node = "/tmp/nexus-blk"
	err = unix.Mount("tmpfs", "/tmp", "tmpfs", unix.MS_NOSUID, "size=65536,mode=0700")
	c.out.add("blk_scratch", errName(err))
	if err == nil {
		err = unix.Mknod(node, unix.S_IFBLK|0o600, int(unix.Mkdev(c.blk.major, c.blk.min)))
		c.out.add("blk_mknod", errName(err))
		c.out.add("blk_open_outside", errName(blkCheck(node)))
	}
	err = enterCgroups(c.cgDirs, c.cgLines)
	c.out.add("cgroup_enter", errName(err))
	match := "false"
	if b, rerr := os.ReadFile("/proc/self/cgroup"); rerr == nil {
		have := map[string]bool{}
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			have[l] = true
		}
		match = "true"
		for _, l := range c.cgLines {
			if !have[l] {
				match = "false"
			}
		}
	}
	c.out.add("cgroup_match", match)
	c.out.add("blk_open_inside", errName(blkCheck(node)))
	c.out.add("blk_cleanup", errName(errors.Join(unix.Unlink(node), unix.Unmount("/tmp", unix.MNT_DETACH))))

	c.out.add("fd_hygiene", errName(fdHygiene()))
	err = dropSetupProc(ctrDev)
	c.out.add("setup_detach", errName(err))
	if err != nil {
		return
	}
	err = narrowCredentials(c.capBnd, c.capLast)
	c.out.add("narrow", errName(err))
	if err != nil {
		return
	}
	err = installShadowFilter()
	c.out.add("filter", errName(err))
	if err != nil {
		return
	}

	// The stand-in: the image's own sleep, forked by runNginxChild's
	// attributes, read from host /proc by the main goroutine while it lives.
	pid, err := c.fork(c.sleep, []string{"sleep", "30"})
	c.out.add("stand_fork", errName(err))
	if err == nil {
		c.stand <- pid
		<-c.readDone
		kerr := syscall.Kill(pid, syscall.SIGKILL)
		ws, werr := waitChild(pid)
		c.out.add("stand_reap", errName(errors.Join(kerr, werr))+" "+ws.Signal().String())
	}

	// The image's own nginx -t, its stdout and stderr on a pipe: fds 1 and
	// 2 are pointed at the pipe for the fork, so the ForkExec attributes
	// stay the shipped ones, then restored.
	code, tail, err := nginxTest(c.fork)
	if err != nil {
		c.out.add("nginx_t_exit", errName(err))
	} else {
		c.out.add("nginx_t_exit", strconv.Itoa(code))
	}
	c.out.add("nginx_t_tail", tail)
}

func nginxTest(fork func(path string, argv []string) (int, error)) (int, string, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return 0, "", err
	}
	defer r.Close()
	save1, err := unix.FcntlInt(1, unix.F_DUPFD_CLOEXEC, 10)
	if err != nil {
		_ = w.Close() // already failing: the first error is the one reported
		return 0, "", err
	}
	save2, err := unix.FcntlInt(2, unix.F_DUPFD_CLOEXEC, 10)
	if err != nil {
		_ = unix.Close(save1) // already failing: the first error is the one reported
		_ = w.Close()
		return 0, "", err
	}
	derr := errors.Join(unix.Dup3(int(w.Fd()), 1, 0), unix.Dup3(int(w.Fd()), 2, 0))
	pid, ferr := -1, derr
	if derr == nil {
		pid, ferr = fork("/usr/sbin/nginx", []string{"nginx", "-t"})
	}
	rerr := errors.Join(unix.Dup3(save1, 1, 0), unix.Dup3(save2, 2, 0), unix.Close(save1), unix.Close(save2), w.Close())
	if ferr != nil {
		return 0, "", ferr
	}
	output, readErr := io.ReadAll(io.LimitReader(r, 64<<10))
	ws, werr := waitChild(pid)
	if err := errors.Join(rerr, readErr, werr); err != nil {
		return 0, "", err
	}
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	tail := strings.TrimSpace(lines[len(lines)-1])
	if ws.Signaled() {
		return 128 + int(ws.Signal()), tail, nil
	}
	return ws.ExitStatus(), tail, nil
}

// filterDenials runs on a sacrificial goroutine: it locks its thread, sets
// no_new_privs, installs shadowFilter and makes the denied calls. It exits
// without unlocking, so the thread ends with it.
func filterDenials(out *kv) {
	runtime.LockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		out.add("f_install", "no_new_privs "+errName(err))
		return
	}
	if err := installShadowFilter(); err != nil {
		out.add("f_install", errName(err))
		return
	}
	out.add("f_install", "ok")
	_, err := unix.KeyctlInt(unix.KEYCTL_GET_KEYRING_ID, unix.KEY_SPEC_USER_KEYRING, 0, 0, 0)
	out.add("f_keyctl", errName(err))
	out.add("f_unshare_userns", errName(unix.Unshare(unix.CLONE_NEWUSER)))
	// clone3 with a size below CLONE_ARGS_SIZE_VER0: EINVAL from the kernel,
	// ENOSYS from the filter. Nothing is ever cloned.
	_, _, e := unix.RawSyscall(unix.SYS_CLONE3, 0, 1, 0)
	out.add("f_clone3", errName(errnoOrNil(e)))
	const addrNoRandomize = 0x0040000
	_, _, e = unix.RawSyscall(unix.SYS_PERSONALITY, addrNoRandomize, 0, 0)
	out.add("f_personality", errName(errnoOrNil(e)))
}

func errnoOrNil(e syscall.Errno) error {
	if e == 0 {
		return nil
	}
	return e
}

func cmdConfine(args []string) error {
	fs := flag.NewFlagSet("confine", flag.ContinueOnError)
	pid := fs.Int("pid", 0, "the container master's host PID")
	apparmor := fs.String("apparmor", "", "the container's AppArmorProfile")
	sleep := fs.String("sleep", "", "the canonical in-container path of sleep")
	neg := fs.Bool("neg-pdeathsig", false, "fork with Pdeathsig SIGKILL (the negative control confine-pdeathsig.txt only)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *pid <= 0 || *sleep == "" {
		return errors.New("--pid and --sleep are required")
	}
	out := &kv{}
	fork := runNginxChild
	if *neg {
		// The negative control's marker is its first body line.
		out.add("neg", "pdeathsig")
		fork = forkNegPdeathsig
	}
	// The helper's part (Data Flow 6 step 2.2).
	ns, err := openNS(*pid)
	if err != nil {
		return err
	}
	lines, files, err := containerCgroups(*pid)
	if err != nil {
		ns.close()
		return err
	}
	// The child gets raw fds, as through ExtraFiles; the *os.File copies are
	// closed now so that no finalizer closes a reused number later.
	var dirs []int
	for _, f := range files {
		fd, derr := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 3)
		err = errors.Join(err, derr, f.Close())
		dirs = append(dirs, fd)
	}
	if err != nil {
		ns.close()
		return err
	}
	bndHex, err := statusField(*pid, "CapBnd")
	if err != nil {
		return err
	}
	capBnd, err := strconv.ParseUint(bndHex, 16, 64)
	if err != nil {
		return err
	}
	lastB, err := os.ReadFile("/proc/sys/kernel/cap_last_cap")
	if err != nil {
		return err
	}
	capLast, err := strconv.Atoi(strings.TrimSpace(string(lastB)))
	if err != nil {
		return err
	}
	blk, err := firstBlockDevice()
	if err != nil {
		return err
	}
	out.add("blk_dev", fmt.Sprintf("%s %d:%d", blk.name, blk.major, blk.min))
	nsPID, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/pid", *pid))
	if err != nil {
		return err
	}

	stand := make(chan int)
	readDone := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		confineThread(confineRun{
			out: out, ns: ns, cgDirs: dirs, cgLines: lines, capBnd: capBnd, capLast: capLast,
			apparmor: *apparmor, sleep: *sleep, blk: blk, stand: stand, readDone: readDone, fork: fork,
		})
	}()
	if sp, ok := <-stand; ok {
		readStandIn(out, sp, nsPID)
		close(readDone)
	}
	<-done

	fdone := make(chan struct{})
	go func() {
		defer close(fdone)
		filterDenials(out)
	}()
	<-fdone
	out.add("go_version", runtime.Version())
	return out.write()
}

// readStandIn reads the stand-in from host /proc, unconfined.
func readStandIn(out *kv, sp int, nsPID string) {
	out.add("stand_pid", strconv.Itoa(sp))
	// Liveness first: a stand-in that died before its execve is a zombie
	// whose other readings prove nothing about the exec'd process.
	state, err := statusField(sp, "State")
	if err != nil {
		state = errName(err)
	}
	out.add("stand_state", state)
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", sp))
	if err != nil {
		exe = errName(err)
	}
	out.add("stand_exe", exe)
	// A-48: the fork keeps the caller's process group, whatever the PID
	// namespace; both numbers are the host namespace's.
	out.add("probe_pgrp", strconv.Itoa(syscall.Getpgrp()))
	pgrp, err := statField(sp, 5)
	if err != nil {
		pgrp = errName(err)
	}
	out.add("stand_pgrp", pgrp)
	nspid, err := statusField(sp, "NSpid")
	if err != nil {
		nspid = errName(err)
	}
	out.add("stand_ctr_pid", lastField(nspid))
	for _, n := range []string{"pid", "ipc", "mnt"} {
		l, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/%s", sp, n))
		if err != nil {
			l = errName(err)
		}
		out.add("stand_ns_"+n, l)
	}
	out.add("stand_cgroup", cgroupJoined(sp))
	for _, f := range []struct{ key, field string }{
		{"stand_cap_bnd", "CapBnd"}, {"stand_cap_prm", "CapPrm"}, {"stand_cap_eff", "CapEff"},
		{"stand_cap_inh", "CapInh"}, {"stand_cap_amb", "CapAmb"},
		{"stand_nnp", "NoNewPrivs"}, {"stand_seccomp", "Seccomp"},
	} {
		v, err := statusField(sp, f.field)
		if err != nil {
			v = errName(err)
		}
		out.add(f.key, v)
	}
	out.add("stand_apparmor", apparmorLabel(sp))
	pids, err := sortedPIDs(fmt.Sprintf("/proc/%d/root/proc", sp))
	if err != nil {
		pids = errName(err)
	}
	out.add("stand_proc_pids", pids)
	// Open only, closed at once, never written.
	fd, err := unix.Open(fmt.Sprintf("/proc/%d/root/proc/sys/kernel/core_pattern", sp), unix.O_WRONLY|unix.O_CLOEXEC, 0)
	if err == nil {
		err = unix.Close(fd)
	}
	out.add("stand_core_pattern_wronly", errName(err))
	out.add("ctr_pids", ctrPIDs(nsPID))
}

// ---- devino (A-27) and tmpfs (A-28) ----

// onLockedThread runs f on a fresh goroutine that locks its thread and
// never unlocks it, and waits for it.
func onLockedThread(f func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		f()
	}()
	<-done
}

func cmdDevino(args []string) error {
	fs := flag.NewFlagSet("devino", flag.ContinueOnError)
	pid := fs.Int("pid", 0, "the container master's host PID")
	hostDir := fs.String("host-dir", "", "the host side of the bind")
	ctrDir := fs.String("ctr-dir", "", "the container side of the bind")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *pid <= 0 || *hostDir == "" || *ctrDir == "" {
		return errors.New("--pid, --host-dir and --ctr-dir are required")
	}
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	hfd, err := unix.Open(*hostDir, flags, 0)
	if err != nil {
		return err
	}
	defer unix.Close(hfd)
	var hst unix.Stat_t
	if err := unix.Fstat(hfd, &hst); err != nil {
		return err
	}
	ns, err := openNS(*pid)
	if err != nil {
		return err
	}
	out := &kv{}
	out.add("host_dev", strconv.FormatUint(hst.Dev, 10))
	out.add("host_ino", strconv.FormatUint(hst.Ino, 10))
	onLockedThread(func() {
		err := joinContainer(ns)
		ns.close()
		if err != nil {
			out.add("error", stepOf(err)+" "+errName(err))
			return
		}
		cfd, err := unix.Open(*ctrDir, flags, 0)
		if err != nil {
			out.add("error", "open-ctr "+errName(err))
			return
		}
		defer unix.Close(cfd)
		var cst unix.Stat_t
		if err := unix.Fstat(cfd, &cst); err != nil {
			out.add("error", "fstat-ctr "+errName(err))
			return
		}
		out.add("ctr_dev", strconv.FormatUint(cst.Dev, 10))
		out.add("ctr_ino", strconv.FormatUint(cst.Ino, 10))
	})
	return out.write()
}

func fdPath(fd int) string { return "/proc/self/fd/" + strconv.Itoa(fd) }

func cmdTmpfs(args []string) error {
	fs := flag.NewFlagSet("tmpfs", flag.ContinueOnError)
	pid := fs.Int("pid", 0, "the container master's host PID")
	dir := fs.String("dir", "", "container.includeDir")
	marker := fs.String("marker", "", "the content of extra/marker")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *pid <= 0 || *dir == "" || *marker == "" {
		return errors.New("--pid, --dir and --marker are required")
	}
	ns, err := openNS(*pid)
	if err != nil {
		return err
	}
	out := &kv{}
	onLockedThread(func() { tmpfsThread(out, ns, *dir, *marker) })
	return out.write()
}

// tmpfsThread follows Data Flow 6 steps 4.4 to 4.6: inc is opened after the
// join, then the setup procfs, then a tmpfs on fdPath(inc).
func tmpfsThread(out *kv, ns nsFiles, dir, marker string) {
	err := joinContainer(ns)
	ns.close()
	if err != nil {
		out.add("error", stepOf(err)+" "+errName(err))
		return
	}
	inc, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		out.add("error", "open-inc "+errName(err))
		return
	}
	defer unix.Close(inc)
	ctrDev, err := setupProc()
	if err != nil {
		out.add("error", "setup-proc "+errName(err))
		return
	}
	defer func() {
		if err := dropSetupProc(ctrDev); err != nil {
			out.add("error", "drop-setup-proc "+errName(err))
		}
	}()
	if err := unix.Mount("tmpfs", fdPath(inc), "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "size=1048576,mode=0700"); err != nil {
		out.add("error", "mount-tmpfs "+errName(err))
		return
	}
	shadow, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		out.add("error", "open-shadow "+errName(err))
		return
	}
	var sfs unix.Statfs_t
	err = unix.Fstatfs(shadow, &sfs)
	_ = unix.Close(shadow) // read-only directory: a close error loses nothing
	if err != nil {
		out.add("error", "fstatfs "+errName(err))
		return
	}
	out.add("fstatfs_magic", fmt.Sprintf("0x%x", sfs.Type))

	mfd, err := unix.Openat(inc, "extra/marker", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		out.add("marker", errName(err))
	} else {
		f := os.NewFile(uintptr(mfd), "marker")
		b, rerr := io.ReadAll(io.LimitReader(f, 4096))
		_ = f.Close() // read-only: a close error loses nothing
		switch {
		case rerr != nil:
			out.add("marker", errName(rerr))
		case strings.TrimSpace(string(b)) == marker:
			out.add("marker", "ok")
		default:
			out.add("marker", "wrong-content")
		}
	}

	dup, err := unix.FcntlInt(uintptr(inc), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		out.add("error", "dup-inc "+errName(err))
		return
	}
	d := os.NewFile(uintptr(dup), "inc")
	names, err := d.Readdirnames(-1)
	_ = d.Close() // read-only directory: a close error loses nothing
	if err != nil {
		out.add("error", "readdir-inc "+errName(err))
		return
	}
	sort.Strings(names)
	out.add("entries", strings.Join(names, ","))
}

// ---- pidfd-kill (A-9; dockerexec_linux.go) ----

func cmdPidfdKill(args []string) error {
	fs := flag.NewFlagSet("pidfd-kill", flag.ContinueOnError)
	pid := fs.Int("pid", 0, "the exec's host PID")
	ns := fs.String("ns", "", "the expected ns/pid link")
	exe := fs.String("exe", "", "the expected exe link")
	cmdline := fs.String("cmdline", "", "the expected cmdline, NULs as spaces")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *pid <= 0 || *ns == "" || *exe == "" || *cmdline == "" {
		return errors.New("--pid, --ns, --exe and --cmdline are required")
	}
	out := &kv{}
	out.add("kill", errName(pidfdKill(*pid, *ns, *exe, *cmdline)))
	return out.write()
}

// pidfdKill opens a pidfd first, checks the identity through /proc, then
// sends SIGKILL through the pidfd: WI 2.3's order, which must stay identical
// to dockerexec_linux.go.
func pidfdKill(pid int, ns, exe, cmdline string) error {
	pfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	if l, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/pid", pid)); err != nil {
		return err
	} else if l != ns {
		return fmt.Errorf("identity: ns/pid is %s, not %s", l, ns)
	}
	l, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return err
	}
	if l != exe && l != exe+" (deleted)" {
		return fmt.Errorf("identity: exe is %s, not %s", l, exe)
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", " ")); got != cmdline {
		return fmt.Errorf("identity: cmdline is %q, not %q", got, cmdline)
	}
	return unix.PidfdSendSignal(pfd, unix.SIGKILL, nil, 0)
}
