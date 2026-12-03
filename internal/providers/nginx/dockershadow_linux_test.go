// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Tests of planning/nginx-docker-runtime/test-cases.md TC-79 to TC-84,
// TC-117, TC-121, TC-122, TC-128 to TC-131, TC-133 to TC-135 and TC-ERR33
// to TC-ERR42 (WI 5.2 and WI 5.3): the docker shadow test, its helper side
// (the sandwich, the staging, the start and reapGroup) and its child, end
// to end against the fake container of WI 5.1 with WI 5.3's D-13 options
// (fakecontainer_linux_test.go), through a fake Engine whose inspect
// reports the fake init's PID. The T0-root cases run the real child, a
// built nexusd; the others a stand-in of the test binary.

package nginx

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"golang.org/x/sys/unix"

	"github.com/mauktik/nexus/internal/detach/detachtest"
	"github.com/mauktik/nexus/internal/problem"
	"github.com/mauktik/nexus/internal/providers/nginx/spec"
)

// ---- The rig ----

// dshadowRig is a fake container and a fake Engine whose inspect reports
// its init's host PID as State.Pid, with no AppArmor profile (the harnesses
// may lack AppArmor) and no SELinux label. shadowExe is a built nexusd: the
// real child.
type dshadowRig struct {
	fc   *fakeContainer
	f    *fakeEngine
	test time.Duration // testTimeout
	log  *syncBuffer   // The operation log of the direct tests
	exe  string        // The real child
	edit func(*helperInput)
}

func newDShadowRig(t *testing.T, opts fakeOptions) *dshadowRig {
	t.Helper()
	requireShadowRoot(t)
	exe, err := detachtest.Supervisor()
	if err != nil {
		t.Fatal(err)
	}
	fc := startFakeContainerWith(t, opts)
	r := &dshadowRig{fc: fc, f: newFakeEngine(t), test: 30 * time.Second, log: &syncBuffer{}, exe: exe}
	r.f.start()
	r.inspectAs(nil)
	useShadowExe(t, exe)
	return r
}

// inspectAs makes the fake's inspect report the fake init, then applies
// more (when set).
func (r *dshadowRig) inspectAs(more func(m map[string]any)) {
	pid := r.fc.pid
	r.f.setInspectEdit(func(m map[string]any) {
		editInspectState(m, func(st *container.State) { st.Pid = pid })
		m["AppArmorProfile"], m["ProcessLabel"] = "", ""
		if more != nil {
			more(m)
		}
	})
}

// helper is a helperRig over the fake container's host includeDir, for the
// cases that run through runHelper.
func (r *dshadowRig) helper(t *testing.T) *helperRig {
	t.Helper()
	return &helperRig{t: t, f: r.f, root: t.TempDir(), inc: r.fc.includeDir, state: 30 * time.Second, test: r.test}
}

// tester is the docker shadow tester of a fresh operation directory, as
// runAction builds it (F4), with the env that holds its Engine handle.
func (r *dshadowRig) tester(t *testing.T) (dockerShadow, *dockerEnv) {
	t.Helper()
	in := r.helper(t).input(actionAdd)
	if r.edit != nil {
		r.edit(&in)
	}
	e, err := newDockerEnv(in, r.log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.docker.close)
	dir := filepath.Join(t.TempDir(), "op")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	st := newDockerShadowTester(dir, in, r.log, e.docker)
	s, ok := st.(dockerShadow)
	if !ok {
		t.Fatalf("newDockerShadowTester gave %T, want dockerShadow", st)
	}
	return s, e.docker
}

// candidate writes content to a fresh candidate file outside includeDir.
func candidateFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "candidate")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// whatIf runs one docker shadow test of content presented as c.conf.
func (r *dshadowRig) whatIf(t *testing.T, content string) (TestOutput, error) {
	t.Helper()
	s, _ := r.tester(t)
	return s.Test(shadowTestCtx(t), "c.conf", candidateFile(t, content))
}

// probeWhatIf runs a whatIf on a probe fake and returns the probe's lines,
// failing the test unless the verdict is valid.
func (r *dshadowRig) probeWhatIf(t *testing.T) map[string]string {
	t.Helper()
	out, err := r.whatIf(t, "server { listen 81; }\n")
	if err != nil {
		t.Fatalf("whatIf: %v\nlog:\n%s", err, r.log)
	}
	if !out.Valid {
		t.Errorf("the verdict is invalid; want valid: true (the error log opened through /proc/self/fd/2, A-3)\n%s",
			out.Output)
	}
	return parseProbe(out.Output)
}

// shadowChildPids are the processes whose parent is ppid and whose argv
// is the shadow test's child.
func shadowChildPids(ppid int) []int {
	var out []int
	for pid := range childrenOf(ppid) {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err == nil && bytes.Contains(b, []byte("\x00shadow-test\x00")) {
			out = append(out, pid)
		}
	}
	return out
}

// waitForShadowNginx polls for 5 s until the forked nginx runs in fc's PID
// namespace, and for the shadow child, a child of ppid, and returns both
// host PIDs.
func waitForShadowNginx(t *testing.T, fc *fakeContainer, ppid int) (nginx, child int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var n []int
		for _, pid := range fc.members() {
			if pid != fc.pid {
				n = append(n, pid)
			}
		}
		c := shadowChildPids(ppid)
		if len(n) == 1 && len(c) == 1 {
			if exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", n[0])); strings.HasSuffix(exe, "/usr/sbin/nginx") {
				return n[0], c[0]
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no fakenginx in the fake's PID namespace and shadow child of %d within 5 s (members %v)", ppid,
		fc.members())
	return 0, 0
}

// stageClean checks that the operation directory holds none of the shadow
// test's staged files.
func stageClean(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{shadowCandidateFile, shadowInputFile, shadowDirName} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the stage directory still holds %s (%v)", name, err)
		}
	}
}

// fdTargets is the test process's descriptors and their targets, without
// the sockets and anonymous inodes the fake Engine, its client and the
// netpoller open and close on their own.
func fdTargets(t *testing.T) map[int]string {
	t.Helper()
	fds, err := rawFds()
	if err != nil {
		t.Fatal(err)
	}
	out := map[int]string{}
	for _, fd := range fds {
		l, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
		if err != nil || strings.HasPrefix(l, "socket:") || strings.HasPrefix(l, "anon_inode:") {
			continue
		}
		out[fd] = l
	}
	return out
}

// nsOrCgroupFds names the descriptors of fds that are namespace links or
// one of dirs.
func nsOrCgroupFds(fds map[int]string, dirs []string) []string {
	var out []string
	for fd, l := range fds {
		for _, ns := range []string{"mnt:[", "net:[", "uts:[", "ipc:[", "pid:["} {
			if strings.HasPrefix(l, ns) {
				out = append(out, fmt.Sprintf("%d -> %s", fd, l))
			}
		}
		if slices.Contains(dirs, l) {
			out = append(out, fmt.Sprintf("%d -> %s", fd, l))
		}
	}
	return out
}

// setSubreaper makes the test process the child subreaper for the case
// (TC-134's fidelity contract), and clears it at the case's end.
func setSubreaper(t *testing.T) {
	t.Helper()
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 0, 0, 0, 0) })
}

// waitPid waits up to bound for pid, a child of the test, to end, and
// reaps it. ok is false if it did not end in time.
func waitPid(pid int, bound time.Duration) (ws syscall.WaitStatus, ok bool) {
	deadline := time.Now().Add(bound)
	for {
		got, err := syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)
		if err == nil && got == pid {
			return ws, true
		}
		if err != nil && !errors.Is(err, syscall.EINTR) {
			return ws, false
		}
		if time.Now().After(deadline) {
			return ws, false
		}
		time.Sleep(2 * time.Millisecond)
	}
}

const (
	hangSite    = "server { listen 82; HANG; }\n"
	invalidCand = "server { listen 83; INVALID; }\n"
)

// ---- Phase 5 cases ----

// nginx-docker-runtime TC-79: whatIf in docker mode runs nginx -t inside the container's namespaces
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, OQ-3 (revised), A-3 (D-13).
//
// fakenginx's call log records, besides argv, includedFiles and the exit
// code, the hostname, the PID and whether /.nexus-marker exists as the
// shadow's nginx saw them: the fake's hostname and marker show the UTS and
// mount namespaces were joined, and a PID that is not 1 and below pid_max
// shows a process of the fake's PID namespace, not init's. (The call exits
// before the test reads its log, so a host-visible PID cannot be compared.)
// A-3's error log is shown by the valid verdict: the error log resolves
// through /proc/self/fd/2 only for a process in the fake's PID namespace.
// TC-120's exec-no-fork control is the negative control.
func TestDockerShadowWhatIf(t *testing.T) {
	requireShadowRoot(t)
	r := newDShadowRig(t, fakeOptions{caps: "docker-default", deviceDeny: true})
	writeTree(t, r.fc.includeDir, map[string]string{"default.conf": validSite})
	h := r.helper(t)
	enabled := true
	add := func(in *helperInput) { in.Name, in.Create, in.Enabled, in.WhatIf = "c", true, &enabled, true }
	before := treeHashes(t, r.fc.includeDir)

	results := map[string]spec.WriteResult{}
	for name, content := range map[string]string{"valid": validSite, "invalid": invalidCand} {
		run := h.run(actionAdd, add, []byte(content))
		if run.res.Error != nil {
			t.Fatalf("%s whatIf failed: %+v\nlog:\n%s", name, run.res.Error, run.log)
		}
		var res spec.WriteResult
		if err := json.Unmarshal(run.res.Result, &res); err != nil {
			t.Fatal(err)
		}
		results[name] = res
	}
	if v := results["valid"].Valid; v == nil || !*v {
		t.Errorf("the valid candidate: valid %v; want true\n%s", v, results["valid"].TestOutput)
	}
	if v := results["invalid"].Valid; v == nil || *v {
		t.Errorf("the invalid candidate: valid %v; want false", v)
	}
	if out := results["invalid"].TestOutput; !strings.Contains(out, `unknown directive "INVALID" in /etc/nginx/conf.d/c.conf:`) {
		t.Errorf("the invalid output does not name the candidate under its enabled name in /etc/nginx/conf.d:\n%s", out)
	}
	calls := readShadowCalls(t, filepath.Join(r.fc.rootfs, "usr/sbin/nginx"))
	if len(calls) != 2 {
		t.Fatalf("fakenginx in the fake ran %d times, want 2: %+v", len(calls), calls)
	}
	pidMaxText, err := os.ReadFile("/proc/sys/kernel/pid_max")
	if err != nil {
		t.Fatal(err)
	}
	pidMax, err := strconv.Atoi(strings.TrimSpace(string(pidMaxText)))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		if !slices.Equal(c.Argv, []string{"/usr/sbin/nginx", "-t"}) {
			t.Errorf("fakenginx argv %q, want [/usr/sbin/nginx -t]", c.Argv)
		}
		if c.Hostname != r.fc.hostname {
			t.Errorf("fakenginx ran with hostname %q, want the container's %q", c.Hostname, r.fc.hostname)
		}
		if !c.Marker {
			t.Error("fakenginx did not see /.nexus-marker: it ran outside the container's mount namespace")
		}
		if c.Pid == 1 || c.Pid <= 0 || c.Pid >= pidMax {
			t.Errorf("fakenginx pid %d, want a PID in the fake's PID namespace: not 1, below pid_max %d", c.Pid, pidMax)
		}
		// The invalid run stops at the candidate, the first file in order.
		want := []string{"/etc/nginx/conf.d/c.conf", "/etc/nginx/conf.d/default.conf"}
		if got := slices.Sorted(slices.Values(c.IncludedFiles)); c.ExitCode == 0 && !slices.Equal(got, want) ||
			c.ExitCode != 0 && !slices.Equal(got, want[:1]) {
			t.Errorf("fakenginx (exit %d) included %q, want the candidate and then the copy %q", c.ExitCode, got, want)
		}
	}
	if n := len(execCreates(t, r.f)); n != 0 {
		t.Errorf("%d exec creates; want none: the shadow is no live exec", n)
	}
	if after := treeHashes(t, r.fc.includeDir); !maps.Equal(after, before) {
		t.Errorf("includeDir changed: %v, was %v", after, before)
	}
	for _, p := range r.fc.onlyInit() {
		t.Error(p)
	}
}

