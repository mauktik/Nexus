// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package integration

// nginx-docker-runtime WI 6.1: the nginx provider with runtime: docker
// against the harness's real nested Docker Engine, the official nginx image
// at a pinned tag, and the real nexusd under the shipped hardening
// (nexusd.service on Ubuntu, the OpenRC script on Alpine): TC-87 to TC-98
// and TC-141 of planning/nginx-docker-runtime/test-cases.md. This is T1
// evidence, not the live gate.
//
// Every expected value is read back without Nexus: `docker inspect`,
// `docker events`, `docker top` and `docker exec` of the nested Engine, the
// harness's own /proc (the container's master and its workers, which the
// harness sees as ordinary processes), `sha256sum` and `ls -ln` of the
// harness's /srv/nginx, and `curl` on the container's address on
// nexus-ngx-net.
//
// The shared fixture (newNdFixture) runs per test: network nexus-ngx-net, a
// busybox upstream nexus-upstream on it, and the container nginx run
// standalone with --restart no, bind-mounting /srv/nginx (nginx.conf from
// test/harness/fixtures/nginx-docker, and conf.d) at /etc/nginx. nexusd is
// configured with runtime: docker. t.Cleanup stops that nexusd and restores
// the shipped unit or script (runtime: host), then removes the upstream
// container, the nginx container and the network, in that order, and
// /srv/nginx. With NEXUS_REQUIRE_DOCKER_NGINX=1, which run.sh sets, a
// missing Engine or a failed pull fails the test instead of skipping it.
//
// The tests run in this file's order, before nginx_test.go's host-mode
// suite in the same integration.test run; TestNginxDockerHostModeRestored is
// last here (TC-97).

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mauktik/nexus/internal/apitypes"
	"github.com/mauktik/nexus/internal/auth"
	"github.com/mauktik/nexus/internal/platform"
	"github.com/mauktik/nexus/internal/problem"
	dockerspec "github.com/mauktik/nexus/internal/providers/docker/spec"
	ngxspec "github.com/mauktik/nexus/internal/providers/nginx/spec"
	scriptsspec "github.com/mauktik/nexus/internal/providers/scripts/spec"
)

const (
	// ndImage is the official image at the tag spike.sh pins (IMAGE=),
	// which WI 5.1's harness run and WI 6.2 use too.
	ndImage    = "nginx:1.30.8"
	ndName     = "nginx"
	ndUpstream = "nexus-upstream"
	ndNet      = "nexus-ngx-net"
	ndRoot     = "/srv/nginx"
	ndConfD    = ndRoot + "/conf.d"
	ndCtrConfD = "/etc/nginx/conf.d"
	ndCtrNginx = "/usr/sbin/nginx"
	ndFixtures = "/harness/fixtures/nginx-docker"
	ndRequire  = "NEXUS_REQUIRE_DOCKER_NGINX"
	// ndPort is the test sites' port inside the container's network
	// namespace; each test has its own container.
	ndPort = 8081
	// ndWorkers is worker_processes in the fixture's nginx.conf.
	ndWorkers = 2
	// ndStateTimeout is stateTimeout as the fixture configures it: the
	// default.
	ndStateTimeout = 30 * time.Second
	// ndStopSlack is TC-89's slack over the stop grace: the inspects and the
	// operation's own bookkeeping.
	ndStopSlack   = 5 * time.Second
	ndWorkerTitle = "nginx: worker process"
)

// ndUnavailable skips, or with NEXUS_REQUIRE_DOCKER_NGINX=1 fails, a test
// whose nested Engine or image is unavailable.
func ndUnavailable(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv(ndRequire) == "1" {
		t.Fatalf(ndRequire+"=1, and "+format, args...)
	}
	t.Skipf(format, args...)
}

var (
	ndPullOnce sync.Once
	ndPullErr  error
)

// ndRequireEngine requires the nested Engine to answer and pulls the
// official nginx image and busybox through it once per run, as
// docker_inventory_test.go pulls busybox.
func ndRequireEngine(t *testing.T) {
	t.Helper()
	if out, err := sh(time.Minute, "docker", "info", "--format", "{{.ServerVersion}}"); err != nil {
		ndUnavailable(t, "the nested Docker Engine does not answer: %v %s", err, out)
	}
	ndPullOnce.Do(func() {
		for _, img := range []string{ndImage, testImage} {
			if out, err := sh(10*time.Minute, "docker", "pull", "-q", img); err != nil {
				ndPullErr = fmt.Errorf("docker pull %s: %v\n%s", img, err, out)
				return
			}
		}
	})
	if ndPullErr != nil {
		ndUnavailable(t, "%v", ndPullErr)
	}
}

// ndRemove removes the upstream container, the nginx container and the
// network, in that order, and /srv/nginx. A missing one is not an error.
func ndRemove(t *testing.T) {
	t.Helper()
	for _, c := range []string{ndUpstream, ndName} {
		if out, err := sh(time.Minute, "docker", "rm", "-f", "-v", c); err != nil && !strings.Contains(out, "No such container") {
			t.Errorf("docker rm -f %s: %v %s", c, err, out)
		}
	}
	if out, err := sh(time.Minute, "docker", "network", "rm", ndNet); err != nil && !strings.Contains(out, "not found") {
		t.Errorf("docker network rm %s: %v %s", ndNet, err, out)
	}
	if err := os.RemoveAll(ndRoot); err != nil {
		t.Errorf("remove %s: %v", ndRoot, err)
	}
}

// ndFixture is the shared fixture: the containers, the network, /srv/nginx
// and a nexusd with runtime: docker.
type ndFixture struct {
	*ngxDaemon
	start time.Time // Before nexusd started, for the journal window
}

