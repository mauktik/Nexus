// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

//go:build linux

// The namespace joiner's T0-root cases (nginx-docker-runtime WI 5.1): TC-74,
// TC-75, TC-76, TC-77, TC-115, TC-123 and TC-ERR32. They run as root in both
// harnesses (run.sh's nginx-root step, TC-78) and skip elsewhere, saying
// why.

package nginx

import (
	"bufio"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// onLockedThread runs work on a fresh goroutine that locks its OS thread
// and never unlocks it, so the thread ends with the goroutine and is never
// reused (joinContainer's contract). While that goroutine waits, inspect
// runs on the caller's goroutine with the thread's id, so it can read the
// thread's links in /proc/self/task/<tid>/ns. work must not call t.Fatal.
func onLockedThread[T any](work func() T, inspect func(tid int)) T {
	type result struct {
		tid int
		val T
	}
	res := make(chan result)
	release := make(chan struct{})
	go func() {
		runtime.LockOSThread() // Never unlocked: the thread ends with this goroutine
		r := result{tid: unix.Gettid()}
		r.val = work()
		res <- r
		<-release
	}()
	r := <-res
	if inspect != nil {
		inspect(r.tid)
	}
	close(release)
	return r.val
}

// openNSFiles opens /proc/<pid>/ns/{mnt,net,uts,ipc,pid} O_RDONLY|O_CLOEXEC.
func openNSFiles(pid int) (nsFiles, error) {
	ns := nsFiles{-1, -1, -1, -1, -1}
	for _, x := range []struct {
		name string
		fd   *int
	}{{"mnt", &ns.mnt}, {"net", &ns.net}, {"uts", &ns.uts}, {"ipc", &ns.ipc}, {"pid", &ns.pid}} {
		fd, err := unix.Open(fmt.Sprintf("/proc/%d/ns/%s", pid, x.name), unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			closeNSFiles(ns)
			return nsFiles{}, err
		}
		*x.fd = fd
	}
	return ns, nil
}

func closeNSFiles(ns nsFiles) {
	for _, fd := range []int{ns.mnt, ns.net, ns.uts, ns.ipc, ns.pid} {
		if fd >= 0 {
			_ = unix.Close(fd) // Read-only namespace fds: a close error loses nothing
		}
	}
}

// taskNS is a thread's ns/<name> link, read from the host.
func taskNS(tid int, name string) string {
	s, err := os.Readlink(fmt.Sprintf("/proc/self/task/%d/ns/%s", tid, name))
	if err != nil {
		return err.Error()
	}
	return s
}

// ownNS is the test process's ns/<name>, read on a fresh locked thread, so
// that no joined thread can be the one that answers.
func ownNS(t *testing.T, name string) string {
	t.Helper()
	r := onLockedThread(func() (r struct {
		s   string
		err error
	}) {
		r.s, r.err = os.Readlink("/proc/thread-self/ns/" + name)
		return r
	}, nil)
	if r.err != nil {
		t.Fatal(r.err)
	}
	return r.s
}

// httpResponse is one HTTP/1.0 exchange read by httpGet10.
type httpResponse struct {
	status, server, body string
}

// httpGet10 is WI 1.4's dial rule: one synchronous dial to 127.0.0.1:port
// from the calling goroutine's thread, so from that thread's network
// namespace (a literal IPv4 address and "tcp4" give one serial dial with no
// resolver and no dial goroutine), a 2 s deadline, a hand-written GET and a
// read of at most 4 KiB. net/http is never used for it: it dials on
// goroutines of its own, in the host's network namespace (TC-123).
func httpGet10(port int) (httpResponse, error) {
	d := net.Dialer{Timeout: 2 * time.Second}
	conn, err := d.Dial("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return httpResponse{}, err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return httpResponse{}, err
	}
	if _, err := io.WriteString(conn, "GET / HTTP/1.0\r\n\r\n"); err != nil {
		return httpResponse{}, err
	}
	raw, err := io.ReadAll(io.LimitReader(conn, 4096))
	if err != nil {
		return httpResponse{}, err
	}
	head, body, ok := strings.Cut(string(raw), "\r\n\r\n")
	if !ok {
		return httpResponse{}, fmt.Errorf("no HTTP header end in %d bytes", len(raw))
	}
	lines := strings.Split(head, "\r\n")
	r := httpResponse{status: lines[0], body: body}
	for _, l := range lines[1:] {
		if k, v, ok := strings.Cut(l, ":"); ok && strings.EqualFold(k, "Server") {
			r.server = strings.TrimSpace(v)
		}
	}
	return r, nil
}

// requireHostRefuses is the network negative control (review F17): from the
// test's own goroutine, in the host's network namespace, the marker port
// must be refused, or a successful joined dial would prove nothing.
func requireHostRefuses(t *testing.T, port int) {
	t.Helper()
	_, err := httpGet10(port)
	switch {
	case err == nil:
		t.Fatalf("the network check is vacuous: the host answers on the marker port %d", port)
	case !errors.Is(err, syscall.ECONNREFUSED):
		t.Fatalf("the host's dial to the marker port %d: %v, want ECONNREFUSED", port, err)
	}
}

// requireHostLacksQueue is the IPC negative control: in the host's IPC
// namespace the fake's queue id is unknown (EINVAL), or names another queue.
func requireHostLacksQueue(t *testing.T, fc *fakeContainer, fakes []byte) {
	t.Helper()
	host, err := msgStat(fc.msgq)
	switch {
	case err == nil && string(host) == string(fakes):
		t.Fatalf("msgctl(%d, IPC_STAT) in the host's IPC namespace reports the fake's queue", fc.msgq)
	case err != nil && !errors.Is(err, unix.EINVAL):
		t.Fatalf("msgctl(%d, IPC_STAT) in the host's IPC namespace: %v, want EINVAL", fc.msgq, err)
	}
}

// fakeQueueStat is the fake's queue as a thread joined to its IPC namespace
// sees it.
func fakeQueueStat(t *testing.T, fc *fakeContainer) []byte {
	t.Helper()
	r := onLockedThread(func() (r struct {
		b   []byte
		err error
	}) {
		fd, err := unix.Open(fc.nsPath("ipc"), unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			r.err = err
			return r
		}
		defer unix.Close(fd)
		if r.err = unix.Setns(fd, unix.CLONE_NEWIPC); r.err == nil {
			r.b, r.err = msgStat(fc.msgq)
		}
		return r
	}, nil)
	if r.err != nil {
		t.Fatalf("msgctl(%d, IPC_STAT) in the fake's IPC namespace: %v", fc.msgq, r.err)
	}
	return r.b
}

// startLoad runs n goroutines that allocate and sleep until t's cleanup,
// which stops them and waits for each (rule goroutine-exit-paths).
func startLoad(t *testing.T, n int) {
	t.Helper()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var sink [][]byte
			for {
				select {
				case <-stop:
					return
				default:
				}
				sink = append(sink, make([]byte, 4096))
				if len(sink) > 64 {
					sink = sink[:0]
				}
				time.Sleep(50 * time.Microsecond)
			}
		}()
	}
	t.Cleanup(func() {
		close(stop)
		wg.Wait()
	})
}