// nginx-docker-runtime TC-80: A write to a disabled site is shadow-tested, then written
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, FR-10.
func TestDockerShadowDisabledWrite(t *testing.T) {
	requireShadowRoot(t)
	r := newDShadowRig(t, fakeOptions{caps: "docker-default", deviceDeny: true})
	writeTree(t, r.fc.includeDir, map[string]string{"b.conf.disabled": validSite})
	sum := sha256.Sum256([]byte(validSite))
	b := validSite + "# b\n"
	run := r.helper(t).run(actionUpdate, func(in *helperInput) { in.Name, in.IfMatch = "b", hex.EncodeToString(sum[:]) },
		[]byte(b))
	if run.res.Error != nil {
		t.Fatalf("the update failed: %+v\nlog:\n%s", run.res.Error, run.log)
	}
	var res spec.WriteResult
	if err := json.Unmarshal(run.res.Result, &res); err != nil {
		t.Fatal(err)
	}
	if res.Reloaded || res.Enabled || !res.Changed {
		t.Errorf("result %+v; want changed, disabled, reloaded: false", res)
	}
	if !strings.Contains(run.log, "nginx-op: shadow test with the candidate as b.conf") ||
		!strings.Contains(run.log, "the configuration is valid") {
		t.Errorf("the log does not show a valid shadow test of b.conf before the result:\n%s", run.log)
	}
	p := filepath.Join(r.fc.includeDir, "b.conf.disabled")
	got, err := os.ReadFile(p)
	if err != nil || string(got) != b {
		t.Errorf("%s is %q (%v), want B", p, got, err)
	}
	var st unix.Stat_t
	if err := unix.Stat(p, &st); err != nil || st.Mode&0o7777 != 0o644 || st.Uid != 0 || st.Gid != 0 {
		t.Errorf("%s: mode %o, owner %d:%d (%v); want root:root 0644", p, st.Mode&0o7777, st.Uid, st.Gid, err)
	}
	if m := lifecyclePosts(r.f); len(m) != 0 {
		t.Errorf("mutating calls %q; want none (no POST kill)", m)
	}
	if n := len(execCreates(t, r.f)); n != 0 {
		t.Errorf("%d exec creates; want none", n)
	}
	// A HUP from the helper would have ended the fake's init, which does not
	// handle SIGHUP.
	if !pidAlive(r.fc.pid) {
		t.Error("the fake's init is gone: a signal reached it")
	}
}