func newNdFixture(t *testing.T, name string) *ndFixture {
	t.Helper()
	ndRequireEngine(t)
	ndRemove(t)
	t.Cleanup(func() { ndRemove(t) })

	for _, dir := range []string{ndRoot, ndConfD} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Lchown(dir, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	mustSh(t, "install", "-o", "root", "-g", "root", "-m", "0644", filepath.Join(ndFixtures, "nginx.conf"),
		filepath.Join(ndRoot, "nginx.conf"))
	dockerCLI(t, "network", "create", ndNet)
	dockerCLI(t, "run", "-d", "--name", ndUpstream, "--restart", "no", "--network", ndNet, testImage, "sh", "-c",
		"mkdir -p /www && echo "+ndUpstream+" >/www/index.html && exec httpd -f -p 8080 -h /www")
	dockerCLI(t, "run", "-d", "--name", ndName, "--restart", "no", "--network", ndNet, "-v", ndRoot+":/etc/nginx", ndImage)
	g := ndWaitRunning(t)
	t.Logf("fixture: %s (%s) on %s at %s, bind %s -> /etc/nginx; %s; upstream %s",
		ndName, ndImage, ndNet, ndIP(t), ndRoot, g, ndUpstream)

	start := time.Now()
	section := fmt.Sprintf("  nginx: {enabled: true, runtime: docker, includeDir: %s, container: {name: %s, includeDir: %s}}\n",
		ndConfD, ndName, ndCtrConfD)
	d := ndDaemon(t, newNexusd(t, name, section), name)
	return &ndFixture{ngxDaemon: d, start: start}
}

// ndDaemon gives n a token with the nginx scopes and a CLI home whose
// default host it is, as newNgxDaemon does for the host runtime, and
// requires the nginx provider enabled.
func ndDaemon(t *testing.T, n *nexusdInstance, name string) *ngxDaemon {
	t.Helper()
	d := &ngxDaemon{nexusdInstance: n, name: name, stateDir: filepath.Join(nexusdState, "nexusd-"+name)}
	tok, _, err := auth.Create(d.stateDir, auth.CreateRequest{Name: "nginx-docker-t1",
		Scopes: append(slices.Clone(ngxScopes), dockerspec.ReadScope, scriptsspec.ReadScope)})
	if err != nil {
		t.Fatal(err)
	}
	n.token = tok
	d.home = t.TempDir()
	cfgDir := filepath.Join(d.home, ".config", "nexus")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf("defaultHost: t1\nhosts:\n  t1: {url: \"http://%s\", token: %s}\n", n.listen, tok)
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if pc := ndProvider(t, n, true); pc.Status != apitypes.ProviderEnabled {
		t.Fatalf("nginx provider with runtime: docker: %s: %s", pc.Status, pc.Reason)
	}
	return d
}

// ndProvider is the nginx provider's capability, refreshed when asked.
func ndProvider(t *testing.T, n *nexusdInstance, refresh bool) apitypes.ProviderCapability {
	t.Helper()
	path := "/v1/capabilities"
	if refresh {
		path += "?refresh=true"
	}
	var caps apitypes.Capabilities
	n.mustGet(path, &caps)
	for _, pc := range caps.Providers {
		if pc.Name == ngxspec.Name {
			return pc
		}
	}
	t.Fatalf("no nginx provider in %+v", caps.Providers)
	return apitypes.ProviderCapability{}
}

// --- the container as the Engine and the harness see it ------------------

// dinspect is `docker inspect -f format nginx`.
func dinspect(t *testing.T, format string) string {
	t.Helper()
	return dockerCLI(t, "inspect", "-f", format, ndName)
}

func dinspectInt(t *testing.T, format string) int {
	t.Helper()
	s := dinspect(t, format)
	v, err := strconv.Atoi(s)
	if err != nil {
		t.Fatalf("docker inspect -f %s: %q", format, s)
	}
	return v
}

// ndStatusCount is `{{.State.Status}} {{.RestartCount}}`.
func ndStatusCount(t *testing.T) (string, int) {
	t.Helper()
	f := strings.Fields(dinspect(t, "{{.State.Status}} {{.RestartCount}}"))
	if len(f) != 2 {
		t.Fatalf("docker inspect: %q", f)
	}
	n, err := strconv.Atoi(f[1])
	if err != nil {
		t.Fatal(err)
	}
	return f[0], n
}

// ndIP is the container's address on nexus-ngx-net.
func ndIP(t *testing.T) string {
	t.Helper()
	return dinspect(t, `{{with index .NetworkSettings.Networks "`+ndNet+`"}}{{.IPAddress}}{{end}}`)
}

// ndTitle is a process's command line as ps shows it: nginx sets its
// processes' titles there.
func ndTitle(pid int) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", " "))
}

// ndGen is the running generation from the harness's /proc: the
// container's main process and its children titled exactly "nginx: worker
// process".
type ndGen struct {
	master  int
	workers []int
}

func (g ndGen) String() string { return fmt.Sprintf("master %d workers %v", g.master, g.workers) }

func (g ndGen) equal(o ndGen) bool { return g.master == o.master && slices.Equal(g.workers, o.workers) }

func ndWorkersOf(pid int) []int {
	var out []int
	for _, k := range childrenOf(pid) {
		if ndTitle(k) == ndWorkerTitle {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// ndObserve reads the generation; master is 0 when the container runs no
// process.
func ndObserve(t *testing.T) ndGen {
	t.Helper()
	pid := dinspectInt(t, "{{.State.Pid}}")
	if pid == 0 {
		return ndGen{}
	}
	return ndGen{master: pid, workers: ndWorkersOf(pid)}
}

// ndWaitRunning waits until the Engine says running and /proc shows the
// main process titled as nginx's master with all its workers.
func ndWaitRunning(t *testing.T) ndGen {
	t.Helper()
	var g ndGen
	waitUntil(t, 30*time.Second, "the nginx container running with its workers", func() (bool, string) {
		st, _ := ndStatusCount(t)
		g = ndObserve(t)
		title := ndTitle(g.master)
		return st == "running" && strings.HasPrefix(title, "nginx: master process") && len(g.workers) == ndWorkers,
			fmt.Sprintf("%s, %s, title %q", st, g, title)
	})
	return g
}

// ndWorkersReplaced waits until the same master has a full worker set
// disjoint from old's: a reload that took.
func ndWorkersReplaced(t *testing.T, old ndGen) ndGen {
	t.Helper()
	var g ndGen
	waitUntil(t, 30*time.Second, "new workers under master "+strconv.Itoa(old.master), func() (bool, string) {
		g = ndObserve(t)
		overlap := slices.ContainsFunc(g.workers, func(p int) bool { return slices.Contains(old.workers, p) })
		return g.master == old.master && len(g.workers) == ndWorkers && !overlap, g.String()
	})
	return g
}

// ndStamp is a time as `docker events` takes it: Unix seconds with
// nanoseconds.
func ndStamp(at time.Time) string { return fmt.Sprintf("%d.%09d", at.Unix(), at.Nanosecond()) }

// ndKillEvents is `docker events --since t0 --until t1 --filter
// container=nginx --filter event=kill`, once t1 has passed.
func ndKillEvents(t *testing.T, t0, t1 time.Time) string {
	t.Helper()
	if d := time.Until(t1); d > 0 {
		time.Sleep(d + 100*time.Millisecond)
	}
	out := dockerCLI(t, "events", "--since", ndStamp(t0), "--until", ndStamp(t1), "--filter", "container="+ndName,
		"--filter", "event=kill")
	t.Logf("docker events --since %s --until %s --filter container=%s --filter event=kill: %q", ndStamp(t0), ndStamp(t1),
		ndName, out)
	return out
}

// ndTopPIDs are the container's processes as `docker top nginx -eo
// pid,comm` lists them, and a listing for the log. The systemd harness runs
// with the host's cgroup namespace and its nested Engine with the systemd
// cgroup driver: the Engine looks for the container's processes in
// /sys/fs/cgroup/system.slice/docker-<id>.scope, which is empty, while they
// run under the harness's own group (/docker/<harness>/system.slice/...), so
// `docker top` lists none there. For a running container with an empty
// `docker top`, the processes are then those of the cgroup.procs of the
// master's group, the list `docker top` reads, with their command lines from
// the harness's /proc.
func ndTopPIDs(t *testing.T, master int) ([]int, string) {
	t.Helper()
	out := dockerCLI(t, "top", ndName, "-eo", "pid,comm")
	var pids []int
	for i, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) == 0 {
			continue
		}
		p, err := strconv.Atoi(f[0])
		if err != nil {
			t.Fatalf("docker top line %q", line)
		}
		pids = append(pids, p)
	}
	if len(pids) > 0 || master == 0 {
		slices.Sort(pids)
		return pids, out
	}
	pids, file := ndCgroupProcs(t, master)
	var b strings.Builder
	fmt.Fprintf(&b, "docker top lists no process of the running container (%q); %s:\n", out, file)
	for _, p := range pids {
		fmt.Fprintf(&b, "%d %s\n", p, ndTitle(p))
	}
	return pids, b.String()
}

// ndCgroupProcs is the cgroup.procs of pid's cgroup v2 group, from the
// harness's /proc/<pid>/cgroup and its cgroup2 mount; a mount root other
// than / is stripped from the path and logged (N-14).
func ndCgroupProcs(t *testing.T, pid int) ([]int, string) {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		t.Fatal(err)
	}
	path, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "0::")
	if !ok || strings.Contains(path, "\n") {
		t.Fatalf("/proc/%d/cgroup is not one cgroup v2 line: %q", pid, b)
	}
	mount, root := "", ""
	mi, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(mi)) {
		pre, post, ok := strings.Cut(line, " - ")
		f, pf := strings.Fields(pre), strings.Fields(post)
		if ok && len(f) >= 5 && len(pf) >= 1 && pf[0] == "cgroup2" {
			mount, root = f[4], f[3]
			break
		}
	}
	if mount == "" {
		t.Fatal("the harness has no cgroup2 mount")
	}
	rel := path
	if root != "/" {
		t.Logf("N-14: the harness's cgroup2 mount at %s has root %s; /proc/%d/cgroup says %s", mount, root, pid, path)
		rel = strings.TrimPrefix(path, root)
	}
	file := filepath.Join(mount, rel, "cgroup.procs")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	var pids []int
	for _, s := range strings.Fields(string(data)) {
		p, err := strconv.Atoi(s)
		if err != nil {
			t.Fatal(err)
		}
		pids = append(pids, p)
	}
	slices.Sort(pids)
	return pids, file
}

