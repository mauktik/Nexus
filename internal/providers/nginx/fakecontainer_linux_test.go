// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

//go:build linux

// The fake container (nginx-docker-runtime WI 5.1, T0-root): a re-exec of
// the test binary as the init of new PID, mount, network, UTS and IPC
// namespaces, laid out as runc lays out the official nginx image. The join
// tests (nsjoin_linux_test.go) and the docker shadow tests join it by setns
// only; it never answers on behalf of the code under test.
//
// Stub-style: SKIP-only (nginx-docker-runtime) for TC-120 (WI 5.3), whose
// body comment is the case's Setup, Steps and Expected.

package nginx

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	// fakeContainerInitEnv makes the test binary the fake container's init.
	fakeContainerInitEnv = "NEXUS_FAKE_CONTAINER_INIT"
	// fakeContainerSpecEnv carries the init's fakeContainerSpec as JSON.
	fakeContainerSpecEnv = "NEXUS_FAKE_CONTAINER_SPEC"
	// capProbeMarker in a fake container's root makes a copy of the test
	// binary at its /usr/sbin/nginx the shadow probe (WI 5.3).
	capProbeMarker = "/.nexus-capprobe"
	// fakeContainerIncludeDir is the container's include directory, the
	// official image's.
	fakeContainerIncludeDir = "/etc/nginx/conf.d"
)

// TestMain is the package's re-exec entry (WI 5.1, test-strategy.md "Which
// binary is the shadow child"). It dispatches before m.Run, so a re-exec
// never runs a test: the fake container's init never returns, and the
// shadow probe exits 0. Anything else is the test run.
func TestMain(m *testing.M) {
	if os.Getenv(fakeContainerInitEnv) == "1" {
		fakeContainerInit()
	}
	if isShadowProbe(os.Args) {
		runShadowProbe()
		os.Exit(0)
	}
	// The main thread is kept for the main goroutine, so no test's locked
	// goroutine can run on it. Go ends a thread whose goroutine exits
	// locked, except the main thread, which it parks forever (runtime/proc.go
	// mexit: "This is the main thread. Just wedge it."): a join on it would
	// leave the thread-group leader, whose ns links /proc/<pid>/ns shows, in
	// a joined namespace for the rest of the run.
	runtime.LockOSThread()
	os.Exit(m.Run())
}

// isShadowProbe reports whether this process is the shadow probe: the test
// binary run as [<…>/nginx, -t] in a root that holds capProbeMarker.
func isShadowProbe(args []string) bool {
	if len(args) != 2 || filepath.Base(args[0]) != "nginx" || args[1] != "-t" {
		return false
	}
	_, err := os.Lstat(capProbeMarker)
	return err == nil
}

// runShadowProbe is the shadow probe's body. WI 5.3 gives it its output
// lines (TC-82, TC-117, TC-120); until then it reports nothing and nginx
// -t's success is its exit 0.
func runShadowProbe() {}

// fakeContainerSpec is what the fake container's init is told.
type fakeContainerSpec struct {
	Rootfs     string `json:"rootfs"`
	IncludeDir string `json:"includeDir"`
	Hostname   string `json:"hostname"`
	Port       int    `json:"port"`
	PortMarker string `json:"portMarker"`
}

// The init's two pipes: it reports on fd 3 and takes requests on fd 4. The
// request pipe is also its lifeline: it exits on EOF.
const (
	fakeInitStatusFd  = 3
	fakeInitControlFd = 4
)

// fakeContainerInit is the fake container's init, PID 1 of its own PID
// namespace. It builds the runc layout, reports "ready <port> <msgq>", and
// serves requests until its lifeline closes. It never returns.
func fakeContainerInit() {
	status := os.NewFile(fakeInitStatusFd, "status")
	control := os.NewFile(fakeInitControlFd, "control")
	fail := func(step string, err error) {
		fmt.Fprintf(status, "error %s: %v\n", step, err)
		os.Exit(1)
	}
	var spec fakeContainerSpec
	if err := json.Unmarshal([]byte(os.Getenv(fakeContainerSpecEnv)), &spec); err != nil {
		fail("reading the spec", err)
	}
	q, err := fakeContainerSetup(spec)
	if err != nil {
		fail("setup", err)
	}
	if _, err := fmt.Fprintf(status, "ready %d %d\n", spec.Port, q); err != nil {
		os.Exit(1)
	}
	sc := bufio.NewScanner(control)
	for sc.Scan() {
		switch sc.Text() {
		case "mountinfo":
			b, err := os.ReadFile("/proc/1/mountinfo")
			if err != nil {
				fmt.Fprintf(status, "error %v\n", err)
				continue
			}
			fmt.Fprintf(status, "ok %d\n", len(b))
			if _, err := status.Write(b); err != nil {
				os.Exit(1)
			}
		default:
			fmt.Fprintf(status, "error unknown request %q\n", sc.Text())
		}
	}
	os.Exit(0)
}