// nginx-docker-runtime TC-81: The candidate never appears in the host includeDir or in the
// container's own mount namespace or rootfs, and nothing is left in the container
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11 (step 4), NFR-5 (supporting) (D-13, A-42 item 6).
func TestDockerShadowInvisible(t *testing.T) {
	requireShadowRoot(t)
	r := newDShadowRig(t, fakeOptions{caps: "docker-default", deviceDeny: true,
		controls: map[string]any{"blockFifo": "/tmp/nexus-block", "blockCount": 1}})
	fc := r.fc
	fifo := filepath.Join(fc.rootfs, "tmp/nexus-block")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	// What nginx -t itself makes in the container, as `docker exec nginx
	// -t` would: its pid file and temp path. Made first so that the walks
	// compare only what the shadow could leave.
	if err := os.WriteFile(filepath.Join(fc.rootfs, "run/nginx.pid"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(fc.rootfs, "tmp/client_body"), 0o700); err != nil {
		t.Fatal(err)
	}
	initMountinfo := fmt.Sprintf("/proc/%d/mountinfo", fc.pid)
	rootBefore, mountBefore, incBefore := fc.rootfsState(t), readMountinfo(t, initMountinfo), treeHashes(t, fc.includeDir)

	type result struct {
		out TestOutput
		err error
	}
	done := make(chan result, 1)
	s, _ := r.tester(t)
	cand := candidateFile(t, validSite)
	go func() {
		out, err := s.Test(context.Background(), "c.conf", cand)
		done <- result{out, err}
	}()
	waitForShadowNginx(t, fc, os.Getpid())

	// Step 1, while -t is blocked.
	hostNames, err := os.ReadDir(fc.includeDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range hostNames {
		if e.Name() == "c.conf" {
			t.Error("the host includeDir lists the candidate c.conf")
		}
	}
	type listing struct {
		names []string
		err   error
	}
	l := onLockedThread(func() (l listing) {
		fd, err := unix.Open(fc.nsPath("mnt"), unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			return listing{err: err}
		}
		defer unix.Close(fd)
		if err := unix.Unshare(unix.CLONE_FS); err != nil {
			return listing{err: err}
		}
		if err := unix.Setns(fd, unix.CLONE_NEWNS); err != nil {
			return listing{err: err}
		}
		ents, err := os.ReadDir(fakeContainerIncludeDir)
		for _, e := range ents {
			l.names = append(l.names, e.Name())
		}
		l.err = err
		return l
	}, nil)
	if l.err != nil {
		t.Fatalf("listing /etc/nginx/conf.d in the fake's own mount namespace: %v", l.err)
	}
	if slices.Contains(l.names, "c.conf") {
		t.Errorf("the fake's own /etc/nginx/conf.d lists the candidate: %q", l.names)
	}
	if got := readMountinfo(t, initMountinfo); got != mountBefore {
		t.Errorf("while -t runs, the fake init's mount table differs from before the run:\nbefore:\n%s\nduring:\n%s",
			mountBefore, got)
	}

	// Step 2.
	w, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	res := <-done
	if res.err != nil || !res.out.Valid {
		t.Fatalf("whatIf: %+v, %v\nlog:\n%s", res.out, res.err, r.log)
	}

	// Step 3.
	if got := readMountinfo(t, initMountinfo); got != mountBefore {
		t.Errorf("the fake init's mount table changed:\nbefore:\n%s\nafter:\n%s", mountBefore, got)
	}
	if got := treeHashes(t, fc.includeDir); !maps.Equal(got, incBefore) {
		t.Errorf("includeDir changed: %v, was %v", got, incBefore)
	}
	rootAfter := fc.rootfsState(t)
	for p, v := range rootAfter {
		if w, ok := rootBefore[p]; !ok {
			t.Errorf("the fake rootfs holds %s, which was not there before", p)
		} else if w != v && p != "tmp" && p != "tmp/nexus-block" && p != "usr/sbin" {
			// Three entries are exempt from the changed-entry check only (a
			// new path is still an error): usr/sbin holds fakenginx's call
			// log, which nginx -t writes; tmp and tmp/nexus-block are the
			// control FIFO's directory and the FIFO itself, whose recorded
			// size may move while the test pairs and releases it. The pid
			// file and temp path nginx -t makes are pre-seeded above, so the
			// exemptions cannot hide something the shadow left.
			t.Errorf("the fake rootfs's %s changed: %s, was %s", p, v, w)
		}
	}
	for _, p := range fc.onlyInit() {
		t.Error(p)
	}
}

// nginx-docker-runtime TC-82: The shadow nginx holds exactly the container master's capability
// bounding set, with no_new_privs
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, A-5 (D-7, D-13; review F27).
func TestDockerShadowCapabilities(t *testing.T) {
	requireShadowRoot(t)
	five := []int{unix.CAP_SYS_ADMIN, unix.CAP_SYS_PTRACE, unix.CAP_MKNOD, unix.CAP_SETUID, unix.CAP_KILL}
	for _, caps := range []string{"extra-caps", "docker-default", "narrow"} {
		t.Run(caps, func(t *testing.T) {
			r := newDShadowRig(t, fakeOptions{caps: caps, deviceDeny: true, probe: true})
			initCapBnd := r.fc.capBnd
			kv := r.probeWhatIf(t)
			for _, f := range []string{"CapBnd", "CapPrm", "CapEff"} {
				v, err := strconv.ParseUint(kv[f], 16, 64)
				if err != nil || v != initCapBnd {
					t.Errorf("%s %s, want the init's CapBnd %016x: extra [%s], missing [%s]", f, kv[f], initCapBnd,
						capList(v&^initCapBnd), capList(initCapBnd&^v))
				}
			}
			if kv["CapInh"] != "0000000000000000" || kv["CapAmb"] != "0000000000000000" || kv["NoNewPrivs"] != "1" ||
				kv["Seccomp"] != "2" {
				t.Errorf("CapInh %s, CapAmb %s, NoNewPrivs %s, Seccomp %s; want 0, 0, 1, 2", kv["CapInh"], kv["CapAmb"],
					kv["NoNewPrivs"], kv["Seccomp"])
			}
			if caps == "extra-caps" {
				for _, c := range five {
					if initCapBnd&(1<<uint(c)) == 0 {
						t.Errorf("extra-caps: the init lacks %s", capNames[c])
					}
				}
			}
			if caps == "narrow" {
				// Step 3: the no-narrow control is caught, naming the two
				// capabilities the fake lacks.
				useShadowExe(t, shadowStandIn(t, "control:no-narrow"))
				v := checkConfinement(r.probeWhatIf(t), r.fc)
				all := strings.Join(v, "\n")
				if !slices.Contains(props(v), "P7") || !strings.Contains(all, "CAP_FOWNER") ||
					!strings.Contains(all, "CAP_NET_BIND_SERVICE") {
					t.Errorf("the no-narrow control is not reported for P7 naming CAP_FOWNER and "+
						"CAP_NET_BIND_SERVICE:\n%s", all)
				}
			}
		})
	}
}

// nginx-docker-runtime TC-83: Fifty consecutive docker shadow tests all succeed through the real
// child
// Owner WI 5.3. Type: integration (T0-root). Requirements: CON-6.
func TestDockerShadowRepeated(t *testing.T) {
	requireShadowRoot(t)
	r := newDShadowRig(t, fakeOptions{caps: "docker-default", deviceDeny: true})
	before := r.fc.mountinfo(t)
	s, _ := r.tester(t)
	cand := candidateFile(t, validSite)
	for i := range 50 {
		out, err := s.Test(shadowTestCtx(t), "c.conf", cand)
		if err != nil || !out.Valid {
			t.Fatalf("run %d: %+v, %v\nlog:\n%s", i+1, out, err, r.log)
		}
	}
	if after := r.fc.mountinfo(t); after != before {
		t.Errorf("the fake's mount table changed after 50 runs:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	for _, p := range r.fc.onlyInit() {
		t.Error(p)
	}
}

// nginx-docker-runtime TC-ERR33: A container include directory that is not the host includeDir is
// refused
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, ASM-2, A-27.
func TestDockerShadowIncludeDirMismatch(t *testing.T) {
	requireShadowRoot(t)
	r := newDShadowRig(t, fakeOptions{plainIncludeDir: true})
	before, inc := r.fc.mountinfo(t), treeHashes(t, r.fc.includeDir)
	_, err := r.whatIf(t, validSite)
	if err == nil || !strings.HasPrefix(err.Error(), "the shadow test could not run:") ||
		!strings.Contains(err.Error(), fakeContainerIncludeDir) || !strings.Contains(err.Error(), r.fc.includeDir) ||
		!strings.Contains(err.Error(), "device and inode differ") {
		t.Errorf("whatIf: %v; want could-not-run naming %s and %s as different directories", err,
			fakeContainerIncludeDir, r.fc.includeDir)
	}
	if after := r.fc.mountinfo(t); after != before {
		t.Errorf("the fake's mount table changed:\n%s", after)
	}
	if after := treeHashes(t, r.fc.includeDir); !maps.Equal(after, inc) {
		t.Errorf("includeDir changed")
	}
	for _, p := range r.fc.onlyInit() {
		t.Error(p)
	}
}

// nginx-docker-runtime TC-ERR34: An include directory larger than 64 MiB is too large to shadow
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11.
func TestDockerShadowTooLarge(t *testing.T) {
	requireShadowRoot(t)
	r := newDShadowRig(t, fakeOptions{})
	if err := os.WriteFile(filepath.Join(r.fc.includeDir, "big.bin"), make([]byte, shadowSizeCap+1), 0o644); err != nil {
		t.Fatal(err)
	}
	before := treeHashes(t, r.fc.includeDir)
	_, derr := r.whatIf(t, validSite)
	host := shadowBin{exe: r.exe, dir: t.TempDir(), includeDir: r.fc.includeDir, nginx: "/nonexistent/nginx",
		testTimeout: 30 * time.Second}
	_, herr := host.Test(shadowTestCtx(t), "c.conf", candidateFile(t, validSite))
	if !errors.Is(derr, errTooLarge) || !errors.Is(herr, errTooLarge) || derr.Error() != herr.Error() {
		t.Errorf("docker: %v\nhost:   %v\nwant both errTooLarge, byte-identical", derr, herr)
	}
	if after := treeHashes(t, r.fc.includeDir); !maps.Equal(after, before) {
		t.Error("includeDir changed")
	}
	for _, p := range r.fc.onlyInit() {
		t.Error(p)
	}
}

// nginx-docker-runtime TC-ERR35: A container that restarts while the shadow is being prepared is
// refused, and every namespace and cgroup fd is closed
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, ASM-4 (D-4), A-6 (D-13).
func TestDockerShadowRestartSandwich(t *testing.T) {
	requireShadowRoot(t)
	for _, sub := range []struct {
		name string
		edit func(st *container.State)
	}{
		{"A StartedAt", func(st *container.State) { st.StartedAt = "2026-01-01T00:00:00.000000001Z" }},
		{"B Pid", func(st *container.State) { st.Pid++ }},
	} {
		t.Run(sub.name, func(t *testing.T) {
			r := newDShadowRig(t, fakeOptions{})
			standIn := shadowStandIn(t, "standin")
			useShadowExe(t, standIn)
			s, _ := r.tester(t)
			var n atomic.Int32
			r.inspectAs(func(m map[string]any) {
				if n.Add(1) > 1 {
					editInspectState(m, sub.edit)
				}
			})
			cand := candidateFile(t, validSite)
			before := fdTargets(t)
			_, err := s.Test(shadowTestCtx(t), "c.conf", cand)
			const want = "container nginx restarted while the shadow test was being prepared; nothing was tested"
			if err == nil || err.Error() != want {
				t.Errorf("Test: %v; want %q", err, want)
			}
			if n.Load() != 2 {
				t.Errorf("%d inspects; want the sandwich's two", n.Load())
			}
			after := fdTargets(t)
			if len(after) != len(before) {
				t.Errorf("%d descriptors after the run, %d before:\nbefore %v\nafter  %v", len(after), len(before), before,
					after)
			}
			if bad := nsOrCgroupFds(after, r.fc.cgroup.dirs); len(bad) != 0 {
				t.Errorf("descriptors left open: %q", bad)
			}
			if ran := standInRan(standIn); len(ran) != 0 {
				t.Errorf("the shadow child was started: %q", ran)
			}
			stageClean(t, s.dir)
		})
	}
}

// nginx-docker-runtime TC-ERR36: A hung shadow nginx is killed at testTimeout by cmd.Cancel's
// process-group kill, reapGroup reaps the child, and nothing is left in the container's PID
// namespace or cgroup
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, NFR-2 (D-13, A-48; Replanning (spike, WI 1.4)).
func TestDockerShadowTimeout(t *testing.T) {
	requireShadowRoot(t)
	r := newDShadowRig(t, fakeOptions{caps: "docker-default"})
	r.test = time.Second
	before := r.fc.mountinfo(t)
	start := time.Now()
	_, err := r.whatIf(t, hangSite)
	took := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "did not finish within 1s") {
		t.Errorf("whatIf: %v; want did not finish within 1s", err)
	}
	if took > time.Second+boundSlack {
		t.Errorf("the result came %s after the start; want at most %s", took, time.Second+boundSlack)
	}
	for _, p := range r.fc.onlyInit() {
		t.Error(p)
	}
	if after := r.fc.mountinfo(t); after != before {
		t.Errorf("the fake's mount table changed:\n%s", after)
	}
	if c := shadowChildPids(os.Getpid()); len(c) != 0 {
		t.Errorf("shadow children left: %v", c)
	}
}

// cgroupSeam is TC-ERR38's use of containerCgroups's file-reading seam: the
// helper's /proc/self/mountinfo is given with every cgroup mount's root
// "/" and its mount point a fresh directory under base (base/<n>, in
// mount order), and, with other set, the fake's cgroup lines read with each
// path replaced by /nexus-other-<hierarchy>. It returns the mount points.
func cgroupSeam(t *testing.T, fc *fakeContainer, base string, other bool) []string {
	t.Helper()
	mi, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	var points []string
	var out []string
	for _, l := range strings.Split(strings.TrimRight(string(mi), "\n"), "\n") {
		pre, post, ok := strings.Cut(l, " - ")
		g := strings.Fields(post)
		if ok && len(g) > 0 && (g[0] == "cgroup" || g[0] == "cgroup2") {
			f := strings.Fields(pre)
			p := filepath.Join(base, strconv.Itoa(len(points)))
			points = append(points, p)
			f[3], f[4] = "/", p
			l = strings.Join(f, " ") + " - " + post
		}
		out = append(out, l)
	}
	cgLines := slices.Clone(fc.cgroupLines)
	for i, line := range cgLines {
		parts := strings.SplitN(line, ":", 3)
		target := filepath.Join("/", parts[2])
		if other {
			target = "/nexus-other-" + parts[0]
			cgLines[i] = parts[0] + ":" + parts[1] + ":" + target
		}
		real := ""
		for k, own := range fc.cgroup.lines {
			if strings.SplitN(own, ":", 2)[0] == parts[0] {
				real = fc.cgroup.dirs[k]
			}
		}
		for _, p := range points {
			d := filepath.Join(p, target)
			if err := os.MkdirAll(filepath.Dir(d), 0o755); err != nil {
				t.Fatal(err)
			}
			if other && real != "" {
				if err := os.Symlink(real, d); err != nil {
					t.Fatal(err)
				}
			} else if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	cgroupFile := fmt.Sprintf("/proc/%d/cgroup", fc.pid)
	old := readCgroupFile
	readCgroupFile = func(name string) ([]byte, error) {
		switch name {
		case "/proc/self/mountinfo":
			return []byte(strings.Join(out, "\n") + "\n"), nil
		case cgroupFile:
			return []byte(strings.Join(cgLines, "\n") + "\n"), nil
		}
		return old(name)
	}
	t.Cleanup(func() { readCgroupFile = old })
	return points
}

// nothingForked checks that no process but its init ever ran in fc: its
// PID namespace and cgroup hold only the init, and fakenginx's call log is
// absent.
func nothingForked(t *testing.T, fc *fakeContainer) {
	t.Helper()
	for _, p := range fc.onlyInit() {
		t.Error(p)
	}
	if calls := readFakeCalls(t, filepath.Join(fc.rootfs, "usr/sbin/nginx")); len(calls) != 0 {
		t.Errorf("fakenginx ran in the fake: %+v", calls)
	}
}

// nginx-docker-runtime TC-ERR38: A failing step in the shadow child is reported as could-not-run,
// naming the step, with nothing forked
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, CON-6 (D-13).
func TestDockerShadowChildFailures(t *testing.T) {
	requireShadowRoot(t)
	couldNotRun := func(t *testing.T, err error, parts ...string) {
		t.Helper()
		if err == nil || !strings.HasPrefix(err.Error(), "the shadow test could not run: ") {
			t.Fatalf("Test: %v; want the shadow test could not run", err)
		}
		for _, p := range parts {
			if !strings.Contains(err.Error(), p) {
				t.Errorf("%q does not name %q", err, p)
			}
		}
	}
	r := newDShadowRig(t, fakeOptions{})

	t.Run("fd 3 not a FIFO", func(t *testing.T) {
		// The helper always passes the pipe, so the child is run directly.
		dir := t.TempDir()
		f, err := os.CreateTemp(t.TempDir(), "not-a-fifo")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		var stderr bytes.Buffer
		cmd := exec.Command(r.exe, HelperCommand, "shadow-test", "--dir", dir)
		cmd.ExtraFiles = []*os.File{f}
		cmd.Stderr = &stderr
		err = cmd.Run()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 2 ||
			!strings.Contains(stderr.String(), "runs only as the shadow test's child") {
			t.Errorf("the child: %v, stderr %q; want exit 2 refusing to run", err, stderr.String())
		}
		nothingForked(t, r.fc)
	})

	t.Run("container exited", func(t *testing.T) {
		gone := startFakeContainerWith(t, fakeOptions{})
		s, _ := r.tester(t)
		var files []*os.File
		for _, ns := range []string{"mnt", "net", "uts", "ipc", "pid"} {
			f, err := os.Open(gone.nsPath(ns))
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		lines, dirs, err := containerCgroups(gone.pid)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, dirs...)
		capLast, err := capLastCap()
		if err != nil {
			t.Fatal(err)
		}
		d := dockerShadowInput{ContainerIncludeDir: fakeContainerIncludeDir, CapBnd: gone.capBnd, CapLast: capLast,
			Cgroups: lines}
		if err := syscall.Kill(gone.pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for pidAlive(gone.pid) && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if err := s.stage("c.conf", candidateFile(t, validSite), &d); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.cleanup() })
		ctx, cancel := context.WithTimeout(shadowTestCtx(t), s.testTimeout)
		defer cancel()
		_, err = s.run(shadowTestCtx(t), ctx, files)
		couldNotRun(t, err)
		// The killed init stays a zombie until its starter reaps it.
		if m := slices.DeleteFunc(gone.members(), func(pid int) bool { return !pidAlive(pid) }); len(m) != 0 {
			t.Errorf("processes in the exited container's PID namespace: %v (the init was %d)", m, gone.pid)
		}
		if calls := readFakeCalls(t, filepath.Join(gone.rootfs, "usr/sbin/nginx")); len(calls) != 0 {
			t.Errorf("fakenginx ran: %+v", calls)
		}
	})

	t.Run("includeDir missing", func(t *testing.T) {
		r.edit = func(in *helperInput) { in.Container.IncludeDir = "/etc/nginx/missing" }
		defer func() { r.edit = nil }()
		_, err := r.whatIf(t, validSite)
		couldNotRun(t, err, "/etc/nginx/missing", "no such file or directory")
		nothingForked(t, r.fc)
	})

	t.Run("no CAP_SYS_ADMIN", func(t *testing.T) {
		useShadowExe(t, shadowStandIn(t, "drop-sysadmin:"+r.exe))
		_, err := r.whatIf(t, validSite)
		couldNotRun(t, err, "operation not permitted", "root, with CAP_SYS_ADMIN")
		nothingForked(t, r.fc)
	})

	t.Run("AppArmor profile not loaded", func(t *testing.T) {
		profile := "nexus-not-loaded-" + randHex(t, 4)
		r.inspectAs(func(m map[string]any) { m["AppArmorProfile"] = profile })
		defer r.inspectAs(nil)
		_, err := r.whatIf(t, validSite)
		// CR-19: the wording names the step and the profile, and says the
		// profile is not loaded when the kernel answered ENOENT; EINVAL (no
		// AppArmor LSM) is the other answer a host gives.
		couldNotRun(t, err, "setting the AppArmor exec profile "+profile+": ")
		if strings.Contains(err.Error(), "no such file or directory") &&
			!strings.Contains(err.Error(), "(the profile is not loaded)") {
			t.Errorf("%q answers ENOENT without saying the profile is not loaded", err)
		}
		nothingForked(t, r.fc)
	})

	t.Run("setup procfs", func(t *testing.T) {
		pr := newDShadowRig(t, fakeOptions{procTmpfs: true})
		_, err := pr.whatIf(t, validSite)
		couldNotRun(t, err, "/proc is not a procfs")
		nothingForked(t, pr.fc)
	})

	t.Run("cgroup entry", func(t *testing.T) {
		cgroupSeam(t, r.fc, t.TempDir(), false)
		_, err := r.whatIf(t, validSite)
		couldNotRun(t, err, "entering the container's cgroup", r.fc.cgroupLines[0], "no such file or directory")
		nothingForked(t, r.fc)
	})

	t.Run("cgroup check", func(t *testing.T) {
		cgroupSeam(t, r.fc, t.TempDir(), true)
		_, err := r.whatIf(t, validSite)
		couldNotRun(t, err, "entering the container's cgroup", "/nexus-other-", "is not in /proc/self/cgroup")
		nothingForked(t, r.fc)
	})

	t.Run("fork", func(t *testing.T) {
		if err := os.Remove(filepath.Join(r.fc.rootfs, "usr/sbin/nginx")); err != nil {
			t.Fatal(err)
		}
		_, err := r.whatIf(t, validSite)
		couldNotRun(t, err, "the nginx binary /usr/sbin/nginx cannot be run: no such file or directory")
		nothingForked(t, r.fc)
	})
}

// nginx-docker-runtime TC-ERR39: A container replaced before the shadow is refused with nothing
// changed
// Owner WI 5.3. Type: integration. Requirements: FR-5, FR-11.
func TestDockerShadowReplaced(t *testing.T) {
	f := newFakeEngine(t)
	f.start()
	standIn := shadowStandIn(t, "standin")
	useShadowExe(t, standIn)
	r := &dshadowRig{f: f, test: 30 * time.Second, log: &syncBuffer{}}
	inc := t.TempDir()
	r.fc = &fakeContainer{includeDir: inc}
	s, d := r.tester(t)
	pinned, err := d.target.Inspect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	f.replace()
	newID := f.ctr.id
	var reads atomic.Int32
	old := readCgroupFile
	readCgroupFile = func(name string) ([]byte, error) { reads.Add(1); return old(name) }
	t.Cleanup(func() { readCgroupFile = old })
	before := fdTargets(t)
	_, err = s.Test(shadowTestCtx(t), "c.conf", candidateFile(t, validSite))
	if err == nil || !strings.Contains(err.Error(), shortID(pinned.ID)) || !strings.Contains(err.Error(), shortID(newID)) ||
		!strings.Contains(err.Error(), "nothing was tested") {
		t.Errorf("Test: %v; want a refusal naming %s and %s, nothing tested", err, shortID(pinned.ID), shortID(newID))
	}
	if after := fdTargets(t); len(after) != len(before) || len(nsOrCgroupFds(after, nil)) != 0 {
		t.Errorf("descriptors before %v, after %v: a namespace was opened", before, after)
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("containerCgroups read %d files; want none", n)
	}
	if ran := standInRan(standIn); len(ran) != 0 {
		t.Errorf("the shadow child was started: %q", ran)
	}
	stageClean(t, s.dir)
}

// fdLineProblems checks the probe's fds line: exactly 0, 1 and 2.
func fdLineProblems(line string) []string {
	var p []string
	for _, f := range strings.Fields(line) {
		if f != "0" && f != "1" && f != "2" {
			p = append(p, "fd "+f)
		}
	}
	if len(p) != 0 || line != "0 1 2" {
		return []string{fmt.Sprintf("the probe's descriptors are %q, want exactly 0 1 2; extra: %s", line,
			strings.Join(p, ", "))}
	}
	return nil
}

// nginx-docker-runtime TC-117: No file descriptor above 2 reaches the image's nginx in the docker
// shadow
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, CON-4 (F12, D-7, D-13).
func TestDockerShadowFdHygiene(t *testing.T) {
	requireShadowRoot(t)
	r := newDShadowRig(t, fakeOptions{caps: "docker-default", deviceDeny: true, probe: true})
	// Descriptors of the helper's own, without O_CLOEXEC, so a leak shows.
	dfd, err := syscall.Open(t.TempDir(), syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	var p [2]int
	if err := syscall.Pipe(p[:]); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _, _ = syscall.Close(dfd), syscall.Close(p[0]), syscall.Close(p[1]) })
	before := r.fc.mountinfo(t)
	kv := r.probeWhatIf(t)
	for _, q := range fdLineProblems(kv["fds"]) {
		t.Error(q)
	}
	if after := r.fc.mountinfo(t); after != before {
		t.Errorf("the fake's mount table changed:\n%s", after)
	}
	// Negative control: a fork with Files 0 to 3 and no hygiene.
	useShadowExe(t, shadowStandIn(t, "control:fd-leak"))
	leak := r.probeWhatIf(t)
	if q := fdLineProblems(leak["fds"]); len(q) == 0 || !strings.Contains(q[0], "fd 3") {
		t.Errorf("the fd-leak control's line %q is not rejected naming fd 3: %q", leak["fds"], q)
	}
}

// nginx-docker-runtime TC-121: The shadow nginx is confined as docker exec is: P1 to P9 hold in
// every capability option
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, CON-6, OQ-3 (revised), A-3, A-5, A-40, A-41, A-45, A-47 (D-13, D-7; review F27).
func TestDockerShadowConfinement(t *testing.T) {
	requireShadowRoot(t)
	for _, caps := range []string{"extra-caps", "docker-default", "narrow"} {
		t.Run(caps, func(t *testing.T) {
			r := newDShadowRig(t, fakeOptions{caps: caps, deviceDeny: true, probe: true})
			fakeBefore, hostBefore, incBefore := r.fc.mountinfo(t), hostMountinfoHash(t), treeHashes(t, r.fc.includeDir)
			kv := r.probeWhatIf(t)
			for _, v := range checkConfinement(kv, r.fc) {
				t.Error(v)
			}
			if got := r.fc.mountinfo(t); got != fakeBefore {
				t.Errorf("the fake's mount table changed:\n%s", got)
			}
			if hostMountinfoHash(t) != hostBefore {
				t.Error("the host's mount table changed")
			}
			if got := treeHashes(t, r.fc.includeDir); !maps.Equal(got, incBefore) {
				t.Error("includeDir changed")
			}
			for _, p := range r.fc.onlyInit() {
				t.Error(p)
			}
		})
	}
}

// nginx-docker-runtime TC-ERR40: A container.includeDir reached through /proc is refused before
// anything is mounted or forked
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, A-27 (D-13, review F29).
func TestDockerShadowIncludeDirThroughProc(t *testing.T) {
	requireShadowRoot(t)
	r := newDShadowRig(t, fakeOptions{caps: "extra-caps", deviceDeny: true, probe: true})
	h := r.fc.includeDir
	if _, err := os.Lstat(filepath.Join(fmt.Sprintf("/proc/%d/root", r.fc.pid), h)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the fake's root has the host path %s (%v); the case needs it absent", h, err)
	}
	for _, c := range []struct {
		name, dir, want string
	}{
		{"self", filepath.Join("/proc/self/root", h), "no such file or directory"},
		{"init", filepath.Join("/proc/1/root", h), "no such file or directory"},
		{"other-pid", filepath.Join(fmt.Sprintf("/proc/%d/root", os.Getpid()), h), "no such file or directory"},
		{"not-bind", "/proc/1/root/etc", "device and inode differ"},
		{"bind", "/proc/1/root/etc/nginx/conf.d", "invalid argument"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeBefore, hostBefore, incBefore := r.fc.mountinfo(t), hostMountinfoHash(t), treeHashes(t, h)
			r.log = &syncBuffer{}
			r.edit = func(in *helperInput) { in.Container.IncludeDir = c.dir }
			defer func() { r.edit = nil }()
			_, err := r.whatIf(t, validSite)
			if err == nil || !strings.HasPrefix(err.Error(), "the shadow test could not run:") ||
				!strings.Contains(err.Error(), c.dir) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Test: %v; want could-not-run naming %s with %q", err, c.dir, c.want)
			}
			if strings.Contains(r.log.String(), "pid=") {
				t.Errorf("the probe printed:\n%s", r.log)
			}
			for _, p := range r.fc.onlyInit() {
				t.Error(p)
			}
			if got := r.fc.mountinfo(t); got != fakeBefore {
				t.Errorf("the fake's mount table changed:\n%s", got)
			}
			if hostMountinfoHash(t) != hostBefore {
				t.Error("the host's mount table changed")
			}
			if got := treeHashes(t, h); !maps.Equal(got, incBefore) {
				t.Error("includeDir changed")
			}
		})
	}

	// Step 2: under a host-PID-namespace procfs, init's path reaches host
	// init's root, and passes A-27's identity check.
	var hostSt unix.Stat_t
	if err := unix.Stat(h, &hostSt); err != nil {
		t.Fatal(err)
	}
	type res struct {
		st  unix.Stat_t
		err error
	}
	got := onLockedThread(func() (x res) {
		ns, err := openNSFiles(r.fc.pid)
		if err != nil {
			return res{err: err}
		}
		defer closeNSFiles(ns)
		if err := joinContainer(ns); err != nil {
			return res{err: err}
		}
		if err := unix.Mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
			return res{err: err}
		}
		fd, err := unix.Open(filepath.Join("/proc/1/root", h), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return res{err: err}
		}
		defer unix.Close(fd)
		x.err = unix.Fstat(fd, &x.st)
		return x
	}, nil)
	if got.err != nil || got.st.Dev != hostSt.Dev || got.st.Ino != hostSt.Ino {
		t.Errorf("under a host procfs, /proc/1/root%s: %v, (%d, %d); want the host includeDir's (%d, %d)", h, got.err,
			got.st.Dev, got.st.Ino, hostSt.Dev, hostSt.Ino)
	}
}