// ndShadowProcs are the harness processes whose command line contains
// "shadow-test" (A-48).
func ndShadowProcs() []string {
	ents, _ := os.ReadDir("/proc")
	var out []string
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || !pidAlive(pid) {
			continue
		}
		if title := ndTitle(pid); strings.Contains(title, "shadow-test") {
			out = append(out, fmt.Sprintf("%d %s", pid, title))
		}
	}
	return out
}

// --- sites -------------------------------------------------------------

// ndRender reads fixture from nginx-docker and replaces each @KEY@.
func ndRender(t *testing.T, fixture string, vars map[string]string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ndFixtures, fixture))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for k, v := range vars {
		s = strings.ReplaceAll(s, "@"+k+"@", v)
	}
	if regexp.MustCompile(`@[A-Z]+@`).MatchString(s) {
		t.Fatalf("%s: unrendered placeholder in %q", fixture, s)
	}
	return s
}

// ndSite is site.conf.tmpl serving marker on port.
func ndSite(t *testing.T, port int, marker string) string {
	t.Helper()
	return ndRender(t, "site.conf.tmpl", map[string]string{"PORT": strconv.Itoa(port), "MARKER": marker})
}

// ndPlace writes file in the host's conf.d as root would by hand: root:root
// 0644.
func ndPlace(t *testing.T, file, content string) {
	t.Helper()
	p := filepath.Join(ndConfD, file)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Lchown(p, 0, 0); err != nil {
		t.Fatal(err)
	}
}

// ndCurl is curl's body from the container's address on port.
func ndCurl(t *testing.T, port int) (string, error) {
	t.Helper()
	out, err := sh(15*time.Second, "curl", "-fsS", "--max-time", "5", fmt.Sprintf("http://%s:%d/", ndIP(t), port))
	return strings.TrimSpace(out), err
}

// ndServes waits until curl on the container's port returns marker.
func ndServes(t *testing.T, port int, marker string) {
	t.Helper()
	waitUntil(t, 20*time.Second, fmt.Sprintf("curl %s:%d to return %s", ndName, port, marker), func() (bool, string) {
		out, err := ndCurl(t, port)
		return err == nil && out == marker, fmt.Sprint(out, err)
	})
	t.Logf("curl %s:%d -> %s", ndIP(t), port, marker)
}

// ndSnapshot is `find /srv/nginx -type f -exec sha256sum {} +`, sorted.
func ndSnapshot(t *testing.T) string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(mustSh(t, "find", ndRoot, "-type", "f", "-exec", "sha256sum", "{}", "+")), "\n")
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func ndLs(t *testing.T) string {
	t.Helper()
	return mustSh(t, "ls", "-ln", ndConfD)
}

// whatIf runs add with whatIf of name and content, and requires the
// operation to succeed with a verdict.
func (f *ndFixture) whatIf(t *testing.T, name, content string) ngxspec.WriteResult {
	t.Helper()
	res := ngxResult[ngxspec.WriteResult](t, "whatIf add "+name,
		f.run(t, ngxSiteOp(name, "add"), ngxWriteBody(t, content, map[string]any{"whatIf": true})))
	valid := res.Valid != nil && *res.Valid
	t.Logf("whatIf add %s: valid %v, testOutput:\n%s", name, valid, res.TestOutput)
	if !res.WhatIf || res.Valid == nil {
		t.Fatalf("whatIf add %s: result %+v is not a whatIf verdict", name, res)
	}
	return res
}

// ndStopGrace is A-11's stop grace from the container's own StopTimeout
// (nil: Docker's 10 s; negative: wait indefinitely) and stateTimeout, capped
// at floor(0.75 × stateTimeout), as docs/nginx.md states it.
func ndStopGrace(configured *int, stateTimeout time.Duration) time.Duration {
	limit := int(stateTimeout.Seconds() * 3 / 4)
	g := 10
	if configured != nil {
		g = *configured
		if g < 0 {
			g = limit
		}
	}
	return time.Duration(min(g, limit)) * time.Second
}

// --- TC-87 ---------------------------------------------------------------