// joinObservation is what one joined thread saw.
type joinObservation struct {
	err      error
	marker   string
	nodename string
	msgErr   error
	resp     httpResponse
	dialErr  error
}

// nginx-docker-runtime TC-74: joinContainer succeeds 500 times on fresh locked threads under load,
// into all five namespaces
// Owner WI 5.1. Type: integration (T0-root). Requirements: CON-6, A-1, A-2, A-43, OQ-3 (revised, D-13).
func TestJoinContainerRepeated(t *testing.T) {
	requireShadowRoot(t)
	prev := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(prev) })
	fc := startFakeContainer(t)
	requireHostRefuses(t, fc.port)
	requireHostLacksQueue(t, fc, fakeQueueStat(t, fc))
	fakePID := fc.nsLink(t, "pid")
	selfPID := ownNS(t, "pid")
	mntBefore, ipcBefore := ownNS(t, "mnt"), ownNS(t, "ipc")
	startLoad(t, 32)

	const joins = 500
	var failed, einval int
	report := func(i int, format string, args ...any) {
		failed++
		if failed <= 20 {
			t.Errorf("join %d: "+format, append([]any{i}, args...)...)
		}
	}
	for i := range joins {
		var ownPID, forChildren string
		o := onLockedThread(func() (o joinObservation) {
			ns, err := openNSFiles(fc.pid)
			if err != nil {
				o.err = err
				return o
			}
			defer closeNSFiles(ns)
			if o.err = joinContainer(ns); o.err != nil {
				return o
			}
			b, err := os.ReadFile("/.nexus-marker")
			if err != nil {
				o.marker = err.Error()
			} else {
				o.marker = string(b)
			}
			var u unix.Utsname
			if err := unix.Uname(&u); err == nil {
				o.nodename = unix.ByteSliceToString(u.Nodename[:])
			}
			_, o.msgErr = msgStat(fc.msgq)
			o.resp, o.dialErr = httpGet10(fc.port)
			return o
		}, func(tid int) {
			ownPID, forChildren = taskNS(tid, "pid"), taskNS(tid, "pid_for_children")
		})
		if errors.Is(o.err, unix.EINVAL) {
			einval++
		}
		switch {
		case o.err != nil:
			report(i, "joinContainer: %v", o.err)
			continue
		case o.marker != fc.marker:
			report(i, "/.nexus-marker %q, want %q", o.marker, fc.marker)
		case o.nodename != fc.hostname:
			report(i, "nodename %q, want %q", o.nodename, fc.hostname)
		case o.msgErr != nil:
			report(i, "msgctl(%d, IPC_STAT): %v", fc.msgq, o.msgErr)
		case o.dialErr != nil || o.resp.body != fc.portMarker:
			report(i, "dial 127.0.0.1:%d: %+v, %v; want the body %q", fc.port, o.resp, o.dialErr, fc.portMarker)
		case forChildren != fakePID || ownPID != selfPID:
			report(i, "ns/pid_for_children %s and ns/pid %s, want %s and %s (A-43)", forChildren, ownPID, fakePID,
				selfPID)
		}
	}
	if failed > 0 || einval > 0 {
		t.Errorf("%d of %d joins failed, %d with EINVAL", failed, joins, einval)
	}
	t.Logf("%d joins under GOMAXPROCS(8) and 32 allocating goroutines: %d failed, %d EINVAL", joins, failed, einval)
	if mnt, ipc := ownNS(t, "mnt"), ownNS(t, "ipc"); mnt != mntBefore || ipc != ipcBefore {
		t.Errorf("the test process's ns/mnt and ns/ipc became %s and %s, were %s and %s", mnt, ipc, mntBefore,
			ipcBefore)
	}
}