// nginx-docker-runtime TC-128: containerCgroups selects and opens the container's cgroup
// directories as A-45 specifies
// Owner WI 5.3. Type: unit. Requirements: FR-11 (D-13, A-45).
//
// The v2 row's line is proc-master.txt's (WI 1.4, real-shape). The v1 and
// hybrid rows are synthetic, in cgroups(7)'s hierarchy-ID:controller-list:
// cgroup-path format and proc(5)'s mountinfo format.
func TestContainerCgroups(t *testing.T) {
	v2Line := loadSpike(spikeDir(t)).v("proc-master.txt", "cgroup")
	id := strings.TrimPrefix(v2Line, "0::/docker/")
	ctr := "/docker/" + id
	v1Lines := []string{"12:devices:" + ctr, "11:memory:" + ctr, "10:cpu,cpuacct:" + ctr, "9:pids:" + ctr,
		"1:name=systemd:" + ctr}
	type mount struct{ dir, fstype, super string }
	v1Mounts := []mount{{"devices", "cgroup", "rw,devices"}, {"memory", "cgroup", "rw,memory"},
		{"cpu,cpuacct", "cgroup", "rw,cpu,cpuacct"}, {"pids", "cgroup", "rw,pids"},
		{"systemd", "cgroup", "rw,xattr,name=systemd"}}
	openrcLines := append(slices.Clone(v1Lines[:4]), "1:name=openrc:"+ctr, "0::"+ctr)
	openrcMounts := append(slices.Clone(v1Mounts[:4]), mount{"openrc", "cgroup", "rw,name=openrc"})
	rows := []struct {
		name      string
		lines     []string
		mounts    []mount
		noDir     bool
		wantLines []string
		refused   string
		// root is every mount's mountinfo root field ("" is /).
		root string
		// refusedAlso is a second substring the refusal must carry.
		refusedAlso string
	}{
		{name: "v2", lines: []string{v2Line}, mounts: []mount{{"", "cgroup2", "rw,nsdelegate"}},
			wantLines: []string{v2Line}},
		{name: "v1 on systemd", lines: v1Lines, mounts: v1Mounts, wantLines: v1Lines},
		{name: "hybrid on OpenRC", lines: openrcLines, mounts: openrcMounts, wantLines: openrcLines[:5]},
		{name: "hybrid with unified", lines: openrcLines,
			mounts: append(slices.Clone(openrcMounts), mount{"unified", "cgroup2", "rw,nsdelegate"}), wantLines: openrcLines},
		// A nested cgroup namespace's mount: mountinfo's root field is the
		// container's own cgroup, so the line's path is read relative to it.
		{name: "mount root is not /", lines: []string{v2Line},
			mounts: []mount{{"", "cgroup2", "rw,nsdelegate"}}, root: "/docker", wantLines: []string{v2Line}},
		// The line's path is not under the mount's root: the directory it names
		// is not reachable through this mount, so it is refused, not joined.
		{name: "path outside the mount root", lines: []string{v2Line},
			mounts: []mount{{"", "cgroup2", "rw,nsdelegate"}}, root: "/elsewhere",
			refused: v2Line, refusedAlso: "outside the mount root /elsewhere"},
		{name: "controller line with no mount", lines: v1Lines,
			mounts:  slices.DeleteFunc(slices.Clone(v1Mounts), func(m mount) bool { return m.dir == "pids" }),
			refused: "9:pids:" + ctr},
		{name: "directory missing", lines: []string{v2Line}, mounts: []mount{{"", "cgroup2", "rw,nsdelegate"}},
			noDir: true, refused: v2Line},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			base := t.TempDir()
			var mi strings.Builder
			point := func(m mount) string { return filepath.Join(base, "sys/fs/cgroup", m.dir) }
			// sub is the container's directory under the mount's point: ctr
			// with the mount's root stripped.
			sub := func() string { return strings.TrimPrefix(ctr, row.root) }
			for i, m := range row.mounts {
				fmt.Fprintf(&mi, "%d 23 0:%d %s %s rw,nosuid,nodev,noexec,relatime shared:%d - %s cgroup %s\n", 30+i,
					26+i, cmp.Or(row.root, "/"), point(m), 4+i, m.fstype, m.super)
				if !row.noDir {
					if err := os.MkdirAll(filepath.Join(point(m), sub()), 0o755); err != nil {
						t.Fatal(err)
					}
				}
			}
			old := readCgroupFile
			readCgroupFile = func(name string) ([]byte, error) {
				switch name {
				case "/proc/self/mountinfo":
					return []byte(mi.String()), nil
				case "/proc/4242/cgroup":
					return []byte(strings.Join(row.lines, "\n") + "\n"), nil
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
					t.Errorf("containerCgroups: %v, lines %q; want a refusal naming %q", err, lines, row.refused)
				}
				if row.refusedAlso != "" && (err == nil || !strings.Contains(err.Error(), row.refusedAlso)) {
					t.Errorf("the refusal %v does not say %q", err, row.refusedAlso)
				}
				if row.refusedAlso != "" && (len(lines) != 0 || len(dirs) != 0) {
					t.Errorf("a refusal returned lines %q and %d dirs", lines, len(dirs))
				}
				if row.noDir && (err == nil || !strings.Contains(err.Error(), filepath.Join(base, "sys/fs/cgroup", ctr))) {
					t.Errorf("the refusal %v does not name the path", err)
				}
				if fdsAfter, _ := rawFds(); !slices.Equal(fdsAfter, fdsBefore) {
					t.Errorf("descriptors %v after the refusal, %v before", fdsAfter, fdsBefore)
				}
				return
			}
			if err != nil {
				t.Fatalf("containerCgroups: %v", err)
			}
			if !slices.Equal(lines, row.wantLines) || len(dirs) != len(lines) {
				t.Fatalf("lines %q with %d dirs; want %q", lines, len(dirs), row.wantLines)
			}
			for i, l := range lines {
				// lines[i] and dirs[i] match pairwise: the hierarchy of line i.
				var want string
				ctrls := strings.SplitN(l, ":", 3)[1]
				for _, m := range row.mounts {
					switch {
					case ctrls == "" && m.fstype == "cgroup2",
						ctrls != "" && m.fstype == "cgroup" && strings.Contains(","+m.super+",", ","+ctrls+","):
						want = filepath.Join(point(m), sub())
					}
				}
				var got, exp unix.Stat_t
				if err := errors.Join(unix.Fstat(int(dirs[i].Fd()), &got), unix.Stat(want, &exp)); err != nil {
					t.Fatal(err)
				}
				if got.Dev != exp.Dev || got.Ino != exp.Ino {
					t.Errorf("line %q: its directory is not %s", l, want)
				}
			}
			if row.name == "v1 on systemd" && !slices.Contains(lines, "12:devices:"+ctr) {
				t.Error("the devices line is not selected: the device rules would not apply on v1")
			}
		})
	}
}