// nginx-docker-runtime TC-87: The capability check is available against a
// real Engine, under the real nexusd sandbox. The ContainerStatPath check is
// shown to run there by breaking the binary's exec bit in the container.
func TestNginxDockerCapabilityAvailable(t *testing.T) {
	f := newNdFixture(t, "ndtc87")

	// Step 1.
	r := runNexus(f.home, "capability", "get", "--output", "json")
	t.Logf("nexus capability get --output json: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	if r.code != 0 {
		t.Fatalf("nexus capability get: exit %d", r.code)
	}
	var list []apitypes.Capabilities
	if err := json.Unmarshal([]byte(r.stdout), &list); err != nil || len(list) != 1 {
		t.Fatalf("capability get output: %v, %d items", err, len(list))
	}
	i := slices.IndexFunc(list[0].Providers, func(p apitypes.ProviderCapability) bool { return p.Name == ngxspec.Name })
	if i < 0 {
		t.Fatal("no nginx provider in the capabilities")
	}
	pc := list[0].Providers[i]
	if pc.Status != apitypes.ProviderEnabled || pc.Details["initSystem"] != "docker" || pc.Details["service"] != ndName {
		t.Fatalf("nginx: %s %q details %v, want enabled with initSystem docker and service %s", pc.Status, pc.Reason,
			pc.Details, ndName)
	}

	// Step 2.
	var mounts []struct{ Type, Source, Destination string }
	raw := dinspect(t, "{{json .Mounts}}")
	if err := json.Unmarshal([]byte(raw), &mounts); err != nil {
		t.Fatalf("Mounts %s: %v", raw, err)
	}
	t.Logf("docker inspect -f '{{json .Mounts}}' %s: %s", ndName, raw)
	if !slices.ContainsFunc(mounts, func(m struct{ Type, Source, Destination string }) bool {
		return m.Type == "bind" && m.Source == ndRoot && m.Destination == "/etc/nginx"
	}) {
		t.Fatalf("no bind %s -> /etc/nginx in %s", ndRoot, raw)
	}

	// The ContainerStatPath check runs in nexusd: the exec bit taken off
	// the binary in the container makes it report the binary's reason.
	t.Cleanup(func() {
		if out, err := sh(time.Minute, "docker", "exec", ndName, "chmod", "0755", ndCtrNginx); err != nil {
			t.Logf("restore %s's mode: %v %s", ndCtrNginx, err, out)
		}
	})
	dockerCLI(t, "exec", ndName, "chmod", "-x", ndCtrNginx)
	pc = ndProvider(t, f.nexusdInstance, true)
	t.Logf("after docker exec %s chmod -x %s: nginx %s: %s", ndName, ndCtrNginx, pc.Status, pc.Reason)
	if pc.Status != apitypes.ProviderUnavailable || !strings.Contains(pc.Reason, ndCtrNginx) ||
		!strings.Contains(pc.Reason, "is not executable") {
		t.Fatalf("with the exec bit off: nginx %s %q, want unavailable naming %s as not executable", pc.Status,
			pc.Reason, ndCtrNginx)
	}
	dockerCLI(t, "exec", ndName, "chmod", "0755", ndCtrNginx)
	if pc = ndProvider(t, f.nexusdInstance, true); pc.Status != apitypes.ProviderEnabled {
		t.Fatalf("with the exec bit back: nginx %s %q", pc.Status, pc.Reason)
	}

	// A-37: nothing in nexusd's journal for the run was denied.
	if detectedInit() != platform.Systemd {
		t.Logf("A-37's journal check is systemd's: %s has no nexusd.service journal", detectedInit())
		return
	}
	journal := mustSh(t, "journalctl", "-u", nexusdUnit, "--since", "@"+strconv.FormatInt(f.start.Unix(), 10),
		"--no-pager", "-o", "short-precise")
	var faults []string
	for line := range strings.Lines(journal) {
		l := strings.ToLower(line)
		for _, p := range []string{"sigsys", "seccomp", "eperm", "operation not permitted", "status=31/sys", "bad system call"} {
			if strings.Contains(l, p) {
				faults = append(faults, strings.TrimSpace(line))
				break
			}
		}
	}
	if len(faults) > 0 {
		t.Fatalf("journalctl -u %s since the fixture: denials:\n%s", nexusdUnit, strings.Join(faults, "\n"))
	}
	t.Logf("journalctl -u %s since the fixture: %d lines, none with SIGSYS, seccomp or EPERM", nexusdUnit,
		strings.Count(journal, "\n"))
}

// --- TC-88 ---------------------------------------------------------------