// nginx-docker-runtime TC-75: /proc/self after the join is ENOENT, resolves only under the setup
// procfs, and is ENOENT again after its detach
// Owner WI 5.1. Type: integration (T0-root). Requirements: FR-11, A-3, A-4 (D-7, D-13).
func TestJoinedProcSelfIsENOENT(t *testing.T) {
	requireShadowRoot(t)
	fc := startFakeContainer(t)
	fakeMountsBefore := fc.mountinfo(t)

	type probe struct{ self, errorLog error }
	look := func() probe {
		_, self := os.Readlink("/proc/self")
		f, errorLog := os.OpenFile("/var/log/nginx/error.log", os.O_WRONLY|os.O_APPEND, 0)
		if errorLog == nil {
			errorLog = f.Close()
		}
		return probe{self, errorLog}
	}
	type result struct {
		err                  error
		before, under, after probe
		magic                int64
		ctrDev, afterDev     uint64
	}
	r := onLockedThread(func() (r result) {
		ns, err := openNSFiles(fc.pid)
		if err != nil {
			r.err = err
			return r
		}
		defer closeNSFiles(ns)
		if r.err = joinContainer(ns); r.err != nil {
			return r
		}
		r.before = look()
		var sfs unix.Statfs_t
		var st unix.Stat_t
		if r.err = errors.Join(unix.Statfs("/proc", &sfs), unix.Stat("/proc", &st)); r.err != nil {
			return r
		}
		r.magic, r.ctrDev = sfs.Type, st.Dev
		if r.err = unix.Mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); r.err != nil {
			r.err = fmt.Errorf("mounting the setup procfs: %w", r.err)
			return r
		}
		r.under = look()
		if r.err = unix.Unmount("/proc", unix.MNT_DETACH); r.err != nil {
			r.err = fmt.Errorf("detaching the setup procfs: %w", r.err)
			return r
		}
		if r.err = unix.Stat("/proc", &st); r.err != nil {
			return r
		}
		r.afterDev = st.Dev
		r.after = look()
		return r
	}, nil)
	if r.err != nil {
		t.Fatal(r.err)
	}
	if !errors.Is(r.before.self, unix.ENOENT) || !errors.Is(r.before.errorLog, unix.ENOENT) {
		t.Errorf("after the join: readlink /proc/self %v, open error.log %v; want ENOENT for both (A-3)",
			r.before.self, r.before.errorLog)
	}
	if r.magic != unix.PROC_SUPER_MAGIC {
		t.Errorf("/proc after the join has f_type %#x, want PROC_SUPER_MAGIC", r.magic)
	}
	if r.under.self != nil || r.under.errorLog != nil {
		t.Errorf("under the setup procfs: readlink /proc/self %v, open error.log %v; want both to succeed",
			r.under.self, r.under.errorLog)
	}
	if r.afterDev != r.ctrDev {
		t.Errorf("/proc after the detach has st_dev %d, want the container's %d (A-4)", r.afterDev, r.ctrDev)
	}
	if !errors.Is(r.after.self, unix.ENOENT) || !errors.Is(r.after.errorLog, unix.ENOENT) {
		t.Errorf("after the detach: readlink /proc/self %v, open error.log %v; want ENOENT for both (A-4)",
			r.after.self, r.after.errorLog)
	}
	if after := fc.mountinfo(t); after != fakeMountsBefore {
		t.Errorf("the fake's /proc/1/mountinfo changed (A-4):\nbefore:\n%s\nafter:\n%s", fakeMountsBefore, after)
	}
}