// sleepChild starts `sleep 30`, the test's own child, so that its
// namespace and cgroup files open without root; t.Cleanup kills it.
func sleepChild(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill() // it may be gone already
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

// standInRig is TC-129's: the fake Engine reports the PID of a sleep child
// of the test, with profile as its AppArmorProfile, and shadowExe is the
// stand-in.
func standInRig(t *testing.T, profile string) (*dshadowRig, string) {
	t.Helper()
	f := newFakeEngine(t)
	f.start()
	pid := sleepChild(t)
	f.setInspectEdit(func(m map[string]any) {
		editInspectState(m, func(st *container.State) { st.Pid = pid })
		m["AppArmorProfile"], m["ProcessLabel"] = profile, ""
	})
	standIn := shadowStandIn(t, "standin")
	useShadowExe(t, standIn)
	r := &dshadowRig{f: f, test: 30 * time.Second, log: &syncBuffer{}, fc: &fakeContainer{includeDir: t.TempDir()}}
	return r, standIn
}

// capturedStandIn reads what the stand-in captured in dir.
func capturedStandIn(t *testing.T, dir string) (shadowInput, []string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "captured-shadow.json"))
	if err != nil {
		t.Fatalf("the stand-in captured no shadow.json: %v", err)
	}
	var in shadowInput
	if err := decodeStrict(b, &in); err != nil {
		t.Fatal(err)
	}
	fds, err := os.ReadFile(filepath.Join(dir, "captured-fds.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return in, strings.Split(strings.TrimSpace(string(fds)), "\n")
}

// nginx-docker-runtime TC-129: The inspect's AppArmorProfile is staged into shadow.json as
// appArmor, with unconfined and empty staged as none
// Owner WI 5.3. Type: integration (T0-linux). Requirements: FR-11 (D-13, A-46).
func TestDockerShadowAppArmorStaged(t *testing.T) {
	for _, c := range []struct{ profile, want string }{
		{"docker-default", "docker-default"}, {"unconfined", ""}, {"", ""},
		{"nexus-custom-profile", "nexus-custom-profile"},
	} {
		t.Run("profile "+c.profile, func(t *testing.T) {
			r, _ := standInRig(t, c.profile)
			s, _ := r.tester(t)
			_, err := s.Test(shadowTestCtx(t), "c.conf", candidateFile(t, validSite))
			if err == nil || err.Error() != "the shadow test could not run: captured" {
				t.Errorf("Test: %v; want the stand-in's could-not-run", err)
			}
			in, fds := capturedStandIn(t, s.dir)
			if in.Docker == nil || in.Docker.AppArmor != c.want {
				t.Errorf("staged docker member %+v; want appArmor %q", in.Docker, c.want)
			}
			raw, _ := os.ReadFile(filepath.Join(s.dir, "captured-shadow.json"))
			if c.want == "" && bytes.Contains(raw, []byte(`"appArmor"`)) {
				t.Errorf("shadow.json has an appArmor key for %q: %s", c.profile, raw)
			}
			var want []string
			want = append(want, "3 fifo")
			for fd := shadowNSFd; fd < shadowCgroupFd; fd++ {
				want = append(want, strconv.Itoa(fd)+" nsfs")
			}
			for i := range in.Docker.Cgroups {
				want = append(want, strconv.Itoa(shadowCgroupFd+i)+" dir")
			}
			want = append(want, "pdeathsig "+strconv.Itoa(int(syscall.SIGTERM)))
			if !slices.Equal(fds, want) {
				t.Errorf("the stand-in saw %q; want %q", fds, want)
			}
			stageClean(t, s.dir)
		})
	}
}

// nginx-docker-runtime TC-130: The container's device rules deny the shadow nginx a host block
// device that the same node opens from outside the cgroup
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, CON-6 (D-13, A-45; review F27).
func TestDockerShadowBlockDeviceDenied(t *testing.T) {
	requireShadowRoot(t)
	if firstBlockDev(t) == "" {
		t.Skip("the host has no entry in /sys/class/block: no block node to deny")
	}
	for _, c := range []struct {
		name string
		deny bool
		want string
	}{{"device-deny", true, "EPERM"}, {"no-deny", false, "ok"}} {
		t.Run(c.name, func(t *testing.T) {
			r := newDShadowRig(t, fakeOptions{caps: "docker-default", deviceDeny: c.deny, probe: true})
			if got := r.probeWhatIf(t)["blk_open"]; got != c.want {
				t.Errorf("blk_open %s; want %s", got, c.want)
			}
			// Step 2: the same node opens from outside the fake's cgroup.
			fd, err := unix.Open(fmt.Sprintf("/proc/%d/root/dev/nexus-blk", r.fc.pid), unix.O_RDONLY|unix.O_CLOEXEC, 0)
			if err != nil {
				t.Errorf("opening the node from outside the fake's cgroup: %v; want it to open", err)
			} else {
				_ = unix.Close(fd)
			}
			if !c.deny {
				return
			}
			// Step 3: the no-cgroup control opens it, and is reported.
			useShadowExe(t, shadowStandIn(t, "control:no-cgroup"))
			kv := r.probeWhatIf(t)
			if kv["blk_open"] != "ok" || !slices.Contains(props(checkConfinement(kv, r.fc)), "P6") {
				t.Errorf("the no-cgroup control: blk_open %s, properties %v; want ok and P6 reported", kv["blk_open"],
					props(checkConfinement(kv, r.fc)))
			}
		})
	}
}

// sysProcAttr is the fields of the &syscall.SysProcAttr{…} literal in the
// function name (a method of any receiver) of src, rendered.
func sysProcAttr(src []byte, name string) (map[string]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "src.go", src, 0)
	if err != nil {
		return nil, err
	}
	var out map[string]string
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != name || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			cl, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			sel, ok := cl.Type.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "SysProcAttr" {
				return true
			}
			out = map[string]string{}
			for _, e := range cl.Elts {
				kv, ok := e.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				var b bytes.Buffer
				_ = printer.Fprint(&b, fset, kv.Value)
				out[kv.Key.(*ast.Ident).Name] = b.String()
			}
			return false
		})
	}
	if out == nil {
		return nil, fmt.Errorf("no SysProcAttr literal in %s", name)
	}
	return out, nil
}

// startOrder lists, in source order, the calls to runtime.LockOSThread,
// <x>.Start, reapGroup and runtime.UnlockOSThread in the function of src
// that calls Start; a deferred call is listed at the function's end.
func startOrder(src []byte) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "src.go", src, 0)
	if err != nil {
		return nil, err
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		var calls, deferred []string
		hasStart := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			list := &calls
			var call *ast.CallExpr
			switch x := n.(type) {
			case *ast.DeferStmt:
				list, call = &deferred, x.Call
			case *ast.CallExpr:
				call = x
			default:
				return true
			}
			name := ""
			switch fun := call.Fun.(type) {
			case *ast.SelectorExpr:
				if id, ok := fun.X.(*ast.Ident); ok && id.Name == "runtime" &&
					(fun.Sel.Name == "LockOSThread" || fun.Sel.Name == "UnlockOSThread") {
					name = "runtime." + fun.Sel.Name
				} else if fun.Sel.Name == "Start" {
					name, hasStart = "Start", true
				}
			case *ast.Ident:
				if fun.Name == "reapGroup" {
					name = "reapGroup"
				}
			}
			if name != "" {
				*list = append(*list, name)
			}
			_, isDefer := n.(*ast.DeferStmt)
			return !isDefer
		})
		if hasStart {
			return append(calls, deferred...), nil
		}
	}
	return nil, errors.New("no function calls Start")
}

// sysProcAttrProblems checks TC-131's source half: the host literal of
// shadowBin.run is base's, with no Pdeathsig; the docker literal of
// dockerShadow.command has Setpgid and Pdeathsig SIGTERM and no
// Unshareflags; and the docker child's thread is locked before Start and
// unlocked only after reapGroup.
func sysProcAttrProblems(host, base, docker []byte) []string {
	var p []string
	h, err := sysProcAttr(host, "run")
	if err != nil {
		return []string{"shadow_linux.go: " + err.Error()}
	}
	if base != nil {
		b, err := sysProcAttr(base, "run")
		if err != nil {
			return []string{"the base shadow_linux.go: " + err.Error()}
		}
		if !maps.Equal(h, b) {
			p = append(p, fmt.Sprintf("the host SysProcAttr literal is %v, the base's %v (NFR-1)", h, b))
		}
	}
	if want := map[string]string{"Setpgid": "true", "Unshareflags": "syscall.CLONE_NEWNS"}; !maps.Equal(h, want) {
		p = append(p, fmt.Sprintf("the host SysProcAttr literal is %v, want %v and no Pdeathsig", h, want))
	}
	d, err := sysProcAttr(docker, "command")
	if err != nil {
		return append(p, "dockershadow_linux.go: "+err.Error())
	}
	if want := map[string]string{"Setpgid": "true", "Pdeathsig": "syscall.SIGTERM"}; !maps.Equal(d, want) {
		p = append(p, fmt.Sprintf("the docker SysProcAttr literal is %v, want %v (Pdeathsig SIGTERM, A-50)", d, want))
	}
	order, err := startOrder(docker)
	if err != nil {
		return append(p, "dockershadow_linux.go: "+err.Error())
	}
	lock, start, reap := slices.Index(order, "runtime.LockOSThread"), slices.Index(order, "Start"),
		slices.Index(order, "reapGroup")
	unlock := slices.Index(order, "runtime.UnlockOSThread")
	switch {
	case lock < 0 || lock > start:
		p = append(p, fmt.Sprintf("the docker child's Start is not preceded by runtime.LockOSThread: %q", order))
	case reap < 0 || (unlock >= 0 && unlock < reap):
		p = append(p, fmt.Sprintf("the docker child's thread is unlocked before reapGroup returns: %q", order))
	}
	return p
}