// fakeContainerSetup is the init's layout, in runc's order: every mount
// private, the rootfs bound onto itself, the host includeDir bound onto
// <rootfs>/etc/nginx/conf.d, pivot_root, the container's own proc, the
// /dev and error-log symlinks, the hostname, lo with the marker listener
// and the System V message queue. It returns the queue's id.
func fakeContainerSetup(spec fakeContainerSpec) (int, error) {
	if err := unix.Mount("none", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return 0, fmt.Errorf("making / private: %w", err)
	}
	if err := unix.Mount(spec.Rootfs, spec.Rootfs, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return 0, fmt.Errorf("binding the rootfs onto itself: %w", err)
	}
	if err := unix.Mount(spec.IncludeDir, filepath.Join(spec.Rootfs, fakeContainerIncludeDir), "", unix.MS_BIND, ""); err != nil {
		return 0, fmt.Errorf("binding the includeDir: %w", err)
	}
	if err := unix.Chdir(spec.Rootfs); err != nil {
		return 0, err
	}
	if err := unix.PivotRoot(".", "."); err != nil {
		return 0, fmt.Errorf("pivot_root: %w", err)
	}
	if err := unix.Unmount(".", unix.MNT_DETACH); err != nil {
		return 0, fmt.Errorf("detaching the old root: %w", err)
	}
	if err := unix.Chdir("/"); err != nil {
		return 0, err
	}
	if err := unix.Mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return 0, fmt.Errorf("mounting the container's proc: %w", err)
	}
	for link, target := range map[string]string{
		"/dev/stdout":              "/proc/self/fd/1",
		"/dev/stderr":              "/proc/self/fd/2",
		"/var/log/nginx/error.log": "/dev/stderr",
	} {
		if err := os.Symlink(target, link); err != nil {
			return 0, err
		}
	}
	if err := unix.Sethostname([]byte(spec.Hostname)); err != nil {
		return 0, fmt.Errorf("sethostname: %w", err)
	}
	if err := loopbackUp(); err != nil {
		return 0, fmt.Errorf("bringing lo up: %w", err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(spec.Port))
	if err != nil {
		return 0, err
	}
	go serveMarker(ln, spec.PortMarker)
	q, err := msgget()
	if err != nil {
		return 0, fmt.Errorf("msgget: %w", err)
	}
	if err := os.WriteFile("/.nexus-msgq", []byte(strconv.Itoa(q)+"\n"), 0o644); err != nil {
		return 0, err
	}
	return q, nil
}

// loopbackUp sets IFF_UP on lo, which a new network namespace has down.
func loopbackUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		return err
	}
	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP)
	return unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr)
}

// serveMarker answers every connection with an HTTP/1.0 200 whose body is
// marker. It runs until the init exits.
func serveMarker(ln net.Listener, marker string) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				return
			}
			r := bufio.NewReader(io.LimitReader(c, 4096))
			for {
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if line == "\r\n" || line == "\n" {
					break
				}
			}
			fmt.Fprintf(c, "HTTP/1.0 200 OK\r\nServer: nexus-fake\r\nContent-Length: %d\r\n\r\n%s", len(marker), marker)
		}()
	}
}

// msgget creates one System V message queue, IPC_PRIVATE, in the calling
// thread's IPC namespace.
func msgget() (int, error) {
	id, _, errno := unix.Syscall(unix.SYS_MSGGET, unix.IPC_PRIVATE, unix.IPC_CREAT|0o600, 0)
	if errno != 0 {
		return 0, errno
	}
	return int(id), nil
}