// nginx-docker-runtime TC-76: Joins leave the host's and the container's mount tables unchanged
// Owner WI 5.1. Type: integration (T0-root). Requirements: FR-11 (step 4), CON-6.
func TestJoinsLeaveMountTablesUnchanged(t *testing.T) {
	requireShadowRoot(t)
	fc := startFakeContainer(t)
	fakeTable := fmt.Sprintf("/proc/%d/mountinfo", fc.pid)
	hostBefore, fakeBefore := readMountinfo(t, "/proc/1/mountinfo"), readMountinfo(t, fakeTable)
	for i := range 50 {
		err := onLockedThread(func() error {
			ns, err := openNSFiles(fc.pid)
			if err != nil {
				return err
			}
			defer closeNSFiles(ns)
			if err := joinContainer(ns); err != nil {
				return err
			}
			return unix.Mount("tmpfs", fakeContainerIncludeDir, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV,
				"size=1m,mode=0700")
		}, nil)
		if err != nil {
			t.Fatalf("join %d: %v", i, err)
		}
	}
	if after := readMountinfo(t, "/proc/1/mountinfo"); after != hostBefore {
		t.Errorf("the host's /proc/1/mountinfo changed:\nbefore:\n%s\nafter:\n%s", hostBefore, after)
	}
	if after := readMountinfo(t, fakeTable); after != fakeBefore {
		t.Errorf("the fake's mountinfo changed:\nbefore:\n%s\nafter:\n%s", fakeBefore, after)
	}
}