// nginx-docker-runtime TC-131: Host mode's shadow child keeps its SysProcAttr: no Pdeathsig; docker
// mode's has Pdeathsig SIGTERM, set from a thread that lives as long as the child
// Owner WI 5.3. Type: integration (T0-root). Requirements: NFR-1, FR-11 (D-13, A-48, A-50; the A-50 decision "Add the fallback", 2026-11-30).
func TestHostShadowSysProcAttrUnchanged(t *testing.T) {
	t.Run("source", func(t *testing.T) {
		host, herr := os.ReadFile("shadow_linux.go")
		docker, derr := os.ReadFile("dockershadow_linux.go")
		if herr != nil || derr != nil {
			skipUnlessRequired(t, requireSourcesEnv, "the package source is not beside the test binary: %v",
				errors.Join(herr, derr))
		}
		base, err := exec.Command("git", "show", "7484c04a14c857115a306e81d3ba3e1fd8ef489d:internal/providers/nginx/shadow_linux.go").Output()
		if err != nil {
			logUnlessRequired(t, requireGitBaseEnv, "the base shadow_linux.go is unavailable (%v): the base "+
				"comparison is not made", err)
			base = nil
		}
		for _, q := range sysProcAttrProblems(host, base, docker) {
			t.Error(q)
		}
		// Step 4: each planted copy is reported.
		for _, pl := range []struct {
			name, file, old, new, want string
		}{
			{"host Pdeathsig", "host", "Setpgid: true, Unshareflags: syscall.CLONE_NEWNS}",
				"Setpgid: true, Unshareflags: syscall.CLONE_NEWNS, Pdeathsig: syscall.SIGTERM}", "host SysProcAttr"},
			{"docker without Pdeathsig", "docker", "Setpgid: true, Pdeathsig: syscall.SIGTERM}", "Setpgid: true}",
				"docker SysProcAttr"},
			{"docker SIGKILL", "docker", "Pdeathsig: syscall.SIGTERM}", "Pdeathsig: syscall.SIGKILL}", "docker SysProcAttr"},
			{"no lock", "docker", "runtime.LockOSThread()\n\tdefer runtime.UnlockOSThread()\n\tcmd := s.command(",
				"defer runtime.UnlockOSThread()\n\tcmd := s.command(", "LockOSThread"},
		} {
			h, d := host, docker
			src := &d
			if pl.file == "host" {
				src = &h
			}
			if !bytes.Contains(*src, []byte(pl.old)) {
				t.Errorf("%s: the shipped source has no %q to plant over", pl.name, pl.old)
				continue
			}
			*src = bytes.Replace(*src, []byte(pl.old), []byte(pl.new), 1)
			if q := strings.Join(sysProcAttrProblems(h, nil, d), "\n"); !strings.Contains(q, pl.want) {
				t.Errorf("planted %s: reported %q, want a problem naming %s", pl.name, q, pl.want)
			}
		}
	})
	t.Run("behaviour", func(t *testing.T) {
		requireShadowRoot(t)
		pdeath := func(t *testing.T, dir string) string {
			t.Helper()
			_, fds := capturedStandIn(t, dir)
			return fds[len(fds)-1]
		}
		r, _ := standInRig(t, "")
		s, _ := r.tester(t)
		if _, err := s.Test(shadowTestCtx(t), "c.conf", candidateFile(t, validSite)); err == nil {
			t.Error("the docker shadow with the stand-in did not fail")
		}
		if got := pdeath(t, s.dir); got != "pdeathsig 15" {
			t.Errorf("the docker child's death signal: %s; want pdeathsig 15", got)
		}
		in := r.helper(t).input(actionAdd)
		in.Nginx = "/nonexistent/nginx"
		dir := t.TempDir()
		host := newShadowTester(dir, in, io.Discard)
		if _, ok := host.(shadowBin); !ok {
			t.Fatalf("newShadowTester gave %T, want shadowBin", host)
		}
		if _, err := host.Test(shadowTestCtx(t), "c.conf", candidateFile(t, validSite)); err == nil {
			t.Error("the host shadow with the stand-in did not fail")
		}
		if got := pdeath(t, dir); got != "pdeathsig 0" {
			t.Errorf("the host child's death signal: %s; want pdeathsig 0 (NFR-1)", got)
		}
	})
}

// nginx-docker-runtime TC-ERR41: A container with an SELinux label is refused with nothing started
// Owner WI 5.3. Type: integration (T0-linux). Requirements: FR-11 (D-13, A-49).
func TestDockerShadowSELinuxRefused(t *testing.T) {
	const label = "system_u:system_r:svirt_lxc_net_t:s0:c1,c2"
	r, standIn := standInRig(t, "")
	hr := newHelperRig(t)
	setIncludeDirUID(t, uint32(os.Getuid()))
	setManagedUID(t, uint32(os.Getuid()))
	setManagedGID(t, uint32(os.Getgid()))
	r.f, r.fc.includeDir = hr.f, hr.inc
	hr.f.start()
	pid := sleepChild(t)
	labelled := func(l string) {
		hr.f.setInspectEdit(func(m map[string]any) {
			editInspectState(m, func(st *container.State) { st.Pid = pid })
			m["AppArmorProfile"], m["ProcessLabel"] = "", l
		})
	}
	labelled(label)
	writeTree(t, hr.inc, map[string]string{"b.conf.disabled": validSite})
	var reads atomic.Int32
	old := readCgroupFile
	readCgroupFile = func(name string) ([]byte, error) { reads.Add(1); return old(name) }
	t.Cleanup(func() { readCgroupFile = old })
	before := treeHashes(t, hr.inc)
	names := func() []string {
		ents, _ := os.ReadDir(hr.inc)
		var out []string
		for _, e := range ents {
			out = append(out, e.Name())
		}
		return out
	}
	namesBefore := names()
	want := "container nginx runs with the SELinux label " + label + "; the docker shadow test does not apply " +
		"SELinux labels; nothing was tested"
	enabled := true
	sum := sha256.Sum256([]byte(validSite))
	fdsBefore := fdTargets(t)
	for _, step := range []struct {
		name, action string
		edit         func(*helperInput)
		content      string
	}{
		{"1 whatIf add", actionAdd, func(in *helperInput) { in.Name, in.Create, in.Enabled, in.WhatIf = "c", true, &enabled, true },
			validSite},
		{"2 update disabled", actionUpdate, func(in *helperInput) { in.Name, in.IfMatch = "b", hex.EncodeToString(sum[:]) },
			validSite + "# b\n"},
	} {
		run := hr.run(step.action, step.edit, []byte(step.content))
		if d := run.failed(t, problem.DependencyUnavailable); !strings.Contains(d, want) {
			t.Errorf("step %s: detail %q; want it to say %q", step.name, d, want)
		}
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("containerCgroups read %d files; want none", n)
	}
	if ran := standInRan(standIn); len(ran) != 0 {
		t.Errorf("the shadow child was started: %q", ran)
	}
	if after := fdTargets(t); len(after) != len(fdsBefore) {
		t.Errorf("descriptors before %v, after %v", fdsBefore, after)
	}
	if after := treeHashes(t, hr.inc); !maps.Equal(after, before) {
		t.Errorf("includeDir changed: %v, was %v", after, before)
	}
	if got := names(); !slices.Equal(got, namesBefore) {
		t.Errorf("includeDir holds %q, held %q: a backup or temporary file remains", got, namesBefore)
	}
	if m := hr.f.mutating(); len(m) != 0 {
		t.Errorf("mutating Engine calls: %+v", m)
	}
	// Step 3: without the label, the same test reaches the stand-in.
	labelled("")
	s, _ := r.tester(t)
	if _, err := s.Test(shadowTestCtx(t), "c.conf", candidateFile(t, validSite)); err == nil ||
		err.Error() != "the shadow test could not run: captured" {
		t.Errorf("without a label: %v; want the stand-in's could-not-run", err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "captured-shadow.json")); err != nil {
		t.Errorf("without a label the stand-in did not run: %v", err)
	}
}