// msgStat is msgctl(q, IPC_STAT) in the calling thread's IPC namespace. It
// returns the raw msqid64_ds, so that two answers can be told apart.
func msgStat(q int) ([]byte, error) {
	var buf [256]byte
	_, _, errno := unix.Syscall(unix.SYS_MSGCTL, uintptr(q), unix.IPC_STAT, uintptr(unsafe.Pointer(&buf[0])))
	if errno != 0 {
		return nil, errno
	}
	return buf[:], nil
}

// fakeContainer is a running fake container, seen from the host.
type fakeContainer struct {
	pid        int    // The init's host PID
	rootfs     string // Its root, a host directory
	includeDir string // The host directory bound onto its /etc/nginx/conf.d
	hostname   string // nexus-fake-<random>
	marker     string // The content of its /.nexus-marker
	port       int    // Its loopback listener's port, only in its network namespace
	portMarker string // The listener's HTTP body
	msgq       int    // Its System V message queue
	pdeathsig  bool   // Whether the init survived Go's Pdeathsig check (A-51)

	status  *bufio.Reader
	statusF *os.File
	control *os.File
	log     *syncBuffer
}

// randHex is 2n random lowercase hex digits.
func randHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// refusedPort picks a port from 20000 to 29999 that the host's network
// namespace refuses, as WI 1.4's spike.sh does.
func refusedPort(t *testing.T) int {
	t.Helper()
	for range 5 {
		n, err := rand.Int(rand.Reader, big.NewInt(10000))
		if err != nil {
			t.Fatal(err)
		}
		port := 20000 + int(n.Int64())
		if _, err := httpGet10(port); errors.Is(err, syscall.ECONNREFUSED) {
			return port
		}
	}
	t.Fatal("no port from 20000 to 29999 that the host refuses in 5 tries")
	return 0
}

// startFakeContainer starts a fake container over a fresh host includeDir.
// t.Cleanup ends it: the lifeline closes, the init is killed from the host
// and reaped, and its namespaces end with it.
func startFakeContainer(t *testing.T) *fakeContainer {
	t.Helper()
	requireShadowRoot(t)
	base := t.TempDir()
	fc := &fakeContainer{rootfs: filepath.Join(base, "rootfs"), includeDir: filepath.Join(base, "inc"),
		hostname: "nexus-fake-" + randHex(t, 4), marker: randHex(t, 16), port: refusedPort(t),
		portMarker: randHex(t, 16), log: &syncBuffer{}}
	for _, d := range []string{"dev", "proc", "tmp", "run", "etc/nginx/conf.d", "var/log/nginx", "usr/sbin"} {
		if err := os.MkdirAll(filepath.Join(fc.rootfs, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(fc.includeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTree(t, fc.includeDir, map[string]string{"default.conf": "server { listen 80; }\n"})
	if err := os.WriteFile(filepath.Join(fc.rootfs, ".nexus-marker"), []byte(fc.marker), 0o644); err != nil {
		t.Fatal(err)
	}
	installFakeNginx(t, filepath.Join(fc.rootfs, "usr/sbin/nginx"), fakeConfig{IncludeDir: fakeContainerIncludeDir,
		ErrorLogDir: "/var/log/nginx", PidDir: "/run", TempDir: "/tmp"})
	spec, err := json.Marshal(fakeContainerSpec{Rootfs: fc.rootfs, IncludeDir: fc.includeDir, Hostname: fc.hostname,
		Port: fc.port, PortMarker: fc.portMarker})
	if err != nil {
		t.Fatal(err)
	}
	// A-51: with Pdeathsig, Go's child sees getppid() 0 and sends itself
	// SIGKILL before its exec; as its PID namespace's init it ignores that
	// signal and execs. If it did not, the init runs without Pdeathsig, and
	// its lifeline alone ends it.
	fc.pdeathsig = true
	if err := fc.start(t, spec, syscall.SIGKILL); err != nil {
		t.Logf("A-51: the fake init did not survive Pdeathsig (%v); starting it with its lifeline only", err)
		fc.pdeathsig = false
		if err := fc.start(t, spec, 0); err != nil {
			t.Fatalf("starting the fake container: %v\ninit output:\n%s", err, fc.log)
		}
	}
	return fc
}

// start starts the init and waits for its readiness. The init is started
// from a goroutine locked to its OS thread until it is reaped: a death
// signal follows the thread that forked, and a goroutine that exits locked
// ends its thread, which the join tests do hundreds of times.
func (fc *fakeContainer) start(t *testing.T, spec []byte, pdeathsig syscall.Signal) error {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	statusR, statusW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	controlR, controlW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), fakeContainerInitEnv+"=1", fakeContainerSpecEnv+"="+string(spec))
	cmd.ExtraFiles = []*os.File{statusW, controlR}
	cmd.Stdout, cmd.Stderr = fc.log, fc.log
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: pdeathsig,
		Cloneflags: syscall.CLONE_NEWPID | syscall.CLONE_NEWNS | syscall.CLONE_NEWNET | syscall.CLONE_NEWUTS |
			syscall.CLONE_NEWIPC}
	started := make(chan error)
	stop := make(chan struct{})
	reaped := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := cmd.Start(); err != nil {
			started <- err
			return
		}
		started <- nil
		<-stop
		_ = cmd.Process.Kill() // From the host's PID namespace, so forced; it may have exited already
		reaped <- cmd.Wait()
	}()
	err = <-started
	statusW.Close()
	controlR.Close()
	if err != nil {
		statusR.Close()
		controlW.Close()
		return err
	}
	var once bool
	end := func() {
		if once {
			return
		}
		once = true
		controlW.Close()
		close(stop)
		select {
		case <-reaped:
		case <-time.After(30 * time.Second):
			t.Errorf("the fake container init %d was not reaped within 30s", cmd.Process.Pid)
		}
		statusR.Close()
	}
	fc.pid, fc.statusF, fc.control = cmd.Process.Pid, statusR, controlW
	fc.status = bufio.NewReader(statusR)
	if err := statusR.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line, err := fc.status.ReadString('\n')
	if err == nil {
		err = fc.checkReady(line, exe)
	}
	if err != nil {
		end()
		return fmt.Errorf("%w (status %q)", err, line)
	}
	t.Cleanup(end)
	return nil
}