// nginx-docker-runtime TC-77: Negative control: without unshare(CLONE_FS) the mount-namespace
// join fails
// Owner WI 5.1. Type: integration (T0-root). Requirements: CON-6, A-1.
func TestJoinWithoutUnshareFSFails(t *testing.T) {
	requireShadowRoot(t)
	fc := startFakeContainer(t)
	err := onLockedThread(func() error {
		fd, err := unix.Open(fc.nsPath("mnt"), unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("open: %w", err)
		}
		defer unix.Close(fd)
		return unix.Setns(fd, unix.CLONE_NEWNS) // The goroutine exits locked, so the thread is discarded
	}, nil)
	if !errors.Is(err, unix.EINVAL) {
		t.Errorf("setns(CLONE_NEWNS) without unshare(CLONE_FS) in the multi-threaded test process: %v, want EINVAL", err)
	}
}

// nginx-docker-runtime TC-ERR32: Each namespace-join failure is named
// Owner WI 5.1. Type: integration (T0-root). Requirements: CON-6, FR-11, OQ-3 (revised) (D-13, A-43).
func TestJoinContainerErrorsNamed(t *testing.T) {
	requireShadowRoot(t)
	fc := startFakeContainer(t)
	ns, err := openNSFiles(fc.pid)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeNSFiles(ns) })
	regular, err := os.Open(fc.rootfs + "/.nexus-marker")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { regular.Close() })
	closed := func() int {
		fd, err := unix.Dup(ns.mnt)
		if err != nil {
			t.Fatal(err)
		}
		if err := unix.Close(fd); err != nil {
			t.Fatal(err)
		}
		return fd
	}
	cases := []struct {
		name  string
		edit  func(*nsFiles)
		want  string
		after bool // The mnt, net and uts joins are done before the failure
	}{
		{"mnt closed", func(n *nsFiles) { n.mnt = closed() },
			"setns into the container's mount namespace: bad file descriptor", false},
		{"mnt regular file", func(n *nsFiles) { n.mnt = int(regular.Fd()) },
			"setns into the container's mount namespace: invalid argument", false},
		{"net is mnt", func(n *nsFiles) { n.net = n.mnt },
			"setns into the container's network namespace: invalid argument", false},
		{"uts is -1", func(n *nsFiles) { n.uts = -1 },
			"setns into the container's UTS namespace: bad file descriptor", false},
		{"ipc is uts", func(n *nsFiles) { n.ipc = n.uts },
			"setns into the container's IPC namespace: invalid argument", true},
		{"pid closed", func(n *nsFiles) { n.pid = closed() },
			"setns into the container's PID namespace: bad file descriptor", true},
		{"pid is net", func(n *nsFiles) { n.pid = n.net },
			"setns into the container's PID namespace: invalid argument", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			broken := ns
			c.edit(&broken)
			var links map[string]string
			err := onLockedThread(func() error { return joinContainer(broken) }, func(tid int) {
				links = map[string]string{}
				for _, n := range []string{"mnt", "net", "uts"} {
					links[n] = taskNS(tid, n)
				}
			})
			if err == nil || err.Error() != c.want {
				t.Errorf("joinContainer: %v, want %q", err, c.want)
			}
			if !c.after {
				return
			}
			for _, n := range []string{"mnt", "net", "uts"} {
				if want := fc.nsLink(t, n); links[n] != want {
					t.Errorf("the failing thread's ns/%s is %s, want the fake's %s: the join stopped early", n,
						links[n], want)
				}
			}
		})
	}
}