// nginx-docker-runtime TC-ERR42: A container stopped mid-test ends the shadow test as
// could-not-run, with nothing left
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11 (D-13, A-48).
func TestDockerShadowContainerStoppedMidTest(t *testing.T) {
	requireShadowRoot(t)
	r := newDShadowRig(t, fakeOptions{caps: "docker-default",
		controls: map[string]any{"blockFifo": "/tmp/nexus-block", "blockCount": 1}})
	fc := r.fc
	if err := unix.Mkfifo(filepath.Join(fc.rootfs, "tmp/nexus-block"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The control process: in the fake's mount namespace but the host's PID
	// namespace, the D-12-era posture.
	var nsf []*os.File
	for _, ns := range []string{"mnt", "net", "uts", "ipc", "pid"} {
		f, err := os.Open(fc.nsPath(ns))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		nsf = append(nsf, f)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var ctlOut syncBuffer
	ctl := exec.Command(exe, "-test.run=^$")
	ctl.Env = append(os.Environ(), joinSleepEnv+"=1")
	ctl.ExtraFiles = nsf
	ctl.Stdout, ctl.Stderr = &ctlOut, &ctlOut
	if err := ctl.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = ctl.Process.Kill() // ended here, whatever the case found
		_ = ctl.Wait()
	})
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(ctlOut.String(), "joined") {
		if time.Now().After(deadline) {
			t.Fatalf("the control process did not join: %s", ctlOut.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	before, hostBefore := treeHashes(t, fc.includeDir), hostMountinfoHash(t)

	type result struct {
		out TestOutput
		err error
	}
	done := make(chan result, 1)
	s, _ := r.tester(t)
	cand := candidateFile(t, validSite)
	go func() {
		out, err := s.Test(context.Background(), "c.conf", cand)
		done <- result{out, err}
	}()
	nginx, child := waitForShadowNginx(t, fc, os.Getpid())
	if err := syscall.Kill(fc.pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	killed := time.Now()
	res := <-done
	took := time.Since(killed)
	if res.err == nil || !(strings.Contains(res.err.Error(), "the shadow test could not run: the shadow nginx -t was "+
		"killed by signal") || strings.Contains(res.err.Error(), "did not finish")) {
		t.Errorf("Test: %+v, %v; want could-not-run, killed by signal", res.out, res.err)
	}
	if took > 2*time.Second+boundSlack {
		t.Errorf("the result came %s after the kill; want at most %s", took, 2*time.Second+boundSlack)
	}
	if pidAlive(nginx) {
		t.Errorf("the forked nginx %d is alive", nginx)
	}
	if c := shadowChildPids(os.Getpid()); len(c) != 0 || pidAlive(child) {
		t.Errorf("shadow-test processes remain: %v (child %d alive %v)", c, child, pidAlive(child))
	}
	if got := treeHashes(t, fc.includeDir); !maps.Equal(got, before) {
		t.Error("includeDir changed")
	}
	if hostMountinfoHash(t) != hostBefore {
		t.Error("the host's mount table changed")
	}
	if !pidAlive(ctl.Process.Pid) {
		t.Error("the control process died with the fake's init: the case cannot tell the PID namespace's kill apart")
	}
}

// nginx-docker-runtime TC-133: The shadow child killed mid-test while the helper lives: reapGroup
// kills the forked nginx at once
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, NFR-2 (D-13, A-48; Replanning (spike, WI 1.4)).
func TestDockerShadowChildKilledMidTest(t *testing.T) {
	requireShadowRoot(t)
	t.Run("reapGroup", func(t *testing.T) {
		r := newDShadowRig(t, fakeOptions{caps: "docker-default"})
		r.test = 10 * time.Second
		s, _ := r.tester(t)
		w := s.command(context.Background(), nil).WaitDelay
		fakeBefore, incBefore := r.fc.mountinfo(t), treeHashes(t, r.fc.includeDir)
		type result struct {
			out TestOutput
			err error
		}
		done := make(chan result, 1)
		cand := candidateFile(t, hangSite)
		go func() {
			out, err := s.Test(context.Background(), "c.conf", cand)
			done <- result{out, err}
		}()
		nginx, child := waitForShadowNginx(t, r.fc, os.Getpid())
		if err := syscall.Kill(child, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		killed := time.Now()
		res := <-done
		took := time.Since(killed)
		if res.err == nil || !(strings.Contains(res.err.Error(), "could not run") ||
			strings.Contains(res.err.Error(), "did not finish")) {
			t.Errorf("Test: %+v, %v; want could not run or did not finish, and no verdict", res.out, res.err)
		}
		if took >= boundSlack || took >= w {
			t.Errorf("the result came %s after the kill; want within %s and before WaitDelay %s", took, boundSlack, w)
		}
		if pidAlive(nginx) {
			t.Errorf("the forked nginx %d is alive", nginx)
		}
		if !reaped(child) {
			t.Errorf("the shadow child %d is not reaped", child)
		}
		for _, p := range r.fc.onlyInit() {
			t.Error(p)
		}
		if got := r.fc.mountinfo(t); got != fakeBefore {
			t.Error("the fake's mount table changed")
		}
		if got := treeHashes(t, r.fc.includeDir); !maps.Equal(got, incBefore) {
			t.Error("includeDir changed")
		}
	})

	t.Run("plain-wait", func(t *testing.T) {
		// Negative control: the same start, waited with cmd.Wait() alone.
		setSubreaper(t)
		r := newDShadowRig(t, fakeOptions{caps: "docker-default"})
		s, _ := r.tester(t)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		d, files, err := s.prepare(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.stage("c.conf", candidateFile(t, hangSite), &d); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.cleanup() })
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer pr.Close()
		cmd := s.command(ctx, append([]*os.File{pw}, files...))
		out := &capWriter{max: TestOutputCap}
		cmd.Stdout, cmd.Stderr = out, out
		err = cmd.Start()
		pw.Close()
		closeFiles(files)
		if err != nil {
			t.Fatal(err)
		}
		nginx, child := waitForShadowNginx(t, r.fc, os.Getpid())
		if err := syscall.Kill(child, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		killed := time.Now()
		werr := cmd.Wait()
		took := time.Since(killed)
		if took < cmd.WaitDelay {
			t.Errorf("cmd.Wait returned %s after the kill (%v); want no earlier than WaitDelay %s", took, werr,
				cmd.WaitDelay)
		}
		l, _ := os.Readlink(fmt.Sprintf("/proc/%d/ns/pid", nginx))
		if !pidAlive(nginx) || l != r.fc.nsPID {
			t.Errorf("after cmd.Wait the forked nginx %d is not alive in the fake's PID namespace (ns %s)", nginx, l)
		}
		_ = syscall.Kill(nginx, syscall.SIGKILL) // the control leaves it: the test ends it
		if _, ok := waitPid(nginx, 5*time.Second); !ok {
			t.Errorf("the forked nginx %d was not adopted and reaped by the test", nginx)
		}
	})
}

// shadowHelperEnv makes a re-exec of the test binary TC-134's helper: it
// runs dockerShadow.Test as runAction does, from the job in the named file.
const shadowHelperEnv = "NEXUS_SHADOW_HELPER"

// shadowHelperJob is the helper re-exec's job.
type shadowHelperJob struct {
	Input     helperInput `json:"input"`
	Dir       string      `json:"dir"`
	Candidate string      `json:"candidate"`
	Exe       string      `json:"exe"`
}

// shadowHelperMain is TC-134's helper: newDockerEnv on the fake Engine's
// socket, newDockerShadowTester, then Test. It exits 0 with a verdict.
func shadowHelperMain(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	var job shadowHelperJob
	if err := json.Unmarshal(b, &job); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	shadowExe = job.Exe
	e, err := newDockerEnv(job.Input, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer e.docker.close()
	out, err := newDockerShadowTester(job.Dir, job.Input, os.Stderr, e.docker).Test(context.Background(), "c.conf",
		job.Candidate)
	fmt.Fprintf(os.Stderr, "helper: %+v, %v\n", out, err)
	if err != nil {
		return 1
	}
	return 0
}

// nginx-docker-runtime TC-134: The helper killed without a SIGTERM: the child's SIGTERM guard
// kills and reaps the forked nginx; without the guard, or with the child killed at the same time,
// nginx is left to a host-namespace reaper, never the fake init
// Owner WI 5.3. Type: integration (T0-root). Requirements: FR-11, NFR-2 (D-13, A-42 item 5, A-48, A-50; the A-50 decision "Add the fallback", 2026-11-30).
func TestDockerShadowHelperKilled(t *testing.T) {
	requireShadowRoot(t)
	killBound := time.Second + boundSlack
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// run starts the helper re-exec, waits for the forked nginx, and kills
	// the helper as the subtest says; it returns nginx's and the child's
	// host PIDs once the helper is reaped.
	run := func(t *testing.T, r *dshadowRig, childExe string, residual bool) (nginx, child int) {
		t.Helper()
		in := r.helper(t).input(actionAdd)
		in.Settings.TestTimeout = 30 * time.Second
		dir := filepath.Join(t.TempDir(), "op")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		job, err := json.Marshal(shadowHelperJob{Input: in, Dir: dir, Candidate: candidateFile(t, hangSite), Exe: childExe})
		if err != nil {
			t.Fatal(err)
		}
		jobPath := filepath.Join(t.TempDir(), "job.json")
		if err := os.WriteFile(jobPath, job, 0o600); err != nil {
			t.Fatal(err)
		}
		var hout syncBuffer
		h := exec.Command(exe, "-test.run=^$")
		h.Env = append(os.Environ(), shadowHelperEnv+"="+jobPath)
		h.Stdout, h.Stderr = &hout, &hout
		if err := h.Start(); err != nil {
			t.Fatal(err)
		}
		// A failure below must not leave the helper, or a stopped child, behind
		// (CR-19). The helper's calls go through os.Process and are harmless
		// after the normal path. The child is a bare PID that the test may have
		// reaped, so it is killed only if it is still the process found (CR-23:
		// the same start time).
		var childStart string
		t.Cleanup(func() {
			_ = h.Process.Kill()
			_ = h.Wait()
			if st, err := statStartTime(child); child > 0 && childStart != "" && err == nil && st == childStart {
				_ = syscall.Kill(child, syscall.SIGKILL)
			}
		})
		nginx, child = waitForShadowNginx(t, r.fc, h.Process.Pid)
		childStart, _ = statStartTime(child)
		if residual {
			if err := syscall.Kill(child, syscall.SIGSTOP); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = h.Wait() // killed: its error is the SIGKILL
		if residual {
			if err := syscall.Kill(child, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("helper output:\n%s", hout.String())
		return nginx, child
	}
	// leftToHost checks the A-50 residual: nginx alive after killBound, a
	// child of the test (a host-namespace process), never of the fake init,
	// in the fake's PID namespace and cgroup; the fake init's death kills it.
	leftToHost := func(t *testing.T, r *dshadowRig, nginx int) {
		t.Helper()
		time.Sleep(killBound)
		if !pidAlive(nginx) {
			t.Fatalf("the forked nginx %d is gone after %s; the control must leave it", nginx, killBound)
		}
		if pp := procField(nginx, "PPid"); pp != strconv.Itoa(os.Getpid()) || pp == strconv.Itoa(r.fc.pid) {
			t.Errorf("the forked nginx's host PPid is %s; want the test's %d, never the fake init's %d", pp, os.Getpid(),
				r.fc.pid)
		}
		if l, _ := os.Readlink(fmt.Sprintf("/proc/%d/ns/pid", nginx)); l != r.fc.nsPID {
			t.Errorf("the forked nginx's ns/pid is %s, want the fake's %s", l, r.fc.nsPID)
		}
		cg, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", nginx))
		if got := strings.Split(strings.TrimSpace(string(cg)), "\n"); !slices.Equal(got, r.fc.cgroupLines) {
			t.Errorf("the forked nginx's cgroup is %q, want the fake's %q", got, r.fc.cgroupLines)
		}
		if err := syscall.Kill(r.fc.pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		ws, ok := waitPid(nginx, 5*time.Second)
		if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
			t.Errorf("the forked nginx after the fake init's death: %v (reaped %v); want killed by SIGKILL", ws, ok)
		}
	}

	t.Run("guard", func(t *testing.T) {
		setSubreaper(t)
		r := newDShadowRig(t, fakeOptions{caps: "docker-default"})
		fakeBefore, incBefore := r.fc.mountinfo(t), treeHashes(t, r.fc.includeDir)
		nginx, child := run(t, r, r.exe, false)
		ws, ok := waitPid(child, killBound)
		if !ok || !ws.Exited() || ws.ExitStatus() != shadowTermExit {
			t.Errorf("the shadow child: %v (reaped %v); want WIFEXITED with status %d (its SIGTERM guard ran)", ws, ok,
				shadowTermExit)
		}
		if pidAlive(nginx) {
			t.Errorf("the forked nginx %d is alive after %s", nginx, killBound)
		}
		if !reaped(nginx) {
			t.Errorf("the forked nginx %d was handed to the test; want it reaped by the child", nginx)
		}
		for _, p := range r.fc.onlyInit() {
			t.Error(p)
		}
		if got := r.fc.mountinfo(t); got != fakeBefore {
			t.Error("the fake's mount table changed")
		}
		if got := treeHashes(t, r.fc.includeDir); !maps.Equal(got, incBefore) {
			t.Error("includeDir changed")
		}
	})

	t.Run("no-term-guard", func(t *testing.T) {
		setSubreaper(t)
		r := newDShadowRig(t, fakeOptions{caps: "docker-default"})
		nginx, child := run(t, r, shadowStandIn(t, "control:no-term-guard"), false)
		ws, ok := waitPid(child, killBound)
		if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
			t.Errorf("the shadow child without the guard: %v (reaped %v); want killed by SIGTERM", ws, ok)
		}
		leftToHost(t, r, nginx)
	})

	t.Run("residual", func(t *testing.T) {
		setSubreaper(t)
		r := newDShadowRig(t, fakeOptions{caps: "docker-default"})
		nginx, child := run(t, r, r.exe, true)
		ws, ok := waitPid(child, killBound)
		if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
			t.Errorf("the stopped shadow child: %v (reaped %v); want killed by SIGKILL", ws, ok)
		}
		leftToHost(t, r, nginx)
	})
}

// nginx-docker-runtime TC-135: reapGroup kills a grandchild left in the child's process group,
// where a plain cmd.Wait waits out WaitDelay and leaves it running
// Owner WI 5.3. Type: integration (T0-linux). Requirements: FR-11, NFR-2 (A-48; Replanning (spike, WI 1.4)).
//
// The test is the child subreaper, so a killed sleep is its zombie to reap,
// not another reaper's, and kill(-pgid, 0) then reads ESRCH.
func TestReapGroup(t *testing.T) {
	setSubreaper(t)
	start := func(t *testing.T, script string) (*exec.Cmd, *bytes.Buffer) {
		t.Helper()
		var out bytes.Buffer
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Stdout = &out
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.WaitDelay = 2 * time.Second
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd, &out
	}
	sleepGone := func(t *testing.T, pid, pgid int) {
		t.Helper()
		deadline := time.Now().Add(boundSlack)
		for {
			var ws syscall.WaitStatus
			got, err := syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)
			if (err == nil && got == pid) || errors.Is(err, syscall.ECHILD) && !pidAlive(pid) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the sleep %d is still alive %s after reapGroup", pid, boundSlack)
			}
			time.Sleep(5 * time.Millisecond)
		}
		if err := syscall.Kill(-pgid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Errorf("kill(-%d, 0): %v; want ESRCH", pgid, err)
		}
	}
	sleepPid := func(t *testing.T, out *bytes.Buffer) int {
		t.Helper()
		n, err := strconv.Atoi(strings.TrimSpace(out.String()))
		if err != nil {
			t.Fatalf("the sleep's PID %q: %v", out.String(), err)
		}
		return n
	}
	for _, row := range []struct {
		name, script string
		sleep        bool
		check        func(t *testing.T, err error)
	}{
		{"grandchild", "sleep 30 & echo $!; exit 0", true, func(t *testing.T, err error) {
			if err != nil {
				t.Errorf("reapGroup: %v; want nil", err)
			}
		}},
		{"child signalled", "sleep 30 & echo $!; kill -KILL $$", true, func(t *testing.T, err error) {
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Errorf("reapGroup: %v; want the child's *exec.ExitError, signalled SIGKILL", err)
			}
		}},
		{"no grandchild", "exit 3", false, func(t *testing.T, err error) {
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != 3 || strings.Contains(err.Error(), "ESRCH") ||
				strings.Contains(err.Error(), "no such process") {
				t.Errorf("reapGroup: %v; want the *exec.ExitError with exit code 3, and no ESRCH", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			cmd, out := start(t, row.script)
			began := time.Now()
			err := reapGroup(cmd)
			if took := time.Since(began); took > time.Second {
				t.Errorf("reapGroup took %s; want within 1 s, before WaitDelay", took)
			}
			row.check(t, err)
			if cmd.ProcessState == nil || !reaped(cmd.Process.Pid) {
				t.Errorf("the child is not reaped")
			}
			if row.sleep {
				sleepGone(t, sleepPid(t, out), cmd.Process.Pid)
			}
		})
	}
	t.Run("plain-wait", func(t *testing.T) {
		cmd, out := start(t, "sleep 30 & echo $!; exit 0")
		began := time.Now()
		err := cmd.Wait()
		if took := time.Since(began); took < 2*time.Second || !errors.Is(err, exec.ErrWaitDelay) {
			t.Errorf("cmd.Wait: %v after %s; want exec.ErrWaitDelay no earlier than 2 s", err, took)
		}
		pid := sleepPid(t, out)
		if err := syscall.Kill(-cmd.Process.Pid, 0); err != nil || !pidAlive(pid) {
			t.Errorf("after cmd.Wait the sleep %d is not alive in the group (kill: %v)", pid, err)
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // the control leaves it: the test ends it
		sleepGone(t, pid, cmd.Process.Pid)
	})
}

// ---- WI 5.2's cases (TC-84, TC-122) ----

// nginx-docker-runtime TC-84: readShadowInput validates the docker member
// Owner WI 5.2. Type: unit. Requirements: FR-11 (D-13).
//
// Every row runs readShadowInput in a re-exec of the test binary
// (readShadowInputEnv, dispatched at the top of this test, as
// TestPidfdSignal re-execs itself), started with ExtraFiles so that fds 9
// onward are as the row says: readShadowInput checks them for a docker
// member, and the test process's own fds there are whatever it has open.
func TestReadShadowInputDocker(t *testing.T) {
	if dir := os.Getenv(readShadowInputEnv); dir != "" {
		readShadowInputChild(dir)
		return
	}
	base := validShadowDoc(t)
	src := base["docker"].(map[string]any)
	lines := func(n int) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = fmt.Sprintf("%d:name=nexus%d:/docker/placeholder", i+1, i)
		}
		return out
	}
	dirs := func(n int) []string { return slices.Repeat([]string{"dir"}, n) }
	type row struct {
		name  string
		edit  func(doc, docker map[string]any)
		fds   []string
		names string // the refusal names this; "" accepts
	}
	setD := func(k string, v any) func(_, d map[string]any) { return func(_, d map[string]any) { d[k] = v } }
	rows := []row{
		{"valid", func(_, _ map[string]any) {}, nil, ""},
		{"containerIncludeDir relative", setD("containerIncludeDir", "etc/nginx/conf.d"), nil, "containerIncludeDir"},
		{"containerIncludeDir not clean", setD("containerIncludeDir", "/etc/nginx/../x"), nil, "containerIncludeDir"},
		{"capLast -1", setD("capLast", -1), nil, "capLast"},
		{"capLast 64", setD("capLast", 64), nil, "capLast"},
		{"capLast 0", setD("capLast", 0), nil, ""},
		{"capLast 63", setD("capLast", 63), nil, ""},
		{"includeDir relative", func(doc, _ map[string]any) { doc["includeDir"] = "srv/conf.d" }, nil, "includeDir"},
		{"cgroups empty", setD("cgroups", []any{}), nil, "cgroups"},
		{"cgroups 17 lines", setD("cgroups", lines(17)), nil, "cgroups"},
		{"cgroups 1 line", setD("cgroups", lines(1)), dirs(1), ""},
		{"cgroups 16 lines", setD("cgroups", lines(16)), dirs(16), ""},
		{"cgroups line relative", setD("cgroups", []any{"0::relative"}), nil, "0::relative"},
		{"cgroups line not clean", setD("cgroups", []any{"0::/a/../b"}), nil, "0::/a/../b"},
		{"cgroups line of two fields", setD("cgroups", []any{"0:/x"}), nil, "0:/x"},
		{"cgroups line with a NUL", setD("cgroups", []any{"0::/a\x00b"}), nil, "NUL"},
		{"appArmor unconfined", setD("appArmor", "unconfined"), nil, "appArmor"},
		{"appArmor 256 bytes", setD("appArmor", strings.Repeat("a", 256)), nil, "appArmor"},
		{"appArmor with a newline", setD("appArmor", "docker-default\nexec x"), nil, "appArmor"},
		{"appArmor with a NUL", setD("appArmor", "docker\x00default"), nil, "appArmor"},
		{"appArmor empty", setD("appArmor", ""), nil, ""},
		{"appArmor 255 bytes", setD("appArmor", strings.Repeat("a", 255)), nil, ""},
		{"fds 9 and 10 directories", setD("cgroups", lines(2)), []string{"dir", "dir"}, ""},
		{"fd 10 not open", setD("cgroups", lines(2)), []string{"dir", "none"}, "fd 10"},
		{"fd 10 a regular file", setD("cgroups", lines(2)), []string{"dir", "file"}, "fd 10"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			doc := cloneDoc(base)
			r.edit(doc, doc["docker"].(map[string]any))
			fds := r.fds
			if fds == nil {
				fds = dirs(len(doc["docker"].(map[string]any)["cgroups"].([]any)))
			}
			in, msg := readInChild(t, doc, fds)
			switch {
			case r.names == "" && msg != "":
				t.Fatalf("refused: %s", msg)
			case r.names != "" && msg == "":
				t.Fatalf("accepted; want a refusal naming %q", r.names)
			case r.names != "" && !strings.Contains(msg, r.names):
				t.Fatalf("refused with %q, which does not name %q", msg, r.names)
			}
			if r.name == "fd 10 a regular file" && !strings.Contains(msg, "not a directory") {
				t.Errorf("refused with %q, want it to say not a directory", msg)
			}
			if r.name == "valid" {
				want := dockerShadowInput{ContainerIncludeDir: src["containerIncludeDir"].(string),
					CapBnd: src["capBnd"].(uint64), CapLast: src["capLast"].(int), AppArmor: "docker-default"}
				for _, l := range src["cgroups"].([]any) {
					want.Cgroups = append(want.Cgroups, l.(string))
				}
				if in.Docker == nil || !reflect.DeepEqual(*in.Docker, want) {
					t.Errorf("decoded docker %+v, want %+v", in.Docker, want)
				}
				checkShadowHostFields(t, in, base)
			}
		})
	}
	t.Run("no docker member", func(t *testing.T) {
		doc := cloneDoc(base)
		delete(doc, "docker")
		in, msg := readInChild(t, doc, nil)
		if msg != "" {
			t.Fatalf("refused: %s", msg)
		}
		if in.Docker != nil {
			t.Errorf("Docker is %+v, want nil: the host path", in.Docker)
		}
		checkShadowHostFields(t, in, base)
		dir := t.TempDir()
		b, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, shadowInputFile), b, 0o600); err != nil {
			t.Fatal(err)
		}
		if dockerShadowRequested(dir) {
			t.Error("dockerShadowRequested selects the docker path for a shadow.json with no docker member")
		}
		b, err = json.Marshal(base)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, shadowInputFile), b, 0o600); err != nil {
			t.Fatal(err)
		}
		if !dockerShadowRequested(dir) {
			t.Error("dockerShadowRequested does not select the docker path for a shadow.json with a docker member")
		}
	})
}

// nginx-docker-runtime TC-122: shadow.json's docker member carries exactly D-13's five fields, and
// an unknown field is refused
// Owner WI 5.2. Type: unit. Requirements: FR-11 (D-13).
func TestShadowInputDockerKeySet(t *testing.T) {
	base := validShadowDoc(t)
	src := base["docker"].(map[string]any)

	// Step 1: the wire keys.
	keys := func(d dockerShadowInput) []string {
		b, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return slices.Sorted(maps.Keys(m))
	}
	d := dockerShadowInput{ContainerIncludeDir: "/etc/nginx/conf.d", CapBnd: 1, CapLast: 40,
		Cgroups: []string{"0::/x"}, AppArmor: "docker-default"}
	if got, want := keys(d), []string{"appArmor", "capBnd", "capLast", "cgroups", "containerIncludeDir"}; !slices.Equal(got, want) {
		t.Errorf("dockerShadowInput's keys are %q, want %q", got, want)
	}
	d.AppArmor = ""
	if got, want := keys(d), []string{"capBnd", "capLast", "cgroups", "containerIncludeDir"}; !slices.Equal(got, want) {
		t.Errorf("with AppArmor empty the keys are %q, want %q (appArmor omitted)", got, want)
	}

	// Step 2: each variant through readShadowInput.
	nLines := len(src["cgroups"].([]any))
	fds := slices.Repeat([]string{"dir"}, nLines)
	in, msg := readInChild(t, base, fds)
	if msg != "" {
		t.Fatalf("the valid shadow.json is refused: %s", msg)
	}
	if in.Docker == nil || in.Docker.CapBnd != src["capBnd"].(uint64) {
		t.Errorf("capBnd decodes as %+v, want %#x (proc-master.txt's cap_bnd)", in.Docker, src["capBnd"])
	} else {
		var want []string
		for _, l := range src["cgroups"].([]any) {
			want = append(want, l.(string))
		}
		if !slices.Equal(in.Docker.Cgroups, want) {
			t.Errorf("cgroups decode as %q, want proc-master.txt's lines %q", in.Docker.Cgroups, want)
		}
	}
	for _, v := range []struct {
		name, key string
		value     any
	}{
		{"maskedPaths", "maskedPaths", []any{}},
		{"processLabel", "processLabel", "system_u:system_r:svirt_lxc_net_t:s0"},
		{"capBnd", "capBnd", fmt.Sprintf("%016x", src["capBnd"])},
		{"cgroups", "cgroups", src["cgroups"].([]any)[0]},
	} {
		doc := cloneDoc(base)
		doc["docker"].(map[string]any)[v.key] = v.value
		if _, msg := readInChild(t, doc, fds); !strings.Contains(msg, v.name) {
			t.Errorf("docker with %s %v: %q, want a refusal naming %s", v.key, v.value, msg, v.name)
		}
	}
	host := cloneDoc(base)
	delete(host, "docker")
	in, msg = readInChild(t, host, nil)
	if msg != "" || in.Docker != nil {
		t.Fatalf("host-mode shadow.json: %+v, %q; want the base fields and no docker member", in, msg)
	}
	checkShadowHostFields(t, in, base)
}

// readShadowInputEnv makes a re-exec of the test binary run readShadowInput
// on the directory it names and write the result there (TC-84, TC-122).
const readShadowInputEnv = "NEXUS_READ_SHADOW_INPUT"

// readShadowResult is what the re-exec writes: the input read, or the
// refusal.
type readShadowResult struct {
	In  shadowInput `json:"in"`
	Err string      `json:"err"`
}

// readShadowInputChild is the re-exec's body. It never returns.
func readShadowInputChild(dir string) {
	in, err := readShadowInput(dir)
	res := readShadowResult{In: in}
	if err != nil {
		res.Err = err.Error()
	}
	b, err := json.Marshal(res)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "result.json"), b, 0o600)
	}
	if err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