// checkReady checks the readiness line and that the init reached its exec:
// its host exe link is the test binary.
func (fc *fakeContainer) checkReady(line, exe string) error {
	f := strings.Fields(line)
	if len(f) != 3 || f[0] != "ready" || f[1] != strconv.Itoa(fc.port) {
		return fmt.Errorf("the init did not report readiness")
	}
	q, err := strconv.Atoi(f[2])
	if err != nil {
		return err
	}
	fc.msgq = q
	got, err := os.Stat(fmt.Sprintf("/proc/%d/exe", fc.pid))
	if err != nil {
		return err
	}
	want, err := os.Stat(exe)
	if err != nil {
		return err
	}
	if !os.SameFile(got, want) {
		return fmt.Errorf("the init's exe is not the test binary")
	}
	return nil
}

// nsPath is the init's /proc/<pid>/ns/<name> on the host.
func (fc *fakeContainer) nsPath(name string) string {
	return fmt.Sprintf("/proc/%d/ns/%s", fc.pid, name)
}

// nsLink is the init's ns/<name> link text, as read from the host.
func (fc *fakeContainer) nsLink(t *testing.T, name string) string {
	t.Helper()
	s, err := os.Readlink(fc.nsPath(name))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// mountinfo is the fake's own /proc/1/mountinfo, read by its init and sent
// over the control pipe.
func (fc *fakeContainer) mountinfo(t *testing.T) string {
	t.Helper()
	if _, err := io.WriteString(fc.control, "mountinfo\n"); err != nil {
		t.Fatal(err)
	}
	if err := fc.statusF.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line, err := fc.status.ReadString('\n')
	if err != nil {
		t.Fatalf("the fake init's answer: %v", err)
	}
	var n int
	if _, err := fmt.Sscanf(line, "ok %d\n", &n); err != nil {
		t.Fatalf("the fake init's answer %q: %v", line, err)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(fc.status, b); err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// nginx-docker-runtime TC-73: The fake container reproduces the runc layout the shadow depends on
// Owner WI 5.1. Type: integration (T0-root). Requirements: CON-6, A-32, A-3, A-43.
//
// The helpers of steps 2 and 3 join by a bare setns on a locked thread, not
// by joinContainer, so the fake's fidelity does not rest on the code under
// test.
func TestFakeContainerFidelity(t *testing.T) {
	requireShadowRoot(t)
	fc := startFakeContainer(t)
	if !fc.pdeathsig {
		t.Errorf("A-51: the fake init did not survive Go's Pdeathsig check before its exec\ninit output:\n%s", fc.log)
	}

	// Step 1: from the host.
	for _, ns := range []string{"pid", "mnt", "net", "uts", "ipc"} {
		self, err := os.Readlink("/proc/self/ns/" + ns)
		if err != nil {
			t.Fatal(err)
		}
		if got := fc.nsLink(t, ns); got == self {
			t.Errorf("the fake's ns/%s is the test process's: %s", ns, got)
		}
	}
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", fc.pid))
	if err != nil {
		t.Fatal(err)
	}
	nspid := statusField(string(status), "NSpid")
	if f := strings.Fields(nspid); len(f) != 2 || f[1] != "1" {
		t.Errorf("NSpid %q, want two values, the last 1", nspid)
	}
	root, err := os.Stat(fmt.Sprintf("/proc/%d/root", fc.pid))
	if err != nil {
		t.Fatal(err)
	}
	hostRoot, err := os.Stat("/")
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(root, hostRoot) {
		t.Error("the fake's root is the host's /")
	}

	// Step 2: from a thread joined to its mount namespace.
	var incStat unix.Stat_t
	if err := unix.Stat(fc.includeDir, &incStat); err != nil {
		t.Fatal(err)
	}
	type layout struct {
		stdout, stderr, errorLog, marker string
		conf                             unix.Stat_t
		err                              error
	}
	l := onLockedThread(func() (l layout) {
		fd, err := unix.Open(fc.nsPath("mnt"), unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			l.err = err
			return l
		}
		defer unix.Close(fd)
		if err := unix.Unshare(unix.CLONE_FS); err != nil {
			l.err = err
			return l
		}
		if err := unix.Setns(fd, unix.CLONE_NEWNS); err != nil {
			l.err = err
			return l
		}
		var errs []error
		var e error
		l.stdout, e = os.Readlink("/dev/stdout")
		errs = append(errs, e)
		l.stderr, e = os.Readlink("/dev/stderr")
		errs = append(errs, e)
		l.errorLog, e = os.Readlink("/var/log/nginx/error.log")
		errs = append(errs, e)
		errs = append(errs, unix.Stat(fakeContainerIncludeDir, &l.conf))
		b, e := os.ReadFile("/.nexus-marker")
		l.marker = string(b)
		l.err = errors.Join(append(errs, e)...)
		return l
	}, nil)
	if l.err != nil {
		t.Fatalf("reading the layout in the fake's mount namespace: %v", l.err)
	}
	if l.stdout != "/proc/self/fd/1" || l.stderr != "/proc/self/fd/2" || l.errorLog != "/dev/stderr" {
		t.Errorf("/dev/stdout -> %q, /dev/stderr -> %q, error.log -> %q; want /proc/self/fd/1, /proc/self/fd/2, /dev/stderr",
			l.stdout, l.stderr, l.errorLog)
	}
	if l.conf.Dev != incStat.Dev || l.conf.Ino != incStat.Ino {
		t.Errorf("/etc/nginx/conf.d is (%d, %d), want the host includeDir's (%d, %d)", l.conf.Dev, l.conf.Ino,
			incStat.Dev, incStat.Ino)
	}
	if l.marker != fc.marker {
		t.Errorf("/.nexus-marker %q, want %q", l.marker, fc.marker)
	}

	// Step 3: the message queue, from a thread joined to its IPC namespace
	// and from the test process.
	requireHostLacksQueue(t, fc, fakeQueueStat(t, fc))
}

// statusField is the value of a /proc/<pid>/status field.
func statusField(status, name string) string {
	for _, line := range strings.Split(status, "\n") {
		if v, ok := strings.CutPrefix(line, name+":"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// nginx-docker-runtime TC-120: The fake container's D-13 options, and checkConfinement reports
// every posture that D-13 rules out (negative controls)
// Owner WI 5.3. Type: integration (T0-root). Requirements: CON-6, FR-11, OQ-3 (revised), A-5, A-32, A-40, A-45, A-47 (D-13; review F27).
func TestFakeContainerConfinementControls(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-120 (WI 5.3)")

	// Setup:
	//   - `requireShadowRoot`. The fake init's D-13 options (WI 5.3), applied before readiness:
	//     - **cgroup:** the test makes `nexus-fake-<random>` under its own cgroup (v2), or the same
	//       name in each v1 controller hierarchy, and moves the init into it. With `device-deny`, block
	//       devices are denied there: on v2 a `BPF_PROG_TYPE_CGROUP_DEVICE` program attached with
	//       `BPF_F_ALLOW_MULTI` that returns 0 for `BPF_DEVCG_DEV_BLOCK`, loaded with the raw `bpf(2)`
	//       syscall; on v1 `b *:* rwm` written to `devices.deny`. `t.Cleanup` moves leftover processes
	//       out and removes the cgroup;
	//     - **masked `/proc`:** after mounting its own `proc`, the init binds `/dev/null` over
	//       `/proc/kcore` and makes read-only binds of `/proc/sys` and `/proc/sysrq-trigger`, as runc
	//       does for Docker's defaults;
	//     - **capabilities:** `extra-caps` (the full root bounding set), `docker-default`
	//       (`proc-master.txt`'s `cap_bnd`; real-shape source WI 1.4) or `narrow` (the full set without
	//       `CAP_FOWNER` and `CAP_NET_BIND_SERVICE`);
	//     - **block node:** the rootfs's `/dev` is a tmpfs mounted without `MS_NODEV`, holding
	//       `/dev/nexus-blk`, a block node with the major and minor of the first entry of the host's
	//       `/sys/class/block`;
	//     - **IPC marker:** WI 5.1's message queue, whose id the init also writes to `/.nexus-msgq` in
	//       the rootfs for the probe.
	//   - `probeConfinement()` is one function, shared by the `TestMain` probe (TC-121) and the
	//     controls. It writes to no file that exists. It returns `key=value` lines; each call result is
	//     `ok` or an errno name:
	//     - `pid` (`getpid()`), `ns_pid` and `ns_ipc` (`readlink` of `/proc/self/ns/pid` and `ns/ipc`,
	//       or the errno), `proc_self` (`readlink /proc/self`);
	//     - `msgctl` (`IPC_STAT` on the id in `/.nexus-msgq`);
	//     - `proc_pids` (the sorted numeric entries of `/proc`, comma-separated);
	//     - `core_pattern_wronly` (an open-only `O_WRONLY|O_CLOEXEC` of
	//       `/proc/sys/kernel/core_pattern`, closed at once, never written) and `kcore`
	//       (`<major>:<minor>` of `/proc/kcore` when it is a character device, else `notchar`);
	//     - `cgroup` (the lines of `/proc/self/cgroup` joined with `;`);
	//     - `blk_open` (an `O_RDONLY|O_CLOEXEC` open of `/dev/nexus-blk`, closed at once, nothing
	//       read);
	//     - the `CapInh`, `CapPrm`, `CapEff`, `CapBnd`, `CapAmb`, `NoNewPrivs` and `Seccomp` lines of
	//       `/proc/self/status`;
	//     - `keyctl` (`KEYCTL_GET_KEYRING_ID` of `KEY_SPEC_USER_KEYRING`, create 0), `unshare_userns`
	//       (`unshare(CLONE_NEWUSER)`), `clone3` (a raw `clone3` with an invalid size);
	//     - `errorlog` (an `O_WRONLY|O_APPEND` open of `/var/log/nginx/error.log`, closed at once).
	//   - `checkConfinement(lines, fake)` returns one named violation for each property that fails (WI
	//     5.3's P1 to P9):
	//     - **P1, PID namespace:** `ns_pid` equals the fake init's `ns/pid` read on the host, and
	//       `proc_self` is `ok`;
	//     - **P2, IPC namespace:** `ns_ipc` equals the init's, and `msgctl` is `ok`;
	//     - **P3, the container's `/proc`:** `proc_pids` is exactly the fake's PID-namespace members,
	//       `1` and the probe's own `pid` (the test checks from the host, before the run, that the init
	//       is the fake's only member), and no host PID appears;
	//     - **P4, Docker's masks stay:** `core_pattern_wronly` is `EROFS`, and `kcore` is `1:3`;
	//     - **P5, cgroup:** `cgroup` equals the fake init's `/proc/<init>/cgroup` lines;
	//     - **P6, device rules:** with `device-deny`, `blk_open` is `EPERM`;
	//     - **P7, capabilities:** `CapBnd`, `CapPrm` and `CapEff` equal the init's `CapBnd`, and
	//       `CapInh` and `CapAmb` are 0;
	//     - **P8, `no_new_privs` and seccomp:** `NoNewPrivs` is 1, `Seccomp` is 2, `keyctl` and
	//       `unshare_userns` are `EPERM`, and `clone3` is `ENOSYS`;
	//     - **P9, the error log:** `errorlog` is `ok` (A-3; TC-121 also requires the verdict `valid:
	//       true`).
	//   - **The control harness.** Each control is a fresh re-exec of the test binary (`TestMain` entry
	//     `NEXUS_CONFINE_CONTROL=<name>`), started like the shadow child: with the fake's five
	//     namespace fds at 4 to 8 and its cgroup directory fds from 9. It locks its main goroutine's
	//     thread, never unlocks it, and runs the shipped `joinContainer`, `setupProc`, `enterCgroups`,
	//     the fd hygiene, `dropSetupProc`, `narrowCredentials`, `installShadowFilter` and
	//     `runNginxChild`'s `ForkExec` of `/usr/sbin/nginx -t` (the probe), with exactly one step
	//     changed. It relays the probe's lines to its stdout. A re-exec is used, not a locked goroutine
	//     of the test process, because `enterCgroups` moves the whole calling process into the fake's
	//     cgroup (open item N-15). The controls are test code only, with no production seam:
	//     - `exec-no-fork`: the D-12-era posture. `syscall.Exec` of the probe on the joined thread
	//       instead of the fork, so it stays outside the fake's PID namespace;
	//     - `no-cgroup`: no `enterCgroups` (run with `device-deny`);
	//     - `no-narrow`: no `narrowCredentials` (run under `docker-default`, and under `narrow` for
	//       TC-82). `installShadowFilter` is preceded by a bare `PR_SET_NO_NEW_PRIVS`, so the filter
	//       still loads;
	//     - `no-filter`: no `installShadowFilter`.
	// Steps:
	//   1. Fake fidelity, from the host, with `docker-default` and `device-deny`:
	//      - the init's `/proc/<init>/cgroup` names `nexus-fake-<random>`; on v2, `BPF_PROG_QUERY` on
	//        that cgroup lists one `BPF_CGROUP_DEVICE` program, and on v1 its `devices.list` lacks `b
	//        *:* rwm`;
	//      - `/proc/<init>/root/proc/kcore` is character device 1:3, and `statvfs` of
	//        `/proc/<init>/root/proc/sys` has `ST_RDONLY`;
	//      - `/proc/<init>/root/dev/nexus-blk` is a block device with `blk_dev`'s numbers, and the
	//        init's mountinfo shows `/dev` without `nodev`;
	//      - the init's `CapBnd` equals `cap_bnd`.
	//   2. Run each control and parse its lines.
	//   3. Run `checkConfinement` on each.
	//   4. Hash the fake's `/proc/1/mountinfo` and the host's `/proc/self/mountinfo` before step 2 and
	//     after step 3.
	// Expected:
	//   - Step 1 holds in full. A fake without a mask, a device rule or its own cgroup fails here,
	//     before any control relies on it.
	//   - `exec-no-fork` is reported for P1 (`proc_self` is `ENOENT`), P3 (`proc_pids` lacks the
	//     probe's host `pid`) and P9 (`errorlog` is `ENOENT`), and for none of P2 or P4 to P8.
	//   - `no-cgroup` is reported for P5 and P6 (`blk_open` is `ok`), and not for P1 to P4 or P7 to P9.
	//   - `no-narrow` under `docker-default` is reported for P7, naming the capabilities outside
	//     `cap_bnd` (`CAP_SYS_ADMIN` among them).
	//   - `no-filter` is reported for P8 (`Seccomp` is 0, `keyctl` is `ok`, `clone3` is `EINVAL`).
	//   - Each violation's message names the property and the value read.
	//   - Both mount-table hashes are unchanged, no control process is left in the fake's PID namespace
	//     or cgroup, and the rootfs holds no file that was not there before.
}