// joinEnv reads TestJoinRealContainer's environment. Without
// NEXUS_NGINX_JOIN_PID it skips, naming the variable; with
// NEXUS_NGINX_JOIN_REQUIRED=1 a missing variable or a non-root run fails.
func joinEnv(t *testing.T) (pid int, hostname string, port int, marker string) {
	t.Helper()
	required := os.Getenv("NEXUS_NGINX_JOIN_REQUIRED") == "1"
	stop := t.Skipf
	if required {
		stop = t.Fatalf
	}
	vals := map[string]string{}
	for _, name := range []string{"NEXUS_NGINX_JOIN_PID", "NEXUS_NGINX_JOIN_HOSTNAME", "NEXUS_NGINX_JOIN_PORT",
		"NEXUS_NGINX_JOIN_MARKER"} {
		if vals[name] = os.Getenv(name); vals[name] == "" {
			stop("%s is unset: the real-container join runs in run.sh's nginx-root step (TC-78)", name)
		}
	}
	if os.Geteuid() != 0 {
		stop("needs root: the real-container join calls setns")
	}
	var err error
	if pid, err = strconv.Atoi(vals["NEXUS_NGINX_JOIN_PID"]); err != nil || pid <= 0 {
		t.Fatalf("NEXUS_NGINX_JOIN_PID %q", vals["NEXUS_NGINX_JOIN_PID"])
	}
	if port, err = strconv.Atoi(vals["NEXUS_NGINX_JOIN_PORT"]); err != nil || port <= 0 || port > 65535 {
		t.Fatalf("NEXUS_NGINX_JOIN_PORT %q", vals["NEXUS_NGINX_JOIN_PORT"])
	}
	return pid, vals["NEXUS_NGINX_JOIN_HOSTNAME"], port, vals["NEXUS_NGINX_JOIN_MARKER"]
}

// osReleaseID is the ID= value of an os-release file.
func osReleaseID(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "ID="); ok {
			return strings.Trim(v, `"'`), nil
		}
	}
	return "", fmt.Errorf("%s has no ID= line", path)
}