// readInChild writes doc as shadow.json and runs readShadowInput on it in a
// re-exec whose fds 3 to 8 are /dev/null and whose fds 9 onward are, in
// order, a directory ("dir"), a regular file ("file") or closed ("none").
// It returns the input read, or the refusal's text.
func readInChild(t *testing.T, doc map[string]any, fds []string) (shadowInput, string) {
	t.Helper()
	dir := t.TempDir()
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, shadowInputFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	open := func(p string) *os.File {
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var extra []*os.File
	for range shadowCgroupFd - shadowStatusFd {
		extra = append(extra, open(os.DevNull))
	}
	for _, k := range fds {
		switch k {
		case "dir":
			extra = append(extra, open(t.TempDir()))
		case "file":
			extra = append(extra, open(plain))
		default:
			extra = append(extra, nil) // closed in the re-exec
		}
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestReadShadowInputDocker$", "-test.count=1")
	// A race build sleeps a second at a zero exit (GORACE atexit_sleep_ms);
	// the re-exec runs no goroutine of its own to race.
	cmd.Env = append(os.Environ(), readShadowInputEnv+"="+dir,
		"GORACE="+strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
	cmd.ExtraFiles = extra
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the readShadowInput re-exec: %v\n%s", err, out)
	}
	b, err = os.ReadFile(filepath.Join(dir, "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var res readShadowResult
	if err := json.Unmarshal(b, &res); err != nil {
		t.Fatal(err)
	}
	return res.In, res.Err
}

// validShadowDoc is TC-84's valid docker shadow.json, as a document the
// rows edit: capBnd and the cgroups lines from WI 1.4's proc-master.txt
// (real-shape sources), capLast from this host.
func validShadowDoc(t *testing.T) map[string]any {
	t.Helper()
	d := loadSpike(spikeDir(t))
	capBnd, err := strconv.ParseUint(d.v("proc-master.txt", "cap_bnd"), 16, 64)
	if err != nil {
		t.Fatalf("proc-master.txt cap_bnd: %v", err)
	}
	b, err := os.ReadFile("/proc/sys/kernel/cap_last_cap")
	if err != nil {
		t.Fatal(err)
	}
	capLast, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	var cgroups []any
	for _, l := range strings.Split(d.v("proc-master.txt", "cgroup"), ";") {
		cgroups = append(cgroups, l)
	}
	return map[string]any{
		"includeDir": "/srv/nexus-test/conf.d",
		"nginx":      "/usr/sbin/nginx",
		"name":       "site.conf",
		"sizeBytes":  int64(1 << 20),
		"docker": map[string]any{
			"containerIncludeDir": "/etc/nginx/conf.d",
			"capBnd":              capBnd,
			"capLast":             capLast,
			"cgroups":             cgroups,
			"appArmor":            "docker-default",
		},
	}
}

// cloneDoc copies doc and its docker member, so a row's edit stays its own.
func cloneDoc(doc map[string]any) map[string]any {
	c := maps.Clone(doc)
	if d, ok := doc["docker"].(map[string]any); ok {
		c["docker"] = maps.Clone(d)
	}
	return c
}

// checkShadowHostFields checks in's host fields against doc's.
func checkShadowHostFields(t *testing.T, in shadowInput, doc map[string]any) {
	t.Helper()
	if in.IncludeDir != doc["includeDir"] || in.Nginx != doc["nginx"] || in.Name != doc["name"] ||
		in.SizeBytes != doc["sizeBytes"] {
		t.Errorf("the host fields decode as %+v, want %v", in, doc)
	}
}

// shadowCall is one line of fakenginx's call log with the fields TC-79 reads:
// fakeCall's, plus the hostname, PID and marker fakenginx records. It is its
// own type so helper_test.go, a base test file, stays unedited (TC-17).
type shadowCall struct {
	Argv          []string `json:"argv"`
	IncludedFiles []string `json:"includedFiles"`
	ExitCode      int      `json:"exitCode"`
	Hostname      string   `json:"hostname"`
	Pid           int      `json:"pid"`
	Marker        bool     `json:"marker"`
}

// readShadowCalls reads <path>.json.calls, one shadowCall a line.
func readShadowCalls(t *testing.T, path string) []shadowCall {
	t.Helper()
	b, err := os.ReadFile(path + ".json.calls")
	if err != nil {
		t.Fatal(err)
	}
	var calls []shadowCall
	for line := range bytes.Lines(b) {
		var c shadowCall
		if err := json.Unmarshal(line, &c); err != nil {
			t.Fatalf("calls line %q: %v", line, err)
		}
		calls = append(calls, c)
	}
	return calls
}