// nginx-docker-runtime TC-88: Status matches docker inspect, and follows a
// stop made outside Nexus.
func TestNginxDockerStatusReadback(t *testing.T) {
	f := newNdFixture(t, "ndtc88")
	get := func() ngxspec.ServiceProperties {
		t.Helper()
		r := runNexus(f.home, "nginx", "get", "--output", "json")
		t.Logf("nexus nginx get --output json: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		var items []ngxspec.Service
		if r.code != 0 {
			t.Fatalf("nexus nginx get: exit %d", r.code)
		}
		if err := json.Unmarshal([]byte(r.stdout), &items); err != nil || len(items) != 1 {
			t.Fatalf("nexus nginx get: %v, %d items", err, len(items))
		}
		return items[0].Properties
	}

	// Step 1.
	sp := get()
	in := strings.Fields(dinspect(t, "{{.State.Status}} {{.State.Pid}} {{.State.StartedAt}}"))
	if len(in) != 3 {
		t.Fatalf("docker inspect: %q", in)
	}
	pid, _ := strconv.Atoi(in[1])
	started, err := time.Parse(time.RFC3339Nano, in[2])
	if err != nil {
		t.Fatal(err)
	}
	vout := dockerCLI(t, "exec", ndName, "nginx", "-v")
	m := regexp.MustCompile(`nginx/([0-9.]+)`).FindStringSubmatch(vout)
	if m == nil {
		t.Fatalf("docker exec %s nginx -v: %q", ndName, vout)
	}
	t.Logf("docker inspect: %s pid %d started %s; docker exec nginx -v: %s", in[0], pid, started, m[1])
	if in[0] != "running" || sp.State != "running" || sp.MainPID == nil || *sp.MainPID != pid || sp.Since == nil ||
		!sp.Since.Equal(started) || sp.Version != m[1] || sp.InitSystem != "docker" || sp.Service != ndName ||
		sp.IncludeDir != ndConfD {
		t.Fatalf("status %+v; docker inspect %q, version %s", sp, in, m[1])
	}

	// Steps 2 and 3.
	dockerCLI(t, "stop", ndName)
	sp = get()
	fin, err := time.Parse(time.RFC3339Nano, dinspect(t, "{{.State.FinishedAt}}"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("after docker stop: docker inspect %s, finished %s", dinspect(t, "{{.State.Status}} {{.State.Pid}}"), fin)
	if sp.State != "stopped" || sp.MainPID != nil || sp.Since == nil || !sp.Since.Equal(fin) {
		t.Fatalf("after docker stop: status %+v, want stopped, mainPid null, since %s", sp, fin)
	}

	// Step 4.
	dockerCLI(t, "start", ndName)
	ndWaitRunning(t)
}

// --- TC-89 ---------------------------------------------------------------

// nginx-docker-runtime TC-89: Start, stop and restart converge, read back
// through docker inspect.
func TestNginxDockerLifecycleConverges(t *testing.T) {
	f := newNdFixture(t, "ndtc89")
	check := func(args ...string) (ngxspec.ServiceResult, apitypes.Operation, string, int) {
		t.Helper()
		op := f.cliOp(t, append([]string{"nginx"}, args...)...)
		op = f.waitOp(op.ID, 3*time.Minute)
		res := ngxResult[ngxspec.ServiceResult](t, "nginx "+args[0], op)
		in := strings.Fields(dinspect(t, "{{.State.Status}} {{.State.Pid}}"))
		pid, _ := strconv.Atoi(in[1])
		mainPID := 0
		if res.MainPID != nil {
			mainPID = *res.MainPID
		}
		t.Logf("nginx %s: Nexus state %s mainPid %d in %s; docker inspect %s %d", args[0], res.State, mainPID, ngxTook(op),
			in[0], pid)
		if mainPID != pid {
			t.Fatalf("nginx %s: Nexus mainPid %d, docker inspect Pid %d", args[0], mainPID, pid)
		}
		return res, op, in[0], pid
	}
	raw := dinspect(t, "{{json .Config.StopTimeout}}")
	var configured *int
	if raw != "null" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			t.Fatalf("Config.StopTimeout %q", raw)
		}
		configured = &v
	}
	grace := ndStopGrace(configured, ndStateTimeout)

	// Step 1.
	res, op, st, pid := check("stop", "--yes")
	if st != "exited" || pid != 0 || res.State != "stopped" {
		t.Fatalf("stop: docker %s pid %d, Nexus %s", st, pid, res.State)
	}
	if took := ngxTook(op); took > grace+ndStopSlack {
		t.Fatalf("stop took %s, over the grace %s (StopTimeout %s, stateTimeout %s) plus %s", took, grace, raw,
			ndStateTimeout, ndStopSlack)
	}
	t.Logf("stop: %s, within the grace %s (StopTimeout %s, stateTimeout %s) plus %s", ngxTook(op), grace, raw,
		ndStateTimeout, ndStopSlack)

	// Step 2.
	res, _, st, p2 := check("start")
	if st != "running" || res.State != "running" || res.TestOutput != "" {
		t.Fatalf("start: docker %s, Nexus %s, testOutput %q", st, res.State, res.TestOutput)
	}

	// Step 3.
	res, _, st, p3 := check("restart")
	if st != "running" || res.State != "running" || p3 == p2 || !strings.Contains(res.TestOutput, "syntax is ok") {
		t.Fatalf("restart: docker %s, Nexus %s, pid %d -> %d, testOutput %q", st, res.State, p2, p3, res.TestOutput)
	}
	t.Logf("restart: pid %d -> %d; testOutput %q", p2, p3, res.TestOutput)
}

// --- TC-90 ---------------------------------------------------------------

// nginx-docker-runtime TC-90: The config test runs real nginx -t inside the
// real container. The official image has no ps, so the leftover check is
// `docker top`, which lists the container's processes from the harness.
func TestNginxDockerConfigTest(t *testing.T) {
	f := newNdFixture(t, "ndtc90")
	argv := "exec create [" + ndCtrNginx + " -t] user 0"
	test := func(want bool) ngxspec.TestResult {
		t.Helper()
		op := f.run(t, ngxAt+"/actions/test", "{}")
		tr := ngxResult[ngxspec.TestResult](t, "test", op)
		log := f.opLog(t, op.ID)
		t.Logf("test: valid %v, output:\n%s\noperation log:\n%s", tr.Valid, tr.Output, log)
		if tr.Valid != want {
			t.Fatalf("test: valid %v, want %v", tr.Valid, want)
		}
		if !strings.Contains(log, argv) {
			t.Fatalf("the operation log has no %q", argv)
		}
		return tr
	}

	// Step 1.
	test(true)

	// Steps 2 and 3.
	bad := filepath.Join(ndConfD, "ndtc90-invalid.conf")
	t.Cleanup(func() { _ = os.Remove(bad) })
	mustSh(t, "cp", filepath.Join(ndFixtures, "invalid.conf"), bad)
	tr := test(false)
	if !strings.Contains(tr.Output, `[emerg] unknown directive "INVALID"`) {
		t.Fatalf("test of invalid.conf: output %q has no [emerg] line for it", tr.Output)
	}
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}

	g := ndObserve(t)
	pids, top := ndTopPIDs(t, g.master)
	t.Logf("docker top %s -eo pid,comm:\n%s", ndName, top)
	args := dockerCLI(t, "top", ndName, "-eo", "pid,args")
	for _, p := range pids {
		args += fmt.Sprintf("\n%d %s", p, ndTitle(p))
	}
	if strings.Contains(args, "nginx -t") {
		t.Fatalf("an nginx -t is left in the container:\n%s", args)
	}
	if want := append([]int{g.master}, g.workers...); !slices.Equal(pids, slices.Sorted(slices.Values(want))) {
		t.Fatalf("docker top lists %v, want the master and workers %s only", pids, g)
	}
}

// --- TC-91 ---------------------------------------------------------------

// nginx-docker-runtime TC-91: A reload in the container is confirmed, with
// the master and workers read back from host /proc, and the SIGHUP went by
// pidfd, not through the Engine (D-15).
func TestNginxDockerReloadConfirmed(t *testing.T) {
	f := newNdFixture(t, "ndtc91")
	m1, m2 := ngxMarker(t, "ndtc91m1"), ngxMarker(t, "ndtc91m2")
	f.add(t, "ndtc91", ndSite(t, ndPort, m1))
	ndServes(t, ndPort, m1)

	// Step 1.
	g := ndWaitRunning(t)
	p, n := dinspectInt(t, "{{.State.Pid}}"), dinspectInt(t, "{{.RestartCount}}")
	started := dinspect(t, "{{.State.StartedAt}}")
	exe, eerr := os.Readlink(fmt.Sprintf("/proc/%d/exe", p))
	nsP, perr := os.Readlink(fmt.Sprintf("/proc/%d/ns/pid", p))
	ns1, ierr := os.Readlink("/proc/1/ns/pid")
	t.Logf("harness: readlink /proc/%d/exe = %q (%v); /proc/%d/ns/pid = %q (%v); /proc/1/ns/pid = %q (%v); %s",
		p, exe, eerr, p, nsP, perr, ns1, ierr, g)
	if exe != ndCtrNginx {
		t.Fatalf("readlink /proc/%d/exe = %q, want %s: this reopens WI 4.1 (A-7)", p, exe, ndCtrNginx)
	}
	if g.master != p || nsP == "" || nsP == ns1 {
		t.Fatalf("the master %d (inspect %d) is not in its own PID namespace: %q, harness %q", g.master, p, nsP, ns1)
	}
	t0 := time.Now()

	// Step 2.
	res := ngxResult[ngxspec.WriteResult](t, "update ndtc91",
		f.run(t, ngxSiteOp("ndtc91", "update"), ngxWriteBody(t, ndSite(t, ndPort, m2), nil)))

	// Step 3.
	t1 := time.Now()
	g2 := ndWorkersReplaced(t, g)
	if res.Reload == nil || res.Reload.Verdict != ngxspec.VerdictConfirmed || res.Reload.MasterPID != p {
		t.Fatalf("update: reload %+v, want confirmed for master %d", res.Reload, p)
	}
	if now, at := dinspectInt(t, "{{.State.Pid}}"), dinspect(t, "{{.State.StartedAt}}"); now != p || at != started {
		t.Fatalf("the container was restarted: pid %d -> %d, started %s -> %s", p, now, started, at)
	}
	if ev := ndKillEvents(t, t0, t1); ev != "" {
		t.Fatalf("the reload went through the Engine: docker events shows\n%s", ev)
	}
	if now := dinspectInt(t, "{{.RestartCount}}"); now != n {
		t.Fatalf("RestartCount %d -> %d", n, now)
	}
	t.Logf("reload confirmed: master %d unchanged, workers %v -> %v (Nexus saw %v -> %v); no kill event; RestartCount %d",
		p, g.workers, g2.workers, res.Reload.OldWorkers, res.Reload.NewWorkers, n)
	ndServes(t, ndPort, m2)
}