// nginx-docker-runtime TC-115: The shipped joinContainer joins a real official-image container 100
// times
// Owner WI 5.1. Type: integration (T0-root, real container). Requirements: CON-6, FR-11 (step 2), OQ-3 (revised), A-1, A-3, A-43 (F5, D-13).
func TestJoinRealContainer(t *testing.T) {
	pid, hostname, port, marker := joinEnv(t)
	mountinfo := fmt.Sprintf("/proc/%d/root/proc/1/mountinfo", pid)
	hashBefore := sha256.Sum256([]byte(readMountinfo(t, mountinfo)))
	wantID, err := osReleaseID(fmt.Sprintf("/proc/%d/root/etc/os-release", pid))
	if err != nil {
		t.Fatal(err)
	}
	link := func(name string) string {
		s, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/%s", pid, name))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	ctrIPC, ctrPID := link("ipc"), link("pid")
	selfPID := ownNS(t, "pid")
	if ctrPID == selfPID {
		t.Fatalf("the container shares the test's PID namespace %s: the PID check would be vacuous", ctrPID)
	}
	mntBefore := ownNS(t, "mnt")
	requireHostRefuses(t, port)

	const joins = 100
	var failed, einval int
	for i := range joins {
		var ipc, own, forChildren string
		o := onLockedThread(func() (o joinObservation) {
			ns, err := openNSFiles(pid)
			if err != nil {
				o.err = err
				return o
			}
			defer closeNSFiles(ns)
			if o.err = joinContainer(ns); o.err != nil {
				return o
			}
			var u unix.Utsname
			if err := unix.Uname(&u); err == nil {
				o.nodename = unix.ByteSliceToString(u.Nodename[:])
			}
			if o.marker, err = osReleaseID("/etc/os-release"); err != nil {
				o.marker = err.Error()
			}
			o.resp, o.dialErr = httpGet10(port)
			return o
		}, func(tid int) {
			ipc, own, forChildren = taskNS(tid, "ipc"), taskNS(tid, "pid"), taskNS(tid, "pid_for_children")
		})
		if errors.Is(o.err, unix.EINVAL) {
			einval++
		}
		var problem string
		switch {
		case o.err != nil:
			problem = fmt.Sprintf("joinContainer: %v", o.err)
		case o.nodename != hostname:
			problem = fmt.Sprintf("hostname %q, want %q", o.nodename, hostname)
		case o.marker != wantID:
			problem = fmt.Sprintf("/etc/os-release ID %q, want the image's %q", o.marker, wantID)
		case o.dialErr != nil:
			problem = fmt.Sprintf("GET / on 127.0.0.1:%d: %v", port, o.dialErr)
		case !strings.Contains(o.resp.status, " 200 ") || !strings.HasPrefix(o.resp.server, "nginx") ||
			o.resp.body != marker:
			problem = fmt.Sprintf("GET / on 127.0.0.1:%d: %q, Server %q, body %q; want 200, nginx and %q", port,
				o.resp.status, o.resp.server, o.resp.body, marker)
		case ipc != ctrIPC || forChildren != ctrPID || own != selfPID:
			problem = fmt.Sprintf("ns/ipc %s, ns/pid_for_children %s, ns/pid %s; want %s, %s and %s (A-43)", ipc,
				forChildren, own, ctrIPC, ctrPID, selfPID)
		default:
			continue
		}
		failed++
		if failed <= 20 {
			t.Errorf("join %d: %s", i, problem)
		}
	}
	if failed > 0 || einval > 0 {
		t.Errorf("%d of %d joins failed, %d with EINVAL", failed, joins, einval)
	}
	t.Logf("%d joins into container PID %d: %d failed, %d EINVAL", joins, pid, failed, einval)

	self := onLockedThread(func() error {
		ns, err := openNSFiles(pid)
		if err != nil {
			return err
		}
		defer closeNSFiles(ns)
		if err := joinContainer(ns); err != nil {
			return err
		}
		_, err = os.Readlink("/proc/self")
		return err
	}, nil)
	if !errors.Is(self, unix.ENOENT) {
		t.Errorf("readlink /proc/self after the join: %v, want ENOENT (A-3)", self)
	}
	if hashAfter := sha256.Sum256([]byte(readMountinfo(t, mountinfo))); hashAfter != hashBefore {
		t.Errorf("the container's /proc/1/mountinfo changed: sha256 %x, was %x", hashAfter, hashBefore)
	}
	if mnt := ownNS(t, "mnt"); mnt != mntBefore {
		t.Errorf("the test process's ns/mnt became %s, was %s", mnt, mntBefore)
	}
}

// nginx-docker-runtime TC-123: Only a dial made on the locked goroutine is in the joined network
// namespace (negative control for the join checks)
// Owner WI 5.1. Type: integration (T0-root). Requirements: CON-6, OQ-3, A-1 (review F17).
func TestJoinDialOnLockedThreadOnly(t *testing.T) {
	requireShadowRoot(t)
	fc := startFakeContainer(t)
	requireHostRefuses(t, fc.port)
	for i := range 20 {
		type result struct {
			err     error
			resp    httpResponse
			dialErr error
			httpErr error
		}
		r := onLockedThread(func() (r result) {
			ns, err := openNSFiles(fc.pid)
			if err != nil {
				r.err = err
				return r
			}
			defer closeNSFiles(ns)
			if r.err = joinContainer(ns); r.err != nil {
				return r
			}
			r.resp, r.dialErr = httpGet10(fc.port)
			tr := &http.Transport{DisableKeepAlives: true}
			defer tr.CloseIdleConnections()
			c := &http.Client{Timeout: 2 * time.Second, Transport: tr}
			resp, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/", fc.port))
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
			r.httpErr = err
			return r
		}, nil)
		if r.err != nil {
			t.Fatalf("repetition %d: joinContainer: %v", i, r.err)
		}
		if r.dialErr != nil || r.resp.body != fc.portMarker {
			t.Errorf("repetition %d: the on-thread dial: %+v, %v; want the body %q", i, r.resp, r.dialErr, fc.portMarker)
		}
		if !errors.Is(r.httpErr, syscall.ECONNREFUSED) {
			t.Errorf("repetition %d: the http.Client GET: %v, want ECONNREFUSED: net/http dials off the locked thread", i,
				r.httpErr)
		}
	}
}
