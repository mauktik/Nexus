// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

//go:build linux

// The fake container (nginx-docker-runtime WI 5.1, T0-root): a re-exec of
// the test binary as the init of new PID, mount, network, UTS and IPC
// namespaces, laid out as runc lays out the official nginx image. The join
// tests (nsjoin_linux_test.go) and the docker shadow tests join it by setns
// only; it never answers on behalf of the code under test.
//
// WI 5.3 gives it D-13's parts of a real container (TC-120): a cgroup of
// its own, with block devices denied on request; Docker's masks on its
// /proc; a /dev tmpfs without nodev holding a host block node; and a
// capability bounding set of its own. It also adds the shadow probe's
// lines, probeConfinement and checkConfinement, and the control harness,
// whose controls are test code only, with no production seam.

package nginx

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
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
	"slices"
	"sort"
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
	// The test binary as the docker shadow's child (WI 5.3): shadowExe is
	// it, or a symlink to it whose sidecar names a stand-in, a control or a
	// wrapper. The child's environment is nginxEnv(), so argv alone
	// selects this; an unnamed one is the TC-129 stand-in, which runs
	// nothing.
	if len(os.Args) == 5 && os.Args[1] == HelperCommand && os.Args[2] == "shadow-test" && os.Args[3] == "--dir" {
		os.Exit(shadowChildStandIn(os.Args[0], os.Args[4]))
	}
	if p := os.Getenv(shadowHelperEnv); p != "" {
		os.Exit(shadowHelperMain(p))
	}
	if os.Getenv(joinSleepEnv) == "1" {
		os.Exit(joinSleepMain())
	}
	if os.Getenv(execStandInEnv) == "1" {
		_, _ = io.Copy(io.Discard, os.Stdin)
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

// runShadowProbe is the shadow probe's body (TC-82, TC-117, TC-120): one
// "fds:" line, the descriptors it was started with (inheritedFds), then
// probeConfinement's key=value lines. nginx -t's success is its exit 0.
func runShadowProbe() {
	fds, err := inheritedFds()
	if err != nil {
		fmt.Printf("fds: %v\n", err)
	} else {
		fmt.Printf("fds: %s\n", strings.Trim(fmt.Sprint(fds), "[]"))
	}
	for _, l := range probeConfinement() {
		fmt.Println(l)
	}
}

// fakeContainerSpec is what the fake container's init is told.
type fakeContainerSpec struct {
	Rootfs     string `json:"rootfs"`
	IncludeDir string `json:"includeDir"`
	Hostname   string `json:"hostname"`
	Port       int    `json:"port"`
	PortMarker string `json:"portMarker"`
	// D-13's parts of a real container (WI 5.3).
	Cgroups         []string `json:"cgroups,omitempty"`  // Host cgroup directories the init moves itself into first
	BlockDev        string   `json:"blockDev,omitempty"` // "<major>:<minor>" of /dev/nexus-blk, or none
	CapBnd          uint64   `json:"capBnd,omitempty"`   // The bounding set to narrow to; 0 keeps the full set
	CapLast         int      `json:"capLast,omitempty"`
	ProcTmpfs       bool     `json:"procTmpfs,omitempty"`       // A tmpfs on /proc instead of a procfs (TC-ERR38)
	PlainIncludeDir bool     `json:"plainIncludeDir,omitempty"` // /etc/nginx/conf.d not the includeDir's bind (TC-ERR33)
	// SharedIncludeDir makes the includeDir's bind a shared mount with a
	// peer at /nexus-peer, as a bind of `-v …:…:rshared` is: the hazard the
	// private remount of joinContainer exists to remove (CR-7).
	SharedIncludeDir bool `json:"sharedIncludeDir,omitempty"`
}

// fakeInitServeEnv carries the message queue's id to the init's second
// image, after the capability exec: its layout is built, so it only
// listens and serves.
const fakeInitServeEnv = "NEXUS_FAKE_CONTAINER_SERVE"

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
	var q int
	var err error
	if serve := os.Getenv(fakeInitServeEnv); serve != "" {
		if q, err = strconv.Atoi(serve); err != nil {
			fail("the serve image's queue", err)
		}
	} else {
		if q, err = fakeContainerSetup(spec); err != nil {
			fail("setup", err)
		}
		if spec.CapBnd != 0 {
			fail("narrowing the capability bounding set", narrowInitAndExec(spec, q))
		}
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(spec.Port))
	if err != nil {
		fail("listening", err)
	}
	go serveMarker(ln, spec.PortMarker)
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
// <rootfs>/etc/nginx/conf.d, a /dev tmpfs without nodev with null and the
// block node, its cgroup, pivot_root, the container's own proc with
// Docker's masks, the /dev and error-log symlinks, the hostname, lo and the
// System V message queue. It returns the queue's id.
func fakeContainerSetup(spec fakeContainerSpec) (int, error) {
	if err := unix.Mount("none", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return 0, fmt.Errorf("making / private: %w", err)
	}
	if err := unix.Mount(spec.Rootfs, spec.Rootfs, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return 0, fmt.Errorf("binding the rootfs onto itself: %w", err)
	}
	if !spec.PlainIncludeDir {
		if err := unix.Mount(spec.IncludeDir, filepath.Join(spec.Rootfs, fakeContainerIncludeDir), "", unix.MS_BIND, ""); err != nil {
			return 0, fmt.Errorf("binding the includeDir: %w", err)
		}
		if spec.SharedIncludeDir {
			// Unlike runc's default rprivate bind: shared, with a peer in the
			// same namespace, so a copy of the namespace stays a peer of both.
			conf, peer := filepath.Join(spec.Rootfs, fakeContainerIncludeDir), filepath.Join(spec.Rootfs, "nexus-peer")
			if err := os.MkdirAll(peer, 0o755); err != nil {
				return 0, fmt.Errorf("making the peer directory: %w", err)
			}
			if err := unix.Mount("", conf, "", unix.MS_SHARED, ""); err != nil {
				return 0, fmt.Errorf("making the includeDir's bind shared: %w", err)
			}
			if err := unix.Mount(conf, peer, "", unix.MS_BIND, ""); err != nil {
				return 0, fmt.Errorf("binding the peer of the includeDir's bind: %w", err)
			}
		}
	}
	if err := fakeDev(filepath.Join(spec.Rootfs, "dev"), spec.BlockDev); err != nil {
		return 0, fmt.Errorf("the fake's /dev: %w", err)
	}
	// After the mknod, which the cgroup's device rules would deny; before
	// pivot_root, while the host's cgroup paths resolve.
	for _, d := range spec.Cgroups {
		// "0" is the writing process: the whole init, every thread.
		if err := os.WriteFile(filepath.Join(d, "cgroup.procs"), []byte("0"), 0); err != nil {
			return 0, fmt.Errorf("entering the fake's cgroup %s: %w", d, err)
		}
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
	if spec.ProcTmpfs {
		if err := unix.Mount("tmpfs", "/proc", "tmpfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "size=64k"); err != nil {
			return 0, fmt.Errorf("mounting a tmpfs on /proc: %w", err)
		}
	} else {
		if err := unix.Mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
			return 0, fmt.Errorf("mounting the container's proc: %w", err)
		}
		if err := dockerProcMasks(); err != nil {
			return 0, fmt.Errorf("Docker's masks on /proc: %w", err)
		}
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

	// D-13 (WI 5.3), read from the host once the init is ready.
	opts        fakeOptions
	cgroup      *fakeCgroup
	blk         string   // "<major>:<minor>" of /dev/nexus-blk, or "" when the host has no block device
	nsPID       string   // The init's ns/pid link
	nsIPC       string   // The init's ns/ipc link
	cgroupLines []string // The init's /proc/<pid>/cgroup lines
	capBnd      uint64   // The init's CapBnd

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

// fakeOptions are the fake init's D-13 options (WI 5.3), applied before
// its readiness. The zero value is the fake of WI 5.1 with D-13's layout:
// a cgroup of its own, Docker's masks on its /proc, a /dev tmpfs without
// nodev holding /dev/nexus-blk, the full root bounding set, and fakenginx
// as its nginx.
type fakeOptions struct {
	caps             string         // "" or "extra-caps" (the full set), "docker-default" or "narrow"
	deviceDeny       bool           // Block devices denied in its cgroup
	probe            bool           // Its /usr/sbin/nginx is the shadow probe, a copy of the test binary
	controls         map[string]any // fakenginx's controls
	procTmpfs        bool           // A tmpfs on /proc instead of a procfs (TC-ERR38)
	plainIncludeDir  bool           // /etc/nginx/conf.d is a plain directory, not the includeDir's bind (TC-ERR33)
	sharedIncludeDir bool           // The includeDir's bind is shared with a peer at /nexus-peer (CR-7)
}

// startFakeContainer starts a fake container over a fresh host includeDir.
// t.Cleanup ends it: the lifeline closes, the init is killed from the host
// and reaped, and its namespaces end with it.
func startFakeContainer(t *testing.T) *fakeContainer {
	t.Helper()
	return startFakeContainerWith(t, fakeOptions{})
}

// startFakeContainerWith starts a fake container with opts. Its cgroup is
// removed after the init is reaped.
func startFakeContainerWith(t *testing.T, opts fakeOptions) *fakeContainer {
	t.Helper()
	requireShadowRoot(t)
	base := t.TempDir()
	fc := &fakeContainer{rootfs: filepath.Join(base, "rootfs"), includeDir: filepath.Join(base, "inc"),
		hostname: "nexus-fake-" + randHex(t, 4), marker: randHex(t, 16), port: refusedPort(t),
		portMarker: randHex(t, 16), log: &syncBuffer{}, opts: opts}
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
	if opts.probe {
		installProbe(t, filepath.Join(fc.rootfs, "usr/sbin/nginx"))
		if err := os.WriteFile(filepath.Join(fc.rootfs, capProbeMarker), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		installFakeNginx(t, filepath.Join(fc.rootfs, "usr/sbin/nginx"), fakeConfig{IncludeDir: fakeContainerIncludeDir,
			ErrorLogDir: "/var/log/nginx", PidDir: "/run", TempDir: "/tmp", Controls: opts.controls})
	}
	// Made before the init starts, so its cleanup runs after the init's.
	fc.cgroup = makeFakeCgroup(t, opts.deviceDeny)
	fc.blk = firstBlockDev(t)
	sp := fakeContainerSpec{Rootfs: fc.rootfs, IncludeDir: fc.includeDir, Hostname: fc.hostname, Port: fc.port,
		PortMarker: fc.portMarker, Cgroups: fc.cgroup.dirs, BlockDev: fc.blk, ProcTmpfs: opts.procTmpfs,
		PlainIncludeDir: opts.plainIncludeDir, SharedIncludeDir: opts.sharedIncludeDir}
	sp.CapBnd, sp.CapLast = fakeCapBnd(t, opts.caps)
	spec, err := json.Marshal(sp)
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
	fc.nsPID, fc.nsIPC = fc.nsLink(t, "pid"), fc.nsLink(t, "ipc")
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", fc.pid))
	if err != nil {
		t.Fatal(err)
	}
	fc.cgroupLines = strings.Split(strings.TrimSpace(string(b)), "\n")
	if fc.capBnd, err = statusCapBnd(fc.pid); err != nil {
		t.Fatal(err)
	}
	return fc
}

// installProbe copies the test binary to path: the shadow probe, when its
// root holds capProbeMarker.
func installProbe(t *testing.T, path string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(errors.Join(err, dst.Close()))
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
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

// ---- D-13's parts of a real container (WI 5.3) ----

// fakeDev mounts the fake's /dev: a tmpfs without nodev, as runc's, so a
// device node on it opens unless the cgroup's device rules deny it. It
// holds null (for Docker's /proc/kcore mask) and, when blk is set,
// nexus-blk, a block node of a host block device.
func fakeDev(dev, blk string) error {
	if err := unix.Mount("tmpfs", dev, "tmpfs", unix.MS_NOSUID, "mode=0755,size=64k"); err != nil {
		return fmt.Errorf("mounting a tmpfs: %w", err)
	}
	null := filepath.Join(dev, "null")
	if err := unix.Mknod(null, unix.S_IFCHR|0o666, int(unix.Mkdev(1, 3))); err != nil {
		return fmt.Errorf("mknod null: %w", err)
	}
	if err := os.Chmod(null, 0o666); err != nil {
		return err
	}
	if blk == "" {
		return nil
	}
	var major, minor uint32
	if _, err := fmt.Sscanf(blk, "%d:%d", &major, &minor); err != nil {
		return fmt.Errorf("block device %q: %w", blk, err)
	}
	if err := unix.Mknod(filepath.Join(dev, "nexus-blk"), unix.S_IFBLK|0o600, int(unix.Mkdev(major, minor))); err != nil {
		return fmt.Errorf("mknod nexus-blk: %w", err)
	}
	return nil
}

// dockerProcMasks applies Docker's default masks as runc does: /dev/null
// bound over /proc/kcore, and read-only binds of /proc/sys and
// /proc/sysrq-trigger.
func dockerProcMasks() error {
	if err := unix.Mount("/dev/null", "/proc/kcore", "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("masking /proc/kcore: %w", err)
	}
	for _, p := range []string{"/proc/sys", "/proc/sysrq-trigger"} {
		if err := unix.Mount(p, p, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
			return fmt.Errorf("binding %s: %w", p, err)
		}
		if err := unix.Mount(p, p, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV|
			unix.MS_NOEXEC, ""); err != nil {
			return fmt.Errorf("making %s read-only: %w", p, err)
		}
	}
	return nil
}

// narrowInitAndExec narrows the init's bounding set to spec.CapBnd. A
// bounding set is per thread, so it drops the capabilities on a locked
// thread and execs the test binary again from it: the new image, every
// thread of it, has that thread's set, and as uid 0 its permitted and
// effective sets equal it (A-5). It returns only on failure.
func narrowInitAndExec(spec fakeContainerSpec, q int) error {
	runtime.LockOSThread()
	for c := 0; c <= spec.CapLast; c++ {
		if spec.CapBnd&(1<<uint(c)) != 0 {
			continue
		}
		if err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(c), 0, 0, 0); err != nil {
			return fmt.Errorf("dropping capability %d: %w", c, err)
		}
	}
	env := append(os.Environ(), fakeInitServeEnv+"="+strconv.Itoa(q))
	return syscall.Exec("/proc/self/exe", os.Args, env)
}

// fakeCapBnd is the bounding set the init narrows to for caps (0 keeps the
// full root set: "" and extra-caps), and the host's last capability.
func fakeCapBnd(t *testing.T, caps string) (uint64, int) {
	t.Helper()
	last, err := capLastCap()
	if err != nil {
		t.Fatal(err)
	}
	switch caps {
	case "", "extra-caps":
		return 0, last
	case "docker-default":
		// Real-shape source: the official image's master (WI 1.4).
		v, err := strconv.ParseUint(loadSpike(spikeDir(t)).v("proc-master.txt", "cap_bnd"), 16, 64)
		if err != nil {
			t.Fatalf("proc-master.txt cap_bnd: %v", err)
		}
		return v, last
	case "narrow":
		own, err := statusCapBnd(os.Getpid())
		if err != nil {
			t.Fatal(err)
		}
		return own &^ (1<<unix.CAP_FOWNER | 1<<unix.CAP_NET_BIND_SERVICE), last
	}
	t.Fatalf("unknown capability option %q", caps)
	return 0, 0
}

// firstBlockDev is "<major>:<minor>" of the first entry of the host's
// /sys/class/block, or "" when there is none.
func firstBlockDev(t *testing.T) string {
	t.Helper()
	ents, err := os.ReadDir("/sys/class/block")
	if err != nil || len(ents) == 0 {
		return ""
	}
	b, err := os.ReadFile(filepath.Join("/sys/class/block", ents[0].Name(), "dev"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// fakeCgroup is the fake container's own cgroup: nexus-fake-<random> under
// each of the test process's cgroup directories (one on cgroup v2, one per
// mounted hierarchy on v1), as containerCgroups selects them.
type fakeCgroup struct {
	dirs    []string // The fake's directories, on the host
	parents []string // The test's own, each dirs[i]'s parent
	lines   []string // The test's own cgroup lines, in the same order
}

// makeFakeCgroup makes the fake's cgroup, with block devices denied there
// when deviceDeny is set. t.Cleanup moves any process left in it out to
// the parent and removes it.
func makeFakeCgroup(t *testing.T, deviceDeny bool) *fakeCgroup {
	t.Helper()
	lines, files, err := containerCgroups(os.Getpid())
	if err != nil {
		t.Fatalf("the test process's own cgroup: %v", err)
	}
	name := "nexus-fake-" + randHex(t, 4)
	cg := &fakeCgroup{lines: lines}
	for _, f := range files {
		parent := f.Name()
		_ = f.Close() // a read-only directory handle
		d := filepath.Join(parent, name)
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatalf("making the fake's cgroup: %v", err)
		}
		cg.dirs, cg.parents = append(cg.dirs, d), append(cg.parents, parent)
		if !isCgroup2(d) {
			// A v1 cpuset cgroup takes no process until it has CPUs and
			// memory nodes; the parent's are the fake's.
			for _, k := range []string{"cpuset.cpus", "cpuset.mems"} {
				if v, err := os.ReadFile(filepath.Join(d, k)); err == nil && strings.TrimSpace(string(v)) == "" {
					pv, err := os.ReadFile(filepath.Join(parent, k))
					if err == nil {
						err = os.WriteFile(filepath.Join(d, k), pv, 0)
					}
					if err != nil {
						t.Fatalf("%s of the fake's cgroup: %v", k, err)
					}
				}
			}
		}
	}
	t.Cleanup(func() { cg.remove(t) })
	if deviceDeny {
		denied := false
		for i, d := range cg.dirs {
			switch {
			case isCgroup2(d):
				attachDeviceDeny(t, d)
				denied = true
			case slices.Contains(strings.Split(strings.SplitN(lines[i], ":", 3)[1], ","), "devices"):
				if err := os.WriteFile(filepath.Join(d, "devices.deny"), []byte("b *:* rwm"), 0); err != nil {
					t.Fatalf("devices.deny: %v", err)
				}
				denied = true
			}
		}
		if !denied {
			t.Fatalf("no cgroup v2 or v1 devices hierarchy among %q to deny block devices in", lines)
		}
	}
	return cg
}

// remove moves the processes left in the fake's cgroup to the parent and
// removes it, retrying while the kernel still counts an exiting task.
func (cg *fakeCgroup) remove(t *testing.T) {
	for i, d := range cg.dirs {
		for _, pid := range cgroupProcsOf(d) {
			if err := os.WriteFile(filepath.Join(cg.parents[i], "cgroup.procs"), []byte(strconv.Itoa(pid)), 0); err != nil &&
				!errors.Is(err, syscall.ESRCH) {
				t.Errorf("moving %d out of the fake's cgroup %s: %v", pid, d, err)
			}
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			err := unix.Rmdir(d)
			if err == nil || errors.Is(err, unix.ENOENT) {
				break
			}
			if !errors.Is(err, unix.EBUSY) || time.Now().After(deadline) {
				t.Errorf("removing the fake's cgroup %s: %v", d, err)
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// cgroupProcsOf is the PIDs in dir's cgroup.procs.
func cgroupProcsOf(dir string) []int {
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	if err != nil {
		return nil
	}
	var out []int
	for _, f := range strings.Fields(string(b)) {
		if n, err := strconv.Atoi(f); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// isCgroup2 reports whether dir is on a cgroup v2 mount.
func isCgroup2(dir string) bool {
	var sfs unix.Statfs_t
	return unix.Statfs(dir, &sfs) == nil && sfs.Type == unix.CGROUP2_SUPER_MAGIC
}

// bpfInsn is one eBPF instruction (linux/bpf.h struct bpf_insn): opcode,
// dst_reg in the low nibble and src_reg in the high one, offset, immediate.
type bpfInsn struct {
	code uint8
	regs uint8
	off  int16
	imm  int32
}

// deviceDenyProg is a BPF_PROG_TYPE_CGROUP_DEVICE program that returns 0
// (deny) for a block device and 1 for anything else. Its context is
// struct bpf_cgroup_dev_ctx, whose first word is access_type, with the
// device type (BPF_DEVCG_DEV_BLOCK) in its low 16 bits (linux/bpf.h).
var deviceDenyProg = []bpfInsn{
	{code: unix.BPF_LDX | unix.BPF_MEM | unix.BPF_W, regs: 1<<4 | 2},                                 // r2 = *(u32 *)(r1 + 0)
	{code: unix.BPF_ALU64 | unix.BPF_AND | unix.BPF_K, regs: 2, imm: 0xffff},                         // r2 &= 0xffff
	{code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, regs: 2, off: 2, imm: unix.BPF_DEVCG_DEV_BLOCK}, // block: deny
	{code: unix.BPF_ALU64 | unix.BPF_MOV | unix.BPF_K, regs: 0, imm: 1},                              // r0 = 1
	{code: unix.BPF_JMP | unix.BPF_EXIT},                                                             // allow
	{code: unix.BPF_ALU64 | unix.BPF_MOV | unix.BPF_K, regs: 0, imm: 0},                              // r0 = 0
	{code: unix.BPF_JMP | unix.BPF_EXIT},                                                             // deny
}

// attachDeviceDeny loads deviceDenyProg with the raw bpf(2) syscall and
// attaches it to the cgroup v2 directory dir with BPF_F_ALLOW_MULTI. The
// cgroup holds the program until it is removed.
func attachDeviceDeny(t *testing.T, dir string) {
	t.Helper()
	license := []byte("GPL\x00")
	// The BPF_PROG_LOAD member of union bpf_attr, up to
	// expected_attach_type (linux/bpf.h).
	load := struct {
		progType, insnCnt  uint32
		insns, license     uint64
		logLevel, logSize  uint32
		logBuf             uint64
		kernVersion, flags uint32
		name               [16]byte
		ifindex, attach    uint32
	}{progType: unix.BPF_PROG_TYPE_CGROUP_DEVICE, insnCnt: uint32(len(deviceDenyProg)),
		insns: uint64(uintptr(unsafe.Pointer(&deviceDenyProg[0]))), license: uint64(uintptr(unsafe.Pointer(&license[0]))),
		attach: unix.BPF_CGROUP_DEVICE}
	copy(load.name[:], "nexus_blk_deny")
	prog, _, errno := unix.Syscall(unix.SYS_BPF, unix.BPF_PROG_LOAD, uintptr(unsafe.Pointer(&load)), unsafe.Sizeof(load))
	runtime.KeepAlive(license)
	if errno != 0 {
		t.Fatalf("BPF_PROG_LOAD of the device program: %v", errno)
	}
	defer unix.Close(int(prog))
	cg, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(cg)
	// The BPF_PROG_ATTACH member: target_fd, attach_bpf_fd, attach_type,
	// attach_flags.
	attach := struct{ target, prog, typ, flags uint32 }{uint32(cg), uint32(prog), unix.BPF_CGROUP_DEVICE,
		unix.BPF_F_ALLOW_MULTI}
	if _, _, errno := unix.Syscall(unix.SYS_BPF, unix.BPF_PROG_ATTACH, uintptr(unsafe.Pointer(&attach)),
		unsafe.Sizeof(attach)); errno != 0 {
		t.Fatalf("BPF_PROG_ATTACH to %s: %v", dir, errno)
	}
}

// deviceProgCount is the number of BPF_CGROUP_DEVICE programs attached to
// dir itself (BPF_PROG_QUERY with no ID buffer returns the count).
func deviceProgCount(t *testing.T, dir string) int {
	t.Helper()
	cg, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(cg)
	// The BPF_PROG_QUERY member: target_fd, attach_type, query_flags,
	// attach_flags, prog_ids, prog_cnt.
	q := struct {
		target, typ, queryFlags, attachFlags uint32
		progIDs                              uint64
		progCnt, _                           uint32
	}{target: uint32(cg), typ: unix.BPF_CGROUP_DEVICE}
	if _, _, errno := unix.Syscall(unix.SYS_BPF, unix.BPF_PROG_QUERY, uintptr(unsafe.Pointer(&q)),
		unsafe.Sizeof(q)); errno != 0 {
		t.Fatalf("BPF_PROG_QUERY on %s: %v", dir, errno)
	}
	return int(q.progCnt)
}

// capNames names the capabilities by bit, from golang.org/x/sys/unix.
var capNames = map[int]string{
	unix.CAP_CHOWN: "CAP_CHOWN", unix.CAP_DAC_OVERRIDE: "CAP_DAC_OVERRIDE",
	unix.CAP_DAC_READ_SEARCH: "CAP_DAC_READ_SEARCH", unix.CAP_FOWNER: "CAP_FOWNER", unix.CAP_FSETID: "CAP_FSETID",
	unix.CAP_KILL: "CAP_KILL", unix.CAP_SETGID: "CAP_SETGID", unix.CAP_SETUID: "CAP_SETUID",
	unix.CAP_SETPCAP: "CAP_SETPCAP", unix.CAP_LINUX_IMMUTABLE: "CAP_LINUX_IMMUTABLE",
	unix.CAP_NET_BIND_SERVICE: "CAP_NET_BIND_SERVICE", unix.CAP_NET_BROADCAST: "CAP_NET_BROADCAST",
	unix.CAP_NET_ADMIN: "CAP_NET_ADMIN", unix.CAP_NET_RAW: "CAP_NET_RAW", unix.CAP_IPC_LOCK: "CAP_IPC_LOCK",
	unix.CAP_IPC_OWNER: "CAP_IPC_OWNER", unix.CAP_SYS_MODULE: "CAP_SYS_MODULE", unix.CAP_SYS_RAWIO: "CAP_SYS_RAWIO",
	unix.CAP_SYS_CHROOT: "CAP_SYS_CHROOT", unix.CAP_SYS_PTRACE: "CAP_SYS_PTRACE", unix.CAP_SYS_PACCT: "CAP_SYS_PACCT",
	unix.CAP_SYS_ADMIN: "CAP_SYS_ADMIN", unix.CAP_SYS_BOOT: "CAP_SYS_BOOT", unix.CAP_SYS_NICE: "CAP_SYS_NICE",
	unix.CAP_SYS_RESOURCE: "CAP_SYS_RESOURCE", unix.CAP_SYS_TIME: "CAP_SYS_TIME",
	unix.CAP_SYS_TTY_CONFIG: "CAP_SYS_TTY_CONFIG", unix.CAP_MKNOD: "CAP_MKNOD", unix.CAP_LEASE: "CAP_LEASE",
	unix.CAP_AUDIT_WRITE: "CAP_AUDIT_WRITE", unix.CAP_AUDIT_CONTROL: "CAP_AUDIT_CONTROL", unix.CAP_SETFCAP: "CAP_SETFCAP",
	unix.CAP_MAC_OVERRIDE: "CAP_MAC_OVERRIDE", unix.CAP_MAC_ADMIN: "CAP_MAC_ADMIN", unix.CAP_SYSLOG: "CAP_SYSLOG",
	unix.CAP_WAKE_ALARM: "CAP_WAKE_ALARM", unix.CAP_BLOCK_SUSPEND: "CAP_BLOCK_SUSPEND",
	unix.CAP_AUDIT_READ: "CAP_AUDIT_READ", unix.CAP_PERFMON: "CAP_PERFMON", unix.CAP_BPF: "CAP_BPF",
	unix.CAP_CHECKPOINT_RESTORE: "CAP_CHECKPOINT_RESTORE",
}

// capList names the capabilities of set.
func capList(set uint64) string {
	var names []string
	for c := 0; c < 64; c++ {
		if set&(1<<uint(c)) == 0 {
			continue
		}
		n := capNames[c]
		if n == "" {
			n = "cap " + strconv.Itoa(c)
		}
		names = append(names, n)
	}
	return strings.Join(names, ", ")
}

// rawFds lists the calling process's open descriptors with raw calls, so
// that the listing itself opens nothing that stays (an os.Open would start
// the netpoller's descriptors) and its own directory descriptor is left
// out.
func rawFds() ([]int, error) {
	dfd, err := unix.Open("/proc/self/fd", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dfd)
	var fds []int
	buf := make([]byte, 8192)
	for {
		n, err := unix.Getdents(dfd, buf)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			break
		}
		_, _, names := unix.ParseDirent(buf[:n], -1, nil)
		for _, name := range names {
			if fd, err := strconv.Atoi(name); err == nil && fd != dfd {
				fds = append(fds, fd)
			}
		}
	}
	sort.Ints(fds)
	return fds, nil
}

// inheritedFds are the descriptors the process was started with: those
// without FD_CLOEXEC. The Go runtime of the test binary opens its own
// before main, every one close-on-exec (its cgroup CPU limit file, the
// netpoller's epoll and eventfd), which no image's nginx has; a descriptor
// that crossed the exec cannot be close-on-exec.
func inheritedFds() ([]int, error) {
	fds, err := rawFds()
	if err != nil {
		return nil, err
	}
	var out []int
	for _, fd := range fds {
		if fl, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err == nil && fl&unix.FD_CLOEXEC == 0 {
			out = append(out, fd)
		}
	}
	return out, nil
}

// rawReadFile reads a small file with raw calls (see rawFds).
func rawReadFile(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	var out []byte
	buf := make([]byte, 4096)
	for {
		n, err := unix.Read(fd, buf)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return out, nil
		}
		out = append(out, buf[:n]...)
	}
}

// errName is "ok" for nil, else the errno's name (EPERM), else the text.
func errName(err error) string {
	if err == nil {
		return "ok"
	}
	var en unix.Errno
	if errors.As(err, &en) {
		if n := unix.ErrnoName(en); n != "" {
			return n
		}
	}
	return err.Error()
}

// probeConfinement is the shadow probe's view of its own confinement, one
// key=value line per check (TC-120). It writes to no file that exists:
// every open is closed at once, nothing is read from a device and nothing
// is written.
func probeConfinement() []string {
	var out []string
	add := func(k, v string) { out = append(out, k+"="+v) }
	add("pid", strconv.Itoa(unix.Getpid()))
	for _, ns := range []string{"pid", "ipc"} {
		l, err := os.Readlink("/proc/self/ns/" + ns)
		if err != nil {
			l = errName(err)
		}
		add("ns_"+ns, l)
	}
	_, err := os.Readlink("/proc/self")
	add("proc_self", errName(err))
	q, err := os.ReadFile("/.nexus-msgq")
	if err == nil {
		var id int
		if id, err = strconv.Atoi(strings.TrimSpace(string(q))); err == nil {
			_, err = msgStat(id)
		}
	}
	add("msgctl", errName(err))
	var pids []int
	if ents, err := os.ReadDir("/proc"); err == nil {
		for _, e := range ents {
			if n, err := strconv.Atoi(e.Name()); err == nil {
				pids = append(pids, n)
			}
		}
	}
	sort.Ints(pids)
	add("proc_pids", strings.Trim(strings.ReplaceAll(fmt.Sprint(pids), " ", ","), "[]"))
	fd, err := unix.Open("/proc/sys/kernel/core_pattern", unix.O_WRONLY|unix.O_CLOEXEC, 0)
	if err == nil {
		_ = unix.Close(fd)
	}
	add("core_pattern_wronly", errName(err))
	var st unix.Stat_t
	switch err := unix.Stat("/proc/kcore", &st); {
	case err != nil:
		add("kcore", errName(err))
	case st.Mode&unix.S_IFMT == unix.S_IFCHR:
		add("kcore", fmt.Sprintf("%d:%d", unix.Major(st.Rdev), unix.Minor(st.Rdev)))
	default:
		add("kcore", "notchar")
	}
	cg, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		add("cgroup", errName(err))
	} else {
		add("cgroup", strings.Join(strings.Split(strings.TrimSpace(string(cg)), "\n"), ";"))
	}
	fd, err = unix.Open("/dev/nexus-blk", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err == nil {
		_ = unix.Close(fd)
	}
	add("blk_open", errName(err))
	status, _ := os.ReadFile("/proc/self/status")
	for _, f := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb", "NoNewPrivs", "Seccomp"} {
		add(f, statusField(string(status), f))
	}
	_, err = unix.KeyctlInt(unix.KEYCTL_GET_KEYRING_ID, unix.KEY_SPEC_USER_KEYRING, 0, 0, 0)
	add("keyctl", errName(err))
	add("unshare_userns", errName(unix.Unshare(unix.CLONE_NEWUSER)))
	var clone3 error
	if _, _, e := unix.Syscall(unix.SYS_CLONE3, 0, 0, 0); e != 0 { // size 0: EINVAL, never a clone
		clone3 = e
	}
	add("clone3", errName(clone3))
	fd, err = unix.Open("/var/log/nginx/error.log", unix.O_WRONLY|unix.O_APPEND|unix.O_CLOEXEC, 0)
	if err == nil {
		_ = unix.Close(fd)
	}
	add("errorlog", errName(err))
	return out
}

// parseProbe reads the probe's key=value lines, and its "fds:" line as
// key "fds", from a shadow test's output.
func parseProbe(output string) map[string]string {
	kv := map[string]string{}
	for _, l := range strings.Split(output, "\n") {
		if v, ok := strings.CutPrefix(l, "fds: "); ok {
			kv["fds"] = v
			continue
		}
		if k, v, ok := strings.Cut(l, "="); ok {
			kv[k] = v
		}
	}
	return kv
}

// checkConfinement names each of WI 5.3's properties P1 to P9 that the
// probe's lines kv fail for fc, with the value read.
func checkConfinement(kv map[string]string, fc *fakeContainer) []string {
	var p []string
	bad := func(prop, format string, args ...any) { p = append(p, prop+": "+fmt.Sprintf(format, args...)) }
	if kv["ns_pid"] != fc.nsPID || kv["proc_self"] != "ok" {
		bad("P1 PID namespace", "ns_pid %s (the fake's %s), proc_self %s", kv["ns_pid"], fc.nsPID, kv["proc_self"])
	}
	if kv["ns_ipc"] != fc.nsIPC || kv["msgctl"] != "ok" {
		bad("P2 IPC namespace", "ns_ipc %s (the fake's %s), msgctl %s", kv["ns_ipc"], fc.nsIPC, kv["msgctl"])
	}
	if want := "1," + kv["pid"]; kv["proc_pids"] != want {
		bad("P3 the container's /proc", "proc_pids %q, want %q (the init and the probe's own pid %s)", kv["proc_pids"],
			want, kv["pid"])
	}
	if kv["core_pattern_wronly"] != "EROFS" || kv["kcore"] != "1:3" {
		bad("P4 Docker's masks", "core_pattern_wronly %s (want EROFS), kcore %s (want 1:3)", kv["core_pattern_wronly"],
			kv["kcore"])
	}
	if want := strings.Join(fc.cgroupLines, ";"); kv["cgroup"] != want {
		bad("P5 cgroup", "cgroup %q, want the fake's %q", kv["cgroup"], want)
	}
	if fc.opts.deviceDeny && kv["blk_open"] != "EPERM" {
		bad("P6 device rules", "blk_open %s, want EPERM", kv["blk_open"])
	}
	caps := map[string]uint64{}
	for _, f := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
		v, err := strconv.ParseUint(kv[f], 16, 64)
		if err != nil {
			bad("P7 capabilities", "%s %q: %v", f, kv[f], err)
			continue
		}
		caps[f] = v
	}
	for _, f := range []string{"CapBnd", "CapPrm", "CapEff"} {
		if v, ok := caps[f]; ok && v != fc.capBnd {
			bad("P7 capabilities", "%s %016x, want the init's CapBnd %016x: extra [%s], missing [%s]", f, v, fc.capBnd,
				capList(v&^fc.capBnd), capList(fc.capBnd&^v))
		}
	}
	for _, f := range []string{"CapInh", "CapAmb"} {
		if v, ok := caps[f]; ok && v != 0 {
			bad("P7 capabilities", "%s %016x, want 0", f, v)
		}
	}
	if kv["NoNewPrivs"] != "1" || kv["Seccomp"] != "2" || kv["keyctl"] != "EPERM" || kv["unshare_userns"] != "EPERM" ||
		kv["clone3"] != "ENOSYS" {
		bad("P8 no_new_privs and seccomp", "NoNewPrivs %s, Seccomp %s, keyctl %s, unshare_userns %s, clone3 %s; want 1, "+
			"2, EPERM, EPERM, ENOSYS", kv["NoNewPrivs"], kv["Seccomp"], kv["keyctl"], kv["unshare_userns"], kv["clone3"])
	}
	if kv["errorlog"] != "ok" {
		bad("P9 the error log", "errorlog %s, want ok", kv["errorlog"])
	}
	return p
}

// props are the property names ("P1", "P5", …) that checkConfinement's
// violations name.
func props(violations []string) []string {
	var out []string
	for _, v := range violations {
		if k, _, ok := strings.Cut(v, " "); ok && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// members are the host PIDs of the live processes in fc's PID namespace.
func (fc *fakeContainer) members() []int {
	var out []int
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if l, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/pid", pid)); err == nil && l == fc.nsPID {
			out = append(out, pid)
		}
	}
	return out
}

// cgroupProcs are the PIDs in the fake's cgroup, every hierarchy.
func (fc *fakeContainer) cgroupProcs() []int {
	var out []int
	for _, d := range fc.cgroup.dirs {
		for _, pid := range cgroupProcsOf(d) {
			if !slices.Contains(out, pid) {
				out = append(out, pid)
			}
		}
	}
	sort.Ints(out)
	return out
}

// onlyInit reports what, besides the init, is left in fc's PID namespace
// or cgroup.
func (fc *fakeContainer) onlyInit() []string {
	// A process killed just before still leaves its namespaces and cgroup
	// on its way out: the check is given up to a second to hold.
	deadline := time.Now().Add(time.Second)
	for {
		var p []string
		if m := fc.members(); !slices.Equal(m, []int{fc.pid}) {
			p = append(p, fmt.Sprintf("the fake's PID namespace holds %v, want only its init %d", m, fc.pid))
		}
		if c := fc.cgroupProcs(); !slices.Equal(c, []int{fc.pid}) {
			p = append(p, fmt.Sprintf("the fake's cgroup holds %v, want only its init %d", c, fc.pid))
		}
		if len(p) == 0 || time.Now().After(deadline) {
			return p
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// hostMountinfoHash is the SHA-256 of the test process's mount table.
func hostMountinfoHash(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// rootfsState is every entry under the fake's rootfs on the host, except
// /proc and fakenginx's own records (its call log and block count, the
// test's instrument): path, mode, size and SHA-256.
func (fc *fakeContainer) rootfsState(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(fc.rootfs, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(fc.rootfs, path)
		if rel == "proc" && d.IsDir() {
			return filepath.SkipDir
		}
		if strings.HasPrefix(rel, "usr/sbin/nginx.json.") {
			return nil
		}
		fi, err := os.Lstat(path)
		if err != nil {
			return err
		}
		v := fmt.Sprintf("%v %d", fi.Mode(), fi.Size())
		if fi.Mode().IsRegular() {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			s := sha256.Sum256(b)
			v += " " + hex.EncodeToString(s[:])
		}
		out[rel] = v
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// ---- The docker shadow's child as the test binary (WI 5.3) ----

// shadowStandIn is a symlink to the test binary, for shadowExe, whose
// sidecar <path>.mode names what it does as the docker shadow's child:
// "standin" (TC-129's stand-in), "control:<name>" (TC-120's control
// harness) or "drop-sysadmin:<nexusd>" (TC-ERR38's wrapper).
func shadowStandIn(t *testing.T, mode string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "nexusd")
	if err := os.Symlink(exe, p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p+".mode", []byte(mode), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// standInRan lists the stage directories in which the stand-in at exe ran.
func standInRan(exe string) []string {
	b, err := os.ReadFile(exe + ".ran")
	if err != nil {
		return nil
	}
	return strings.Fields(string(b))
}

// useShadowExe points the shadow testers at exe for the test's duration.
func useShadowExe(t *testing.T, exe string) {
	t.Helper()
	old := shadowExe
	shadowExe = exe
	t.Cleanup(func() { shadowExe = old })
}

// shadowChildStandIn is the test binary run as `nexusd nginx-op shadow-test
// --dir D` (TestMain). It lists the descriptors it was started with before
// anything else, then
// does what argv0's sidecar names: an unnamed one is the stand-in, which
// runs nothing.
func shadowChildStandIn(argv0, dir string) int {
	fds, ferr := inheritedFds()
	mode := "standin"
	if b, err := rawReadFile(argv0 + ".mode"); err == nil {
		mode = strings.TrimSpace(string(b))
	}
	switch {
	case mode == "standin":
		return captureStandIn(argv0, dir, fds, ferr)
	case strings.HasPrefix(mode, "control:"):
		return confineControl(strings.TrimPrefix(mode, "control:"), dir)
	case strings.HasPrefix(mode, "drop-sysadmin:"):
		// TC-ERR38: the real child, with CAP_SYS_ADMIN out of its bounding
		// set, so that its permitted set lacks it after the exec.
		exe := strings.TrimPrefix(mode, "drop-sysadmin:")
		runtime.LockOSThread()
		if err := unix.Prctl(unix.PR_CAPBSET_DROP, unix.CAP_SYS_ADMIN, 0, 0, 0); err != nil {
			fmt.Fprintf(os.Stderr, "drop-sysadmin: %v\n", err)
			return 2
		}
		err := syscall.Exec(exe, []string{exe, HelperCommand, "shadow-test", "--dir", dir}, os.Environ())
		fmt.Fprintf(os.Stderr, "drop-sysadmin: exec %s: %v\n", exe, err)
		return 2
	}
	fmt.Fprintf(os.Stderr, "the test binary as the shadow child: unknown mode %q\n", mode)
	return 2
}

// captureStandIn is TC-129's stand-in: it copies D/shadow.json to
// D/captured-shadow.json, records each descriptor from 3 upward (fifo,
// nsfs or dir) and its death signal in D/captured-fds.txt, notes D in
// <argv0>.ran, writes "error captured" on fd 3 and exits 1.
func captureStandIn(argv0, dir string, fds []int, ferr error) int {
	var b strings.Builder
	if ferr != nil {
		fmt.Fprintf(&b, "error %v\n", ferr)
	}
	for _, fd := range fds {
		if fd >= 3 {
			fmt.Fprintf(&b, "%d %s\n", fd, fdKind(fd))
		}
	}
	var sig int32
	if err := unix.Prctl(unix.PR_GET_PDEATHSIG, uintptr(unsafe.Pointer(&sig)), 0, 0, 0); err != nil {
		fmt.Fprintf(&b, "pdeathsig error %v\n", err)
	} else {
		fmt.Fprintf(&b, "pdeathsig %d\n", sig)
	}
	errs := []error{os.WriteFile(filepath.Join(dir, "captured-fds.txt"), []byte(b.String()), 0o600)}
	if in, err := os.ReadFile(filepath.Join(dir, shadowInputFile)); err == nil {
		errs = append(errs, os.WriteFile(filepath.Join(dir, "captured-shadow.json"), in, 0o600))
	} else {
		errs = append(errs, err)
	}
	f, err := os.OpenFile(argv0+".ran", os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err == nil {
		_, err = fmt.Fprintln(f, dir)
		err = errors.Join(err, f.Close())
	}
	errs = append(errs, err)
	if err := errors.Join(errs...); err != nil {
		fmt.Fprintf(os.Stderr, "stand-in: %v\n", err)
	}
	_, _ = unix.Write(shadowStatusFd, []byte(shadowError+" captured\n")) // the helper reads it; nothing else to do
	return 1
}

// fdKind is "fifo", "nsfs" or "dir" for fd, else its mode.
func fdKind(fd int) string {
	var sfs unix.Statfs_t
	if unix.Fstatfs(fd, &sfs) == nil && sfs.Type == unix.NSFS_MAGIC {
		return "nsfs"
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return errName(err)
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFIFO:
		return "fifo"
	case unix.S_IFDIR:
		return "dir"
	}
	l, _ := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
	return fmt.Sprintf("mode %o (%s)", st.Mode, l)
}

// confineControl is TC-120's control harness, as the docker shadow's
// child: shadowChild's start, then confineSequence with the control's one
// step changed. Test code only: no production seam.
func confineControl(name, dir string) int {
	var st unix.Stat_t
	if err := unix.Fstat(shadowStatusFd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFIFO {
		fmt.Fprintln(os.Stderr, "control: fd 3 is not the status pipe")
		return 2
	}
	syscall.CloseOnExec(shadowStatusFd)
	status := os.NewFile(shadowStatusFd, "shadow-status")
	code, err := confineSequence(name, dir, status)
	if err == nil || errors.Is(err, errShadowStopped) {
		return code
	}
	var reported statusReported
	if !errors.As(err, &reported) {
		_, _ = io.WriteString(status, shadowError+" "+strings.ReplaceAll(err.Error(), "\n", " ")+"\n")
	}
	return 1
}

// confineSequence is shadowExecNginxDocker's sequence (Data Flow 6 step 4),
// composed of the shipped steps, with exactly one changed:
//   - exec-no-fork: the D-12-era posture, syscall.Exec of nginx on the
//     joined thread instead of the fork, so it stays outside the PID
//     namespace. D-12 made no PID join, and the probe, a Go program,
//     cannot start a thread while its pid_for_children is not its own PID
//     namespace (the kernel refuses CLONE_THREAD, A-44), so this control
//     also sets the thread's pid_for_children back to its own namespace
//     before the exec; it stays a host-namespace process either way;
//   - no-cgroup: no enterCgroups;
//   - no-narrow: no narrowCredentials, only a bare PR_SET_NO_NEW_PRIVS, so
//     the filter still loads;
//   - no-filter: no installShadowFilter;
//   - fd-leak: no fd hygiene, and a fork with Files 0 to 3 (TC-117);
//   - no-term-guard: no installTermGuard (TC-134).
func confineSequence(name, dir string, status io.Writer) (int, error) {
	if name != "no-term-guard" {
		installTermGuard()
	}
	runtime.LockOSThread()
	in, err := readShadowInput(dir)
	if err != nil {
		return 1, err
	}
	if in.Docker == nil {
		return 1, errors.New("control: shadow.json has no docker member")
	}
	d := *in.Docker
	ownPID, err := unix.Open("/proc/thread-self/ns/pid", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return 1, err
	}
	defer unix.Close(ownPID)
	ctrProcDev, err := dockerShadowCopy(dir, in)
	if err != nil {
		return 1, err
	}
	if name == "exec-no-fork" {
		if err := unix.Setns(ownPID, unix.CLONE_NEWPID); err != nil {
			return 1, fmt.Errorf("exec-no-fork: reverting the PID join: %w", err)
		}
	}
	if name != "no-cgroup" {
		dirs := make([]int, len(d.Cgroups))
		for i := range dirs {
			dirs[i] = shadowCgroupFd + i
		}
		if err := enterCgroups(dirs, d.Cgroups); err != nil {
			return 1, fmt.Errorf("entering the container's cgroup: %w", err)
		}
	}
	if name != "fd-leak" {
		if err := fdHygiene(); err != nil {
			return 1, err
		}
	}
	if err := dropSetupProc(ctrProcDev); err != nil {
		return 1, err
	}
	if name == "no-narrow" {
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			return 1, err
		}
	} else if err := narrowCredentials(d.CapBnd, d.CapLast); err != nil {
		return 1, err
	}
	if name != "no-filter" {
		if err := installShadowFilter(); err != nil {
			return 1, err
		}
	}
	argv := []string{in.Nginx, "-t"}
	switch name {
	case "exec-no-fork":
		if _, err := io.WriteString(status, shadowExec+"\n"); err != nil {
			return 1, err
		}
		err := syscall.Exec(in.Nginx, argv, nginxEnv())
		return 1, fmt.Errorf("exec %s: %v", in.Nginx, err)
	case "fd-leak":
		pid, err := syscall.ForkExec(in.Nginx, argv, &syscall.ProcAttr{Dir: "/", Env: nginxEnv(),
			Files: []uintptr{0, 1, 2, shadowStatusFd}})
		if err != nil {
			return 1, err
		}
		_, werr := io.WriteString(status, shadowExec+"\n")
		var ws syscall.WaitStatus
		err = ignoringEINTR(func() error {
			_, err := syscall.Wait4(pid, &ws, 0, nil)
			return err
		})
		if err = errors.Join(werr, err); err != nil {
			return 1, err
		}
		return ws.ExitStatus(), nil
	}
	return runNginxChild(in.Nginx, status)
}

// joinSleepEnv makes a re-exec of the test binary TC-ERR42's control
// process: it joins the fake at fds 3 to 7 on its main thread, as the
// D-12-era posture did, so it is in the fake's mount namespace but the
// host's PID namespace, and sleeps.
const joinSleepEnv = "NEXUS_JOIN_SLEEP"

func joinSleepMain() int {
	runtime.LockOSThread()
	if err := joinContainer(nsFiles{mnt: 3, net: 4, uts: 5, ipc: 6, pid: 7}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println("joined")
	time.Sleep(300 * time.Second)
	return 0
}

// nginx-docker-runtime TC-120: The fake container's D-13 options, and checkConfinement reports
// every posture that D-13 rules out (negative controls)
// Owner WI 5.3. Type: integration (T0-root). Requirements: CON-6, FR-11, OQ-3 (revised), A-5, A-32, A-40, A-45, A-47 (D-13; review F27).
func TestFakeContainerConfinementControls(t *testing.T) {
	requireShadowRoot(t)
	r := newDShadowRig(t, fakeOptions{caps: "docker-default", deviceDeny: true, probe: true})
	fc := r.fc

	// Step 1: fake fidelity, from the host.
	cgName := filepath.Base(fc.cgroup.dirs[0])
	for _, l := range fc.cgroupLines {
		if !strings.Contains(l, cgName) {
			t.Errorf("the init's cgroup line %q does not name %s", l, cgName)
		}
	}
	for i, d := range fc.cgroup.dirs {
		switch {
		case isCgroup2(d):
			if n := deviceProgCount(t, d); n != 1 {
				t.Errorf("BPF_PROG_QUERY on %s lists %d BPF_CGROUP_DEVICE programs, want 1", d, n)
			}
		case strings.Contains(fc.cgroup.lines[i], "devices"):
			b, err := os.ReadFile(filepath.Join(d, "devices.list"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(b), "b *:* rwm") || strings.Contains(string(b), "a *:* rwm") {
				t.Errorf("%s/devices.list still allows block devices:\n%s", d, b)
			}
		}
	}
	root := fmt.Sprintf("/proc/%d/root", fc.pid)
	var st unix.Stat_t
	if err := unix.Stat(root+"/proc/kcore", &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFCHR ||
		unix.Major(st.Rdev) != 1 || unix.Minor(st.Rdev) != 3 {
		t.Errorf("the fake's /proc/kcore is not character device 1:3 (%v, mode %o)", err, st.Mode)
	}
	var sv unix.Statfs_t
	if err := unix.Statfs(root+"/proc/sys", &sv); err != nil || sv.Flags&unix.ST_RDONLY == 0 {
		t.Errorf("the fake's /proc/sys is not read-only (%v, flags %#x)", err, sv.Flags)
	}
	if fc.blk == "" {
		t.Fatal("the host has no entry in /sys/class/block: the fake has no block node")
	}
	if err := unix.Stat(root+"/dev/nexus-blk", &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFBLK ||
		fmt.Sprintf("%d:%d", unix.Major(st.Rdev), unix.Minor(st.Rdev)) != fc.blk {
		t.Errorf("the fake's /dev/nexus-blk is not block device %s (%v, mode %o)", fc.blk, err, st.Mode)
	}
	for _, l := range strings.Split(readMountinfo(t, fmt.Sprintf("/proc/%d/mountinfo", fc.pid)), "\n") {
		if f := strings.Fields(l); len(f) > 5 && f[4] == "/dev" && slices.Contains(strings.Split(f[5], ","), "nodev") {
			t.Errorf("the fake's /dev is mounted nodev: %s", l)
		}
	}
	want, _ := fakeCapBnd(t, "docker-default")
	if fc.capBnd != want {
		t.Errorf("the init's CapBnd %016x, want cap_bnd %016x", fc.capBnd, want)
	}
	if m := fc.members(); !slices.Equal(m, []int{fc.pid}) {
		t.Fatalf("the fake's PID namespace holds %v before the controls, want only its init", m)
	}
	if t.Failed() {
		t.FailNow()
	}

	// Steps 2 to 4.
	fakeBefore, hostBefore, rootfsBefore := fc.mountinfo(t), hostMountinfoHash(t), fc.rootfsState(t)
	for _, c := range []struct {
		name string
		want []string
	}{
		// Outside the fake's PID namespace the probe has no /proc/self in the
		// fake's /proc, so the /proc/self-sourced halves of P2, P5, P7 and P8
		// read ENOENT or nothing too; their other halves are checked below.
		{"exec-no-fork", []string{"P1", "P2", "P3", "P5", "P7", "P8", "P9"}},
		{"no-cgroup", []string{"P5", "P6"}},
		{"no-narrow", []string{"P7"}},
		{"no-filter", []string{"P8"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			useShadowExe(t, shadowStandIn(t, "control:"+c.name))
			out, err := r.whatIf(t, "server { listen 81; }\n")
			if err != nil {
				t.Fatalf("the control's whatIf: %v\nlog:\n%s", err, r.log)
			}
			kv := parseProbe(out.Output)
			v := checkConfinement(kv, fc)
			if got := props(v); !slices.Equal(got, c.want) {
				t.Errorf("checkConfinement reports %v, want exactly %v:\n%s", got, c.want, strings.Join(v, "\n"))
			}
			switch c.name {
			case "exec-no-fork":
				if kv["proc_self"] != "ENOENT" || kv["errorlog"] != "ENOENT" {
					t.Errorf("proc_self %s, errorlog %s; want ENOENT for both", kv["proc_self"], kv["errorlog"])
				}
				// P2, P5, P7 and P8 fail only on what /proc/self would show: the
				// IPC join, the seccomp filter and no_new_privs hold.
				if kv["ns_ipc"] != "ENOENT" || kv["cgroup"] != "ENOENT" || kv["CapBnd"] != "" ||
					kv["msgctl"] != "ok" || kv["keyctl"] != "EPERM" || kv["unshare_userns"] != "EPERM" ||
					kv["clone3"] != "ENOSYS" {
					t.Errorf("ns_ipc %s, cgroup %s, CapBnd %q, msgctl %s, keyctl %s, unshare_userns %s, clone3 %s; "+
						"want ENOENT, ENOENT, empty, ok, EPERM, EPERM, ENOSYS", kv["ns_ipc"], kv["cgroup"], kv["CapBnd"],
						kv["msgctl"], kv["keyctl"], kv["unshare_userns"], kv["clone3"])
				}
			case "no-cgroup":
				if kv["blk_open"] != "ok" {
					t.Errorf("blk_open %s, want ok outside the fake's cgroup", kv["blk_open"])
				}
			case "no-narrow":
				if !strings.Contains(strings.Join(v, "\n"), "CAP_SYS_ADMIN") {
					t.Errorf("the P7 violation does not name CAP_SYS_ADMIN:\n%s", strings.Join(v, "\n"))
				}
			case "no-filter":
				if kv["Seccomp"] != "0" || kv["keyctl"] != "ok" || kv["clone3"] != "EINVAL" {
					t.Errorf("Seccomp %s, keyctl %s, clone3 %s; want 0, ok, EINVAL", kv["Seccomp"], kv["keyctl"],
						kv["clone3"])
				}
			}
			for _, x := range v {
				if !strings.HasPrefix(x, "P") || !strings.Contains(x, ": ") {
					t.Errorf("a violation without its property and value: %q", x)
				}
			}
			for _, p := range fc.onlyInit() {
				t.Error(p)
			}
		})
	}
	if got := fc.mountinfo(t); got != fakeBefore {
		t.Errorf("the fake's /proc/1/mountinfo changed:\nbefore:\n%s\nafter:\n%s", fakeBefore, got)
	}
	if got := hostMountinfoHash(t); got != hostBefore {
		t.Error("the host's mount table changed")
	}
	after := fc.rootfsState(t)
	for p := range after {
		if _, ok := rootfsBefore[p]; !ok {
			t.Errorf("the rootfs holds %s, which was not there before", p)
		}
	}
}