// --- TC-141 --------------------------------------------------------------

// nginx-docker-runtime TC-141: A reload leaves unless-stopped in force, and
// an Engine kill HUP does not. Every readback is docker inspect or the
// harness's own kill, outside Nexus.
func TestNginxDockerRestartPolicyAfterReload(t *testing.T) {
	f := newNdFixture(t, "ndtc141")
	t.Cleanup(func() {
		for _, args := range [][]string{{"update", "--restart", "no", ndName}, {"start", ndName}} {
			if out, err := sh(time.Minute, "docker", args...); err != nil {
				t.Errorf("cleanup: docker %s: %v %s", strings.Join(args, " "), err, out)
			}
		}
	})
	m1, m2 := ngxMarker(t, "ndtc141m1"), ngxMarker(t, "ndtc141m2")
	f.add(t, "ndtc141", ndSite(t, ndPort, m1))
	ndServes(t, ndPort, m1)

	// Step 1.
	dockerCLI(t, "update", "--restart", "unless-stopped", ndName)
	t.Logf("restart policy: %s", dinspect(t, "{{.HostConfig.RestartPolicy.Name}}"))

	// Step 2.
	res := ngxResult[ngxspec.WriteResult](t, "update ndtc141",
		f.run(t, ngxSiteOp("ndtc141", "update"), ngxWriteBody(t, ndSite(t, ndPort, m2), nil)))
	if res.Reload == nil || res.Reload.Verdict != ngxspec.VerdictConfirmed {
		t.Fatalf("update: reload %+v, want confirmed", res.Reload)
	}
	ndServes(t, ndPort, m2)

	// Steps 3 and 4.
	n, p := dinspectInt(t, "{{.RestartCount}}"), dinspectInt(t, "{{.State.Pid}}")
	if err := syscall.Kill(p, syscall.SIGKILL); err != nil {
		t.Fatalf("kill -9 %d: %v", p, err)
	}
	t.Logf("after the reload: RestartCount %d; the harness's kill -9 %d", n, p)
	var st string
	var rc int
	deadline := time.Now().Add(15 * time.Second)
	for {
		st, rc = ndStatusCount(t)
		if st == "running" && rc == n+1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("15 s after kill -9 of the reloaded master: %s, RestartCount %d (was %d): Docker did not "+
				"restart nginx, so the reload marked the container as stopped by hand (A-56)", st, rc, n)
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Logf("step 4: %s, RestartCount %d -> %d: Docker restarted nginx after the reload", st, n, rc)
	ndWaitRunning(t)

	// Steps 5 and 6: the negative control on the same container.
	t0 := time.Now()
	dockerCLI(t, "kill", "-s", "HUP", ndName)
	t1 := time.Now()
	if ev := ndKillEvents(t, t0, t1); !strings.Contains(ev, "kill") {
		t.Fatalf("docker events shows no kill event for docker kill -s HUP: TC-91's empty-events check could not "+
			"see an Engine signal (%q)", ev)
	}
	n2, p2 := dinspectInt(t, "{{.RestartCount}}"), dinspectInt(t, "{{.State.Pid}}")
	if err := syscall.Kill(p2, syscall.SIGKILL); err != nil {
		t.Fatalf("kill -9 %d: %v", p2, err)
	}
	t.Logf("after docker kill -s HUP: RestartCount %d; the harness's kill -9 %d", n2, p2)
	waitUntil(t, 5*time.Second, "the container to stop running after kill -9", func() (bool, string) {
		s, c := ndStatusCount(t)
		return s != "running" || c != n2, fmt.Sprintf("%s %d", s, c)
	})
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if st, rc = ndStatusCount(t); st != "exited" || rc != n2 {
			t.Fatalf("negative control: %s, RestartCount %d (was %d) after docker kill -s HUP and kill -9: the "+
				"Engine's kill did not mark the container, so step 4's check cannot tell the two apart", st, rc, n2)
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Logf("step 6: exited throughout 15 s, RestartCount %d unchanged: the Engine's kill HUP marked the container", n2)
}

// --- TC-92 ---------------------------------------------------------------

// nginx-docker-runtime TC-92: A bad enabled-site write is rolled back on a
// real container, and no SIGHUP was sent.
func TestNginxDockerBadWriteRolledBack(t *testing.T) {
	f := newNdFixture(t, "ndtc92")
	m1 := ngxMarker(t, "ndtc92")
	f.add(t, "ndtc92", ndSite(t, ndPort, m1))
	ndServes(t, ndPort, m1)
	file := filepath.Join(ndConfD, "ndtc92.conf")
	sum := ngxSha256sum(t, file)
	g := ndWaitRunning(t)
	t0 := time.Now()

	// Step 1.
	bad := ndRender(t, "invalid.conf", nil)
	if !strings.Contains(bad, "INVALID") {
		t.Fatal("invalid.conf holds no INVALID")
	}
	op := f.run(t, ngxSiteOp("ndtc92", "update"), ngxWriteBody(t, bad, nil))
	p := ngxFailed(t, "update ndtc92 with invalid.conf", op, problem.NginxConfigInvalid)

	// Step 2.
	t1 := time.Now()
	t.Logf("rolledBack %v; ls -ln %s:\n%s", p.Extensions["rolledBack"], ndConfD, ndLs(t))
	if got := ngxSha256sum(t, file); got != sum {
		t.Fatalf("sha256sum %s: %s, want the earlier %s", file, got, sum)
	}
	if uid, gid, perm := fileStat(t, file); uid != 0 || gid != 0 || perm != 0o644 {
		t.Fatalf("%s: %d:%d %04o, want 0:0 0644", file, uid, gid, perm)
	}
	if ev := ndKillEvents(t, t0, t1); ev != "" {
		t.Fatalf("docker events shows a kill:\n%s", ev)
	}
	if now := ndObserve(t); !now.equal(g) {
		t.Fatalf("nginx was signaled: %s -> %s", g, now)
	}
	t.Logf("no HUP: %s unchanged, sha256sum unchanged", g)
	ndServes(t, ndPort, m1)
}

// --- TC-93 ---------------------------------------------------------------

// ndReadings are TC-93's readings around a whatIf.
type ndReadings struct {
	ctrMountinfo, ctrLs, hostHashes, hostMountinfo, top string
	topPIDs, cgroupProcs                                []int
}

func ndRead(t *testing.T, master int) ndReadings {
	t.Helper()
	hm, err := os.ReadFile("/proc/1/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	r := ndReadings{
		ctrMountinfo:  dockerCLI(t, "exec", ndName, "cat", "/proc/1/mountinfo"),
		ctrLs:         dockerCLI(t, "exec", ndName, "ls", "-la", ndCtrConfD),
		hostHashes:    ndSnapshot(t),
		hostMountinfo: string(hm),
	}
	r.topPIDs, r.top = ndTopPIDs(t, master)
	var file string
	r.cgroupProcs, file = ndCgroupProcs(t, master)
	t.Logf("%s: %v", file, r.cgroupProcs)
	return r
}

// nginx-docker-runtime TC-93: whatIf on the official image returns a
// verdict and leaves nothing behind.
func TestNginxDockerWhatIf(t *testing.T) {
	f := newNdFixture(t, "ndtc93")
	g := ndWaitRunning(t)
	before := ndRead(t, g.master)
	t.Logf("before: docker top:\n%s\ndocker exec ls -la %s:\n%s", before.top, ndCtrConfD, before.ctrLs)

	// Step 1.
	r1 := f.whatIf(t, "ndtc93", ndSite(t, ndPort, ngxMarker(t, "ndtc93")))
	if !*r1.Valid {
		t.Fatalf("whatIf of a valid site on the official image: valid false:\n%s", r1.TestOutput)
	}

	// Step 2.
	r2 := f.whatIf(t, "ndtc93", ndRender(t, "invalid.conf", nil))
	if *r2.Valid || !strings.Contains(r2.TestOutput, "[emerg]") || !strings.Contains(r2.TestOutput, "ndtc93.conf") {
		t.Fatalf("whatIf of invalid.conf: valid %v, output %q, want an [emerg] line naming ndtc93.conf", *r2.Valid,
			r2.TestOutput)
	}

	// Step 3.
	after := ndRead(t, g.master)
	for _, c := range []struct{ what, before, after string }{
		{"docker exec cat /proc/1/mountinfo", before.ctrMountinfo, after.ctrMountinfo},
		{"docker exec ls -la " + ndCtrConfD, before.ctrLs, after.ctrLs},
		{"sha256sum of " + ndRoot, before.hostHashes, after.hostHashes},
		{"the harness's /proc/1/mountinfo", before.hostMountinfo, after.hostMountinfo},
	} {
		if c.before != c.after {
			t.Fatalf("%s changed:\nbefore:\n%s\nafter:\n%s", c.what, c.before, c.after)
		}
		t.Logf("%s: byte-identical (%d bytes)", c.what, len(c.after))
	}
	want := slices.Sorted(slices.Values(append([]int{g.master}, g.workers...)))
	if !slices.Equal(before.topPIDs, want) || !slices.Equal(after.topPIDs, want) {
		t.Fatalf("docker top: before %v, after %v, want the master and workers %v only\n%s", before.topPIDs,
			after.topPIDs, want, after.top)
	}
	if !slices.Equal(after.cgroupProcs, before.cgroupProcs) {
		t.Fatalf("the container's cgroup.procs: before %v, after %v", before.cgroupProcs, after.cgroupProcs)
	}
	if left := ndShadowProcs(); len(left) > 0 {
		t.Fatalf("shadow processes left in the harness:\n%s", strings.Join(left, "\n"))
	}
	t.Logf("no shadow left: docker top %v, cgroup.procs %v, no shadow-test in /proc", after.topPIDs, after.cgroupProcs)
}

// --- TC-94 ---------------------------------------------------------------

// nginx-docker-runtime TC-94: A disabled-site write is shadow-tested on the
// real image.
func TestNginxDockerDisabledWrite(t *testing.T) {
	f := newNdFixture(t, "ndtc94")
	file := filepath.Join(ndConfD, "ndtc94.conf.disabled")
	ndPlace(t, "ndtc94.conf.disabled", ndSite(t, ndPort, ngxMarker(t, "ndtc94m0")))
	g := ndWaitRunning(t)

	// Step 1.
	c1 := ndSite(t, ndPort, ngxMarker(t, "ndtc94m1"))
	res := ngxResult[ngxspec.WriteResult](t, "update ndtc94",
		f.run(t, ngxSiteOp("ndtc94", "update"), ngxWriteBody(t, c1, nil)))
	got := ngxSha256sum(t, file)
	t.Logf("update of the disabled site: result %+v; sha256sum %s; ls -ln:\n%s", res, got, ndLs(t))
	if res.SHA256 != ngxSha(c1) || got != ngxSha(c1) || res.Enabled || res.Reloaded {
		t.Fatalf("update: result %+v, sha256sum %s, content sha256 %s", res, got, ngxSha(c1))
	}
	if now := ndObserve(t); !now.equal(g) {
		t.Fatalf("step 1 changed the worker set: %s -> %s", g, now)
	}

	// Step 2.
	op := f.run(t, ngxSiteOp("ndtc94", "update"), ngxWriteBody(t, ndRender(t, "invalid.conf", nil), nil))
	p := ngxFailed(t, "update ndtc94 with invalid.conf", op, problem.NginxConfigInvalid)
	t.Logf("invalid: %s", p.Detail)
	if now := ngxSha256sum(t, file); now != got {
		t.Fatalf("sha256sum %s: %s, want the unchanged %s", file, now, got)
	}
	if now := ndObserve(t); !now.equal(g) {
		t.Fatalf("step 2 changed the worker set: %s -> %s", g, now)
	}
	t.Logf("worker set unchanged: %s", g)
}

// --- TC-95 ---------------------------------------------------------------

// nginx-docker-runtime TC-95: The shadow test resolves upstream names
// through Docker's embedded DNS.
func TestNginxDockerShadowUsesContainerDNS(t *testing.T) {
	f := newNdFixture(t, "ndtc95")
	out, err := sh(30*time.Second, "getent", "hosts", ndUpstream)
	var ee *exec.ExitError
	if !errors.As(err, &ee) || (ee.ExitCode() != 1 && ee.ExitCode() != 2) {
		t.Fatalf("getent hosts %s on the harness: %v %q, want not found", ndUpstream, err, out)
	}
	t.Logf("getent hosts %s on the harness: %v (not found)", ndUpstream, err)
	up := ndRender(t, "upstream.conf.tmpl", map[string]string{"PORT": strconv.Itoa(ndPort), "UPSTREAM": ndUpstream})

	// Step 1.
	r1 := f.whatIf(t, "ndtc95", up)
	if !*r1.Valid {
		t.Fatalf("whatIf with proxy_pass to %s: valid false:\n%s", ndUpstream, r1.TestOutput)
	}

	// Step 2.
	r2 := f.whatIf(t, "ndtc95", ndRender(t, "upstream.conf.tmpl",
		map[string]string{"PORT": strconv.Itoa(ndPort), "UPSTREAM": "nexus-nonexistent"}))
	if *r2.Valid || !strings.Contains(r2.TestOutput, "host not found in upstream") {
		t.Fatalf("whatIf with nexus-nonexistent: valid %v, output %q", *r2.Valid, r2.TestOutput)
	}

	// Step 3.
	live := filepath.Join(ndConfD, "ndtc95.conf")
	t.Cleanup(func() { _ = os.Remove(live) })
	ndPlace(t, "ndtc95.conf", up)
	tr := ngxResult[ngxspec.TestResult](t, "test", f.run(t, ngxAt+"/actions/test", "{}"))
	if err := os.Remove(live); err != nil {
		t.Fatal(err)
	}
	t.Logf("live nginx -t with the step 1 site: valid %v\n%s", tr.Valid, tr.Output)
	if tr.Valid != *r1.Valid {
		t.Fatalf("the live test (valid %v) and the shadow test (valid %v) disagree", tr.Valid, *r1.Valid)
	}
}

// --- TC-96 ---------------------------------------------------------------

// nginx-docker-runtime TC-96: A stopped container refuses test, whatIf and
// changes, and start still works.
func TestNginxDockerStoppedRefusals(t *testing.T) {
	f := newNdFixture(t, "ndtc96")
	ndPlace(t, "ndtc96on.conf", ndSite(t, ndPort, ngxMarker(t, "ndtc96on")))
	ndPlace(t, "example.com.conf.disabled", ndSite(t, ndPort+1, ngxMarker(t, "ndtc96off")))
	dockerCLI(t, "stop", ndName)
	before := ndSnapshot(t)
	t.Logf("stopped: docker inspect %s; sha256sum:\n%s", dinspect(t, "{{.State.Status}}"), before)
	content := ndSite(t, ndPort+2, ngxMarker(t, "ndtc96new"))

	// Steps 1 and 2.
	for _, c := range []struct{ what, path, body string }{
		{"nginxconfig test", ngxAt + "/actions/test", "{}"},
		{"nginxsite add --what-if", ngxSiteOp("ndtc96new", "add"), ngxWriteBody(t, content, map[string]any{"whatIf": true})},
	} {
		p := ngxFailed(t, c.what, f.run(t, c.path, c.body), problem.NginxNotRunning)
		t.Logf("%s: %s (state %v)", c.what, p.Detail, p.Extensions["state"])
		if p.Extensions["state"] != "stopped" {
			t.Fatalf("%s: state %v, want stopped", c.what, p.Extensions["state"])
		}
	}

	// Steps 3 and 4.
	for _, c := range []struct{ what, path, body string }{
		{"nginxsite start example.com", ngxSiteOp("example.com", "enable"), "{}"},
		{"nginxsite update ndtc96on (enabled)", ngxSiteOp("ndtc96on", "update"), ngxWriteBody(t, content, nil)},
		{"nginxsite update example.com (disabled)", ngxSiteOp("example.com", "update"), ngxWriteBody(t, content, nil)},
	} {
		p := ngxFailed(t, c.what, f.run(t, c.path, c.body), problem.DependencyUnavailable)
		t.Logf("%s: %s", c.what, p.Detail)
		if !strings.Contains(p.Detail, "start nginx first; nothing was changed") {
			t.Fatalf("%s: detail %q", c.what, p.Detail)
		}
	}
	if after := ndSnapshot(t); after != before {
		t.Fatalf("%s changed:\nbefore:\n%s\nafter:\n%s", ndRoot, before, after)
	}
	t.Logf("sha256sum of %s unchanged", ndRoot)

	// Step 5.
	res := ngxResult[ngxspec.ServiceResult](t, "nginx start", f.waitOp(f.cliOp(t, "nginx", "start").ID, 3*time.Minute))
	if st := dinspect(t, "{{.State.Status}}"); st != "running" || res.State != "running" {
		t.Fatalf("start: docker inspect %s, Nexus %s", st, res.State)
	}
	ndWaitRunning(t)
}

// --- TC-98 ---------------------------------------------------------------

// nginx-docker-runtime TC-98: A crash-looping real container never reports
// a successful start.
func TestNginxDockerCrashLoopStart(t *testing.T) {
	f := newNdFixture(t, "ndtc98")
	bad := filepath.Join(ndConfD, "ndtc98-invalid.conf")
	t.Cleanup(func() {
		_ = os.Remove(bad)
		if out, err := sh(time.Minute, "docker", "update", "--restart", "no", ndName); err != nil {
			t.Errorf("cleanup: docker update --restart no: %v %s", err, out)
		}
	})
	dockerCLI(t, "stop", ndName)
	dockerCLI(t, "update", "--restart", "unless-stopped", ndName)
	mustSh(t, "cp", filepath.Join(ndFixtures, "invalid.conf"), bad)

	// Step 1.
	op := f.run(t, ngxAt+"/actions/start", "{}")
	log := f.opLog(t, op.ID)
	rc := dinspectInt(t, "{{.RestartCount}}")
	t.Logf("start of a crash-looping container: %s %s\noperation log:\n%s\ndocker inspect: %s, RestartCount %d", op.Status,
		ngxProblem(op), log, dinspect(t, "{{.State.Status}}"), rc)
	if op.Status == apitypes.StatusSucceeded || op.Error == nil {
		t.Fatalf("start succeeded: %s", op.Result)
	}
	if !strings.Contains(op.Error.Detail, "[emerg]") && !strings.Contains(log, "[emerg]") {
		t.Fatalf("start failed %s without the container's [emerg] log line", op.Error.Slug())
	}
	if rc < 1 {
		t.Fatalf("RestartCount %d: no crash loop happened", rc)
	}
}

// --- TC-97 ---------------------------------------------------------------

// nginx-docker-runtime TC-97: Host mode in the harness is unchanged after
// the docker suite. It is the last test of this file: every earlier test's
// cleanup has restored runtime: host and removed the containers, the network
// and /srv/nginx. Step 3, the host-mode suite (^TestNginx[^D], nginx_test.go),
// runs after this file in the same integration.test run, unedited; its
// counts are compared with docs/verification/nginx-t1.md's.
func TestNginxDockerHostModeRestored(t *testing.T) {
	if out, err := sh(time.Minute, "docker", "ps", "-aq", "--filter", "name=^/("+ndName+"|"+ndUpstream+")$"); err == nil &&
		strings.TrimSpace(out) != "" {
		t.Fatalf("containers left by the docker suite: %s", out)
	}
	if exists(ndRoot) {
		t.Fatalf("%s left by the docker suite", ndRoot)
	}
	d := newNgxDaemon(t, "ndtc97", "", "")

	// Step 1.
	r := runNexus(d.home, "nginx", "get", "--output", "json")
	t.Logf("nexus nginx get --output json: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	var items []ngxspec.Service
	if err := json.Unmarshal([]byte(r.stdout), &items); r.code != 0 || err != nil || len(items) != 1 {
		t.Fatalf("nexus nginx get: exit %d, %v", r.code, err)
	}
	sp := items[0].Properties
	if sp.InitSystem != string(detectedInit()) || sp.Service != "nginx" || sp.IncludeDir != ngxIncludeDir() {
		t.Fatalf("status %+v, want initSystem %s, service nginx, includeDir %s", sp, detectedInit(), ngxIncludeDir())
	}

	// Step 2.
	pc := ndProvider(t, d.nexusdInstance, true)
	t.Logf("capability: nginx %s, details %v", pc.Status, pc.Details)
	if pc.Status != apitypes.ProviderEnabled || pc.Details["initSystem"] != string(detectedInit()) ||
		pc.Details["service"] != "nginx" {
		t.Fatalf("capability: nginx %s %q details %v", pc.Status, pc.Reason, pc.Details)
	}
	t.Logf("step 3: the host-mode suite ^TestNginx[^D] runs after this file in the same integration.test run")
}
