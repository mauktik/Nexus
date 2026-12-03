// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// Stubs of planning/nginx-docker-runtime/test-cases.md TC-61, TC-62, TC-63
// (WI 3.3), TC-72 (WI 4.3), TC-86 (WI 5.4) and TC-99 to TC-103 (WI 6.2).
// The architecture names no docs test file, so the docs cases live here, in
// the feature's one buildsys file. Where the case needs only files and tools
// that exist today, the body is complete and the owning developer deletes
// the t.Skip line; otherwise the body comment is the case's Setup, Steps
// and Expected. An un-skipped passing test is the GREEN signal
// (test-strategy.md, RED Stub Style).

package buildsys

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const (
	nginxDockerCheck   = "test/live/nginx-docker-check.sh"
	nginxDockerLiveDoc = "docs/verification/nginx-docker-live.md"
	// nginxDockerEvidence globs every file the feature commits as evidence
	// (test-strategy.md, CI Integration). TC-99 scans all of them.
	nginxDockerEvidence = "docs/verification/nginx-docker-*"
)

// ndDocRanges are the IPv4 ranges a public file may name (CON-1): loopback,
// the unspecified address and the three documentation ranges.
var ndDocRanges = []string{"127.0.0.0/8", "0.0.0.0/32", "192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24"}

var (
	ndIPv4RE = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)
	ndIPv6RE = regexp.MustCompile(`(?i)\b[0-9a-f]{0,4}(?::[0-9a-f]{0,4}){2,7}\b`)
	// A name with a public or LAN-style top-level domain.
	ndHostRE = regexp.MustCompile(`(?i)\b(?:[a-z0-9-]+\.)+(?:com|net|org|io|dev|lan|local|home|internal|arpa|localdomain)\b`)
	// A macOS home directory; only the placeholder devuser may appear.
	ndUsersRE = regexp.MustCompile(`/Users/([A-Za-z0-9._-]+)`)
)

// ndScanSensitive fails the test for any IP literal outside the CON-1
// ranges, any hostname that is not example.com or a subdomain of it, and any
// macOS home directory other than the devuser placeholder.
func ndScanSensitive(t *testing.T, where, text string) {
	t.Helper()
	var nets []*net.IPNet
	for _, c := range ndDocRanges {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			t.Fatal(err)
		}
		nets = append(nets, n)
	}
	for _, m := range ndIPv4RE.FindAllString(text, -1) {
		ip := net.ParseIP(m)
		if ip == nil {
			continue // a version string such as 1.27.300.1
		}
		ok := false
		for _, n := range nets {
			ok = ok || n.Contains(ip)
		}
		if !ok {
			t.Errorf("%s names the IPv4 address %s (CON-1: loopback and documentation ranges only)", where, m)
		}
	}
	_, doc6, _ := net.ParseCIDR("2001:db8::/32")
	for _, m := range ndIPv6RE.FindAllString(text, -1) {
		ip := net.ParseIP(m)
		if ip == nil || ip.To4() != nil || !strings.Contains(m, "::") && strings.Count(m, ":") < 7 {
			continue // a time such as 12:30:45, or not an address
		}
		if !ip.IsLoopback() && !ip.IsUnspecified() && !doc6.Contains(ip) {
			t.Errorf("%s names the IPv6 address %s (CON-1)", where, m)
		}
	}
	for _, m := range ndHostRE.FindAllString(text, -1) {
		l := strings.ToLower(m)
		if l != "example.com" && !strings.HasSuffix(l, ".example.com") {
			t.Errorf("%s names the host %s (CON-1: example.com only)", where, m)
		}
	}
	for _, m := range ndUsersRE.FindAllStringSubmatch(text, -1) {
		if m[1] != "devuser" {
			t.Errorf("%s names the home directory %s (CON-1: /Users/devuser only)", where, m[0])
		}
	}
}

// ndEvidenceFiles returns every regular file under nginxDockerEvidence,
// relative to root. Before the WIs that commit evidence it returns none.
func ndEvidenceFiles(t *testing.T, root string) []string {
	t.Helper()
	tops, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(nginxDockerEvidence)))
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, top := range tops {
		err := filepath.WalkDir(top, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Type().IsRegular() {
				rel, _ := filepath.Rel(root, p)
				files = append(files, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", top, err)
		}
	}
	return files
}

// nginx-docker-runtime TC-61: docs/nginx.md documents running nginx in Docker
// Owner WI 3.3. Type: unit. Requirements: FR-16, CON-1, ASM-5 (OQ-5), OOS-3, OOS-4.
func TestNginxDockerDocsPart1(t *testing.T) {
	doc := readDoc(t, "docs/nginx.md")
	sec := section(doc, "Running nginx in Docker")
	if sec == "" {
		t.Fatal(`docs/nginx.md has no "Running nginx in Docker" section`)
	}
	requireAll(t, `docs/nginx.md "Running nginx in Docker"`, sec,
		"runtime", "container.name", "container.includeDir", "container.nginx", "/usr/sbin/nginx",
		"/srv/nginx", "/etc/nginx", "/srv/nginx/conf.d", "/etc/nginx/conf.d",
		"stop grace", "StopTimeout", "PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "initSystem: docker",
		"nginx-not-running", "rootless", "userns-remap", "not supported", "nexus container")
	// The interim "not yet supported" lines are gone: TC-72 retired reload
	// and enabled-site changes, and TC-86 retires whatIf and disabled sites.
	if !strings.Contains(sec, "PID 1") && !strings.Contains(sec, "main process") {
		t.Error(`the docker section does not say nginx must be the container's main process (OOS-4)`)
	}

	// The Configuration table gains a Runtime column: host, docker or both.
	conf := section(doc, "Configuration")
	var header []string
	col := -1
	for _, l := range strings.Split(conf, "\n") {
		if !strings.HasPrefix(l, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(l, "| "), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		switch {
		case header == nil:
			header = cells
			for i, c := range cells {
				if c == "Runtime" {
					col = i
				}
			}
			if col < 0 {
				t.Fatalf("the Configuration table has no Runtime column: %q", header)
			}
		case strings.HasPrefix(cells[0], "---"):
		default:
			if col >= len(cells) || (cells[col] != "host" && cells[col] != "docker" && cells[col] != "both") {
				t.Errorf("Configuration row %q: Runtime is not host, docker or both", l)
			}
		}
	}

	// Every top-level bullet of Requirements carries a runtime marker.
	req := section(doc, "Requirements")
	var bullets []string
	for _, l := range strings.Split(req, "\n") {
		switch {
		case strings.HasPrefix(l, "- "):
			bullets = append(bullets, l)
		case len(bullets) > 0 && strings.HasPrefix(l, "  "):
			bullets[len(bullets)-1] += " " + strings.TrimSpace(l)
		}
	}
	if len(bullets) == 0 {
		t.Fatal("the Requirements section has no bullets")
	}
	for _, b := range bullets {
		if !strings.Contains(b, "(host)") && !strings.Contains(b, "(docker)") && !strings.Contains(b, "(both)") {
			t.Errorf("Requirements bullet has no (host), (docker) or (both) marker: %.80s", b)
		}
	}

	pt := section(doc, "Problem types")
	for _, l := range strings.Split(pt, "\n") {
		if strings.HasPrefix(l, "| `nginx-not-running`") && !strings.Contains(l, "docker") {
			t.Errorf("the Problem types row for nginx-not-running does not mention docker: %s", l)
		}
	}
	ndScanSensitive(t, "docs/nginx.md docker section", sec)
}

// nginx-docker-runtime TC-62: The default yaml's commented docker example is a valid configuration
// with placeholders only
// Owner WI 3.3. Type: unit. Requirements: FR-16, CON-1.
func TestDefaultYAMLDockerExample(t *testing.T) {
	root := repoRoot(t)
	data := readDoc(t, "deploy/nexusd.default.yaml")
	var block []string
	in, begun, ended := false, false, false
	for _, l := range strings.Split(data, "\n") {
		switch strings.TrimSpace(l) {
		case ndYAMLBegin:
			in, begun = true, true
			continue
		case ndYAMLEnd:
			in, ended = false, true
		}
		if !in {
			continue
		}
		i := strings.Index(l, "# ")
		if i < 0 || strings.TrimSpace(l[:i]) != "" {
			t.Fatalf("a line of the docker example is not a comment: %q", l)
		}
		block = append(block, l[:i]+l[i+2:])
	}
	if !begun || !ended || len(block) == 0 {
		t.Fatalf("deploy/nexusd.default.yaml has no docker example between %q and %q", ndYAMLBegin, ndYAMLEnd)
	}
	text := strings.Join(block, "\n")

	// The block is the providers.nginx keys of the example: merge them into
	// a copy of the default file and validate it.
	var ex map[string]any
	if err := yaml.Unmarshal([]byte(text), &ex); err != nil {
		t.Fatalf("the docker example is not YAML: %v\n%s", err, text)
	}
	exNginx, ok := ex["nginx"].(map[string]any)
	if !ok || len(ex) != 1 {
		t.Fatalf("the docker example must be one nginx: section, got %v", ex)
	}
	var def map[string]any
	if err := yaml.Unmarshal([]byte(data), &def); err != nil {
		t.Fatal(err)
	}
	provs, _ := def["providers"].(map[string]any)
	defNginx, _ := provs["nginx"].(map[string]any)
	if defNginx == nil {
		t.Fatal("deploy/nexusd.default.yaml has no providers.nginx")
	}
	ndMerge(defNginx, exNginx)
	merged, err := yaml.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(t.TempDir(), "nexusd.yaml")
	if err := os.WriteFile(cfg, merged, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := run(t, root, nil, "go", "run", "./cmd/nexusd", "validate-config", "--config", cfg); code != 0 {
		t.Fatalf("validate-config of the default file with the docker example exited %d:\n%s", code, out)
	}

	// Placeholders only (CON-1).
	ctr, _ := defNginx["container"].(map[string]any)
	if defNginx["runtime"] != "docker" || defNginx["includeDir"] != "/srv/nginx/conf.d" || ctr["name"] != "nginx" ||
		ctr["includeDir"] != "/etc/nginx/conf.d" {
		t.Errorf("the docker example is not runtime docker, includeDir /srv/nginx/conf.d, container nginx at "+
			"/etc/nginx/conf.d: %v", defNginx)
	}
	ndScanSensitive(t, "the default yaml's docker example", text)
	allowed := map[string]bool{"/srv/nginx/conf.d": true, "/etc/nginx/conf.d": true, "/usr/sbin/nginx": true,
		"/run/docker.sock": true}
	for _, m := range ndAbsPathRE.FindAllStringSubmatch(text, -1) {
		if !allowed[m[1]] {
			t.Errorf("the docker example names the path %s (placeholders only)", m[1])
		}
	}
}

// The marker comments around the default yaml's docker example.
const (
	ndYAMLBegin = "# docker example: begin"
	ndYAMLEnd   = "# docker example: end"
)

// ndAbsPathRE finds an absolute path in YAML text.
var ndAbsPathRE = regexp.MustCompile(`(?:^|[\s:"'=])(/[A-Za-z0-9._/-]+)`)

// ndMerge sets every key of src in dst, merging nested maps.
func ndMerge(dst, src map[string]any) {
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				ndMerge(dm, sm)
				continue
			}
		}
		dst[k] = v
	}
}

// nginx-docker-runtime TC-63: Spec descriptions mention docker, and the generated references are
// current
// Owner WI 3.3. Type: unit. Requirements: FR-16, OQ-4.
func TestNginxSpecMentionsDocker(t *testing.T) {
	api := readDoc(t, "docs/api.md")
	requireAll(t, "docs/api.md", api,
		"systemd, openrc or docker",
		"inside the container with runtime: docker")
	// The sentences WI 3.3 writes in spec.go, each in its own op's section.
	for _, c := range []struct{ op, want string }{
		{"GET /v1/providers/nginx/service`", "or docker with the nginx container's name as the service"},
		{"POST /v1/providers/nginx/actions/test`", "inside the container with runtime: docker"},
		{"POST /v1/providers/nginx/actions/start`", "With runtime: docker the container is started through the " +
			"Docker Engine"},
		{"POST /v1/providers/nginx/actions/stop`", "With runtime: docker the container is stopped through the " +
			"Docker Engine"},
		{"POST /v1/providers/nginx/actions/restart`", "With runtime: docker the container is restarted through " +
			"the Docker Engine"},
	} {
		sec := section(api, c.op)
		if sec == "" {
			t.Errorf("docs/api.md has no section for %s", c.op)
			continue
		}
		requireAll(t, "docs/api.md "+c.op, sec, c.want)
	}
	for _, page := range []string{"docs/cli/nexus_nginx_start.md", "docs/cli/nexus_nginx_stop.md",
		"docs/cli/nexus_nginx_restart.md", "docs/cli/nexus_nginxconfig_test.md", "docs/cli/nexus_nginx_get.md"} {
		requireAll(t, page, readDoc(t, page), "runtime: docker")
	}
	// The existing gendocs_test.go docs-check guard keeps docs/api.md,
	// docs/cli/* and docs/mcp.md current.
}

// nginx-docker-runtime TC-72: docs/nginx.md documents docker reload and outcome-unknown
// Owner WI 4.3. Type: unit. Requirements: FR-16, FR-9 (as amended) (D-15, A-31, A-56).
func TestNginxDockerDocsPart2(t *testing.T) {
	doc := readDoc(t, "docs/nginx.md")
	// D-15: a SIGHUP by pidfd from the host to the identified master, after
	// the identity re-check; no Engine call and no restart; the master is
	// identified in the container's PID namespace. A-56: unlike docker kill
	// -s HUP, unless-stopped stays in force. A-31: Linux 5.3 (pidfd_open).
	requireAll(t, `docs/nginx.md "Reload verification"`, section(doc, "Reload verification"),
		"SIGHUP", "pidfd", "still that process", "not through the Docker Engine", "not a restart",
		"container's PID namespace", "initExitCode", "docker kill -s HUP", "unless-stopped", "Linux 5.3",
		"pidfd_open", "paused container is not reloaded")
	requireAll(t, `docs/nginx.md "What outcome-unknown means"`, section(doc, "outcome-unknown` means"),
		"runtime: docker", "restarted", "replaced")
	// The option-(a) warning of A-53 was not chosen (D-15).
	for _, w := range []string{"will not restart", "until the next start"} {
		if strings.Contains(oneLine(doc), w) {
			t.Errorf("docs/nginx.md says %q: a docker reload leaves the restart policy in force (A-56)", w)
		}
	}
	requireAll(t, "docs/api.md", readDoc(t, "docs/api.md"),
		"with runtime: docker a SIGHUP to the container's main process")
	sec := section(doc, "Running nginx in Docker")
	for _, l := range strings.Split(sec, "\n") {
		if strings.Contains(l, "not yet supported") && (strings.Contains(l, "reload") || strings.Contains(l, "enabled")) {
			t.Errorf("the docker section still says reload or enabled-site changes are not yet supported: %s", l)
		}
	}
}

// nginx-docker-runtime TC-86: docs describe the docker shadow test and its security boundary
// Owner WI 5.4. Type: unit. Requirements: FR-16, OQ-3 (revised) (D-13, A-42; reviews F27, F28).
func TestNginxDockerDocsPart3(t *testing.T) {
	doc := readDoc(t, "docs/nginx.md")
	val := section(doc, "Validation: live and shadow tests")
	requireAll(t, `docs/nginx.md "Validation: live and shadow tests"`, val,
		"mount, network, UTS, IPC and PID namespaces", "docker exec", "user namespace", "private copy",
		"tmpfs", "container.includeDir", "cgroup", "/proc", "resolv",
		"its own child", "container's own `/proc`", "same directory", "briefly a process of the container",
		// NFR-1: host mode's shadow test is unchanged.
		"host's own nginx", "unchanged")
	// WI 5.4's four parts (D-13; reviews F27, F28): how it runs, what
	// confines it, what remains (A-42's seven items), and that the trust
	// needed is the container's own.
	secText := []string{
		// How it runs.
		"container.nginx", "writable layer", "uid 0", "cgroup", "bounding set", "no_new_privs", "AppArmor", "seccomp",
		// What confines it.
		"signals", "System V IPC", "POSIX message queues", "masked", "block device", "pids limit", "memory limit",
		"keyctl", "add_key", "request_key", "clone3", "userfaultfd", "perf_event_open", "bpf", "io_uring", "personality",
		"stdin, stdout and stderr",
		// What remains: the seven residuals.
		"SELinux", "are refused", "cgroup namespace", "/proc/<pid>/root", "visible", "pids limit",
		// Item 5, parentage, as A-42 item 5 was reworded after WI 1.4 with
		// the A-50 fallback.
		"no death signal of its own", "another PID namespace", "process group", "nothing outlives the test",
		"without a `SIGTERM`", "OOM killer", "receives `SIGTERM`", "both `nexusd` processes die",
		"runs to its own end", "the container's stop kills it", "host's init reaps it, not the container's init",
		"parent PID reads 0",
		// The trust sentence.
		"container's own",
	}
	// D-12's text, which D-13 replaced, and the parentage claims WI 1.4
	// falsified: none of it may remain.
	staleText := []string{"minimal /proc", "minimal `/proc`", "read-only tmpfs", "already implies",
		"not to be malicious", "shadowCapAllow", "four capabilities", "container's init reaps",
		"always dies with its parent", "dies with its parent"}
	for _, d := range []struct{ name, text string }{
		{`docs/nginx.md "Security"`, section(doc, "Security")},
		{"docs/security.md", readDoc(t, "docs/security.md")},
	} {
		requireAll(t, d.name, d.text, secText...)
		folded := oneLine(d.text)
		for _, old := range staleText {
			if strings.Contains(folded, old) {
				t.Errorf("%s still holds the replaced text %q (D-13, A-50)", d.name, old)
			}
		}
	}
	// Every docker operation ships: the phrase is gone from the whole page,
	// the Problem types table included.
	for _, l := range strings.Split(doc, "\n") {
		if strings.Contains(l, "not yet supported") {
			t.Errorf(`docs/nginx.md still says "not yet supported": %.120s`, l)
		}
	}
}

// nginx-docker-runtime TC-99: The live gate script lints as POSIX sh and carries no sensitive data
// Owner WI 6.2. Type: unit. Requirements: NFR-5, CON-1, CON-7.
func TestNginxDockerCheckScriptLints(t *testing.T) {
	root := repoRoot(t)
	path := filepath.Join(root, nginxDockerCheck)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", nginxDockerCheck, err)
	}
	text := string(b)
	const head = "#!/bin/sh\n# SPDX-FileCopyrightText: 2026 Mauktik Gandhi\n# SPDX-License-Identifier: Apache-2.0\n"
	if !strings.HasPrefix(text, head) {
		t.Errorf("%s does not start with #!/bin/sh and the SPDX header", nginxDockerCheck)
	}
	for _, parser := range [][]string{{"sh", "-n"}, {"dash", "-n"}, {"busybox", "sh", "-n"}} {
		if _, err := exec.LookPath(parser[0]); err != nil {
			t.Logf("%s not on PATH: parse skipped", parser[0])
			continue
		}
		if out, err := exec.Command(parser[0], append(parser[1:], path)...).CombinedOutput(); err != nil {
			t.Errorf("%s rejects %s: %v\n%s", strings.Join(parser, " "), nginxDockerCheck, err, out)
		}
	}
	// The forbidden constructs of posix_sh_test.go's TestDeployScriptsArePOSIX.
	forbidden := map[string]*regexp.Regexp{
		"[[ ]]":            regexp.MustCompile(`\[\[`),
		"pipefail":         regexp.MustCompile(`pipefail`),
		"local":            regexp.MustCompile(`(^|[;&|\s])local\s`),
		"$'...'":           regexp.MustCompile(`\$'`),
		"array assignment": regexp.MustCompile(`^\s*\w+=\(`),
		"function keyword": regexp.MustCompile(`(^|\s)function\s+\w+`),
		"here-string":      regexp.MustCompile(`<<<`),
		"source":           regexp.MustCompile(`(^|[;&|\s])source\s`),
		"&>":               regexp.MustCompile(`&>`),
		"${v:off}":         regexp.MustCompile(`\$\{\w+:[0-9]`),
	}
	for i, line := range strings.Split(text, "\n") {
		code := line
		if j := strings.Index(code, "#"); j >= 0 && (j == 0 || code[j-1] == ' ' || code[j-1] == '\t') {
			code = code[:j]
		}
		for name, re := range forbidden {
			if re.MatchString(code) {
				t.Errorf("%s:%d uses %s (not POSIX sh): %s", nginxDockerCheck, i+1, name, line)
			}
		}
	}
	if _, err := exec.LookPath("shellcheck"); err == nil {
		if out, err := exec.Command("shellcheck", "-s", "sh", path).CombinedOutput(); err != nil {
			t.Errorf("shellcheck -s sh %s: %v\n%s", nginxDockerCheck, err, out)
		}
	} else {
		t.Logf("shellcheck not on PATH: lint of %s skipped", nginxDockerCheck)
	}
	ndScanSensitive(t, nginxDockerCheck, text)
	// Every committed evidence file: the live page and transcript, the T1
	// page and logs, and the harness logs including nginx-root.log.
	for _, rel := range ndEvidenceFiles(t, root) {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		ndScanSensitive(t, rel, string(b))
	}
}

// nginx-docker-runtime TC-100: The live script without --yes only plans, and changes nothing
// Owner WI 6.2. Type: integration. Requirements: NFR-5.
func TestNginxDockerCheckPlanOnly(t *testing.T) {
	root := repoRoot(t)
	sh := ndShims(t)
	// No NEXUS_TOKEN and no flags: the plan only.
	env := append(envWithout("NEXUS_TOKEN", "NEXUS_URL", "NEXUS_HOST", "NGINX_DOCKER_CHECK_TOKEN_FD"),
		"PATH="+sh.dir+":/usr/bin:/bin", "NGINX_DOCKER_CHECK_STATE="+sh.state, "TMPDIR="+sh.work)
	out, code := run(t, sh.work, env, "sh", filepath.Join(root, nginxDockerCheck))
	t.Logf("sh %s: exit %d\n%s", nginxDockerCheck, code, out)
	if code != 0 {
		t.Errorf("the plan-only run exited %d, want 0", code)
	}
	if !strings.Contains(out, "== Plan") || !strings.Contains(out, "nothing was changed") {
		t.Errorf("the plan-only run did not print the plan and say nothing was changed")
	}
	calls := sh.calls(t)
	if !strings.Contains(calls, "docker ") {
		t.Errorf("the plan-only run made no read-only docker call, so the scan below proves nothing:\n%s", calls)
	}
	for _, p := range ndMutatingCalls(calls) {
		t.Errorf("the plan-only run made a changing call: %s", p)
	}
}

// ndMutatingCalls returns every line of a shim call log that changes nginx,
// a site or the container (TC-100).
func ndMutatingCalls(calls string) []string {
	nexusRE := regexp.MustCompile(`^nexus .*\b(nginx (start|stop|restart|reload)|nginxsite (add|update|start|stop))\b`)
	dockerRE := regexp.MustCompile(`^docker (stop|start|restart|update|kill|rm|run|create|pause|unpause)\b`)
	var bad []string
	for _, l := range strings.Split(calls, "\n") {
		f := strings.Fields(l)
		switch {
		case nexusRE.MatchString(l), dockerRE.MatchString(l):
			bad = append(bad, l)
		case len(f) >= 2 && f[0] == "docker" && f[1] == "exec":
			// docker exec CONTAINER CMD ...: only cat and ls read.
			if len(f) < 4 || (f[3] != "cat" && f[3] != "ls") {
				bad = append(bad, l)
			}
		}
	}
	return bad
}

// ndShim is a PATH directory of shims for the live script: each appends
// its name and argv to calls.log, dumps its environment to env.<name>.<pid>,
// and answers with canned output, as an official nginx container managed by
// nexusd with runtime: docker would. Every value is a placeholder.
type ndShim struct {
	dir, work, log string
	// state is the script's state directory (NGINX_DOCKER_CHECK_STATE),
	// so a run never touches /var/lib.
	state string
	// sum is what the sha256sum shim prints for every input, so the
	// installed binary's sum; the run passes it as --release-sha256.
	sum string
}

func (s ndShim) calls(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(s.log)
	if err != nil {
		t.Fatalf("read the shim call log: %v", err)
	}
	return string(b)
}

func ndShims(t *testing.T) ndShim {
	t.Helper()
	tmp := t.TempDir()
	s := ndShim{dir: filepath.Join(tmp, "bin"), work: filepath.Join(tmp, "work"), log: filepath.Join(tmp, "calls.log"),
		state: filepath.Join(tmp, "state"), sum: strings.Repeat("b2", 32)}
	// The bind source and the include directory, on "the host": a temporary
	// directory, so the script's ls, sha256sum and rm act there only.
	srv := filepath.Join(tmp, "srv")
	inc := filepath.Join(srv, "conf.d")
	for _, d := range []string{s.dir, s.work, inc} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if strings.ContainsAny(tmp, "'\"\\ ") {
		t.Skipf("the temporary directory %q holds a character the shims cannot quote", tmp)
	}
	// The nexus shim hashes what host add reads on stdin with a real hasher,
	// found before the shims shadow sha256sum.
	hasher := ""
	if p, err := exec.LookPath("sha256sum"); err == nil {
		hasher = p
	} else if p, err := exec.LookPath("shasum"); err == nil {
		hasher = p + " -a 256"
	} else {
		t.Skip("neither sha256sum nor shasum is on PATH")
	}
	const opID = "0f0f0f0f-1111-2222-3333-444455556666"
	commit := strings.Repeat("a1", 20)
	digest := "nginx@sha256:" + strings.Repeat("c3", 32)
	// The CLI's JSON, keys sorted as it prints them.
	nginxGet := `{"host":"nginx-check","id":"/providers/nginx/service/nginx","name":"nginx","properties":` +
		`{"disabledSuffix":".disabled","includeDir":"` + inc + `","includeSuffix":".conf","initSystem":"docker",` +
		`"mainPid":4242,"service":"nginx","state":"running","version":"1.30.8"},"type":"service"}`
	caps := `{"apiVersion":"v1","host":"nginx-check","id":"h","initSystem":"systemd","providers":[` +
		`{"actions":["update"],"details":{"initSystem":"systemd"},"name":"host","resourceTypes":["host"],"status":"enabled"},` +
		`{"actions":["reload"],"details":{"includeDir":"` + inc + `","initSystem":"docker","service":"nginx"},` +
		`"name":"nginx","resourceTypes":["service","sites"],"status":"enabled"}],"version":"v0.2.0-rc1"}`
	shims := map[string]string{
		// A site write lands in the include directory, as nexusd's would
		// (without its test and rollback), so the readbacks find a file.
		"nexus": `case "$*" in
*"host add"*) tok=$(cat); printf '%s' "$tok" | ` + hasher + ` | cut -d' ' -f1 >"$D/hostadd.sha"; echo added ;;
*--version*) echo "nexus v0.2.0-rc1" ;;
*"nexusd get"*) echo '{"host":"nginx-check","id":"/providers/nexusd/daemons/nexusd","name":"nexusd","properties":{"configPath":"/etc/nexus/nexusd.yaml","executablePath":"/usr/local/bin/nexusd","previous":{"path":"","present":false,"version":""},"startedAt":"2026-12-02T00:00:00Z","version":"v0.2.0-rc1"},"type":"daemons"}' ;;
*"capability get"*) echo '` + caps + `' ;;
*"nginx get"*) echo '` + nginxGet + `' ;;
*nginxsite*--no-wait*)
	wi= verb= name= c=
	while [ $# -gt 0 ]; do
		case $1 in
		nginxsite) verb=$2 name=$3; shift 2 ;;
		--content) c=$2; shift ;;
		--what-if) wi=1 ;;
		esac
		shift
	done
	f='` + inc + `'/$name.conf
	if [ -z "$wi" ]; then
		case $verb in
		add | update) if [ -e "$f.disabled" ]; then printf '%s' "$c" >"$f.disabled"; else printf '%s' "$c" >"$f"; fi ;;
		stop) mv "$f" "$f.disabled" ;;
		start) mv "$f.disabled" "$f" ;;
		esac
	fi
	echo '{"id":"` + opID + `","status":"Queued"}' ;;
*--no-wait*) echo '{"id":"` + opID + `","status":"Queued"}' ;;
*"operation get"*--filter*) ;;
*"operation get"*) echo '{"id":"` + opID + `","status":"Succeeded","result":{"whatIf":true,"valid":true}}' ;;
esac`,
		// curl in the container answers with the enabled site's marker.
		"docker": `case "$*" in
version*) echo 27.3.1 ;;
"inspect -f {{.Image}} nginx") echo sha256:` + strings.Repeat("d4", 32) + ` ;;
"image inspect"*) echo ` + digest + ` ;;
*"inspect -f {{range .Mounts}}"*) echo "bind ` + srv + ` /etc/nginx" ;;
*"inspect -f {{json .Mounts}}"*) echo '[{"Type":"bind","Source":"` + srv + `","Destination":"/etc/nginx"}]' ;;
*"inspect -f {{.State.Status}}"*) echo "running 4242 2026-12-02T00:00:00.000000000Z 0" ;;
info*) echo '["name=seccomp,profile=builtin"]' ;;
"exec nginx curl --version") echo "curl 8.14.1" ;;
"exec nginx curl "*) for f in '` + inc + `'/nexus-check-*.conf; do [ -f "$f" ] && sed -n 's/.*return 200 "\([^"\\]*\).*/\1/p' "$f"; done ;;
esac`,
		"ssh":       `exit 255`,
		"curl":      `:`,
		"sha256sum": `last=-; for a in "$@"; do last=$a; done; [ $# -gt 0 ] || cat >/dev/null; echo "` + s.sum + `  $last"`,
		"id":        `echo 0`,
		"pidof":     `echo 4242`,
		"uname":     `echo 6.1.0-18-amd64`,
		"git":       `case "$*" in *rev-parse*) echo ` + commit + ` ;; *) exit 1 ;; esac`,
	}
	for name, body := range shims {
		text := "#!/bin/sh\nD='" + tmp + "'\necho \"" + name + " $*\" >>\"$D/calls.log\"\nenv >\"$D/env." + name +
			".$$\"\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(s.dir, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(s.log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

// nginx-docker-runtime TC-101: NEXUS_TOKEN never reaches a child environment or the transcript
// Owner WI 6.2. Type: integration. Requirements: NFR-5, CON-1.
func TestNginxDockerCheckTokenHandling(t *testing.T) {
	root := repoRoot(t)
	sh := ndShims(t)
	tok := "nexus-tok-" + strings.Repeat("5e", 8) + fmt.Sprint(os.Getpid())
	transcript := filepath.Join(sh.work, "t.txt")
	// Plain http (set on purpose, as the script allows) needs no
	// fingerprint read from nexusd on the host.
	env := append(envWithout("NEXUS_TOKEN", "NEXUS_URL", "NEXUS_HOST", "NGINX_DOCKER_CHECK_TOKEN_FD"),
		"PATH="+sh.dir+":/usr/bin:/bin", "NEXUS_TOKEN="+tok, "NEXUS_URL=http://127.0.0.1:7443",
		"NGINX_DOCKER_CHECK_STATE="+sh.state, "TMPDIR="+sh.work)
	out, code := run(t, sh.work, env, "sh", filepath.Join(root, nginxDockerCheck), "--yes", "--transcript", transcript,
		"--release-sha256", sh.sum)
	t.Logf("sh %s --yes: exit %d\n%s", nginxDockerCheck, code, out)
	if strings.Contains(out, tok) {
		t.Errorf("the script's output holds the token")
	}
	b, err := os.ReadFile(transcript)
	if err != nil {
		t.Fatalf("read the transcript: %v", err)
	}
	text := string(b)
	if strings.Contains(text, tok) {
		t.Errorf("the transcript holds the token")
	}
	// The run went past step 0 to the verdict writer, so every step's
	// children were started.
	// Item 1 reads only shim answers that agree, so it passes: the
	// capability and nexusd answers are parsed in the CLI's own key order.
	for _, want := range []string{"## Run identity", "RESULT item-1: PASS", "NFR-5 item 6", "== Cleanup"} {
		if !strings.Contains(text, want) {
			t.Errorf("the transcript has no %q: the shim run did not reach every step", want)
		}
	}
	dumps, err := filepath.Glob(filepath.Join(filepath.Dir(sh.log), "env.*"))
	if err != nil || len(dumps) == 0 {
		t.Fatalf("no shim environment dump (%v)", err)
	}
	for _, d := range dumps {
		b, err := os.ReadFile(d)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), tok) {
			t.Errorf("%s: a child's environment holds the token", filepath.Base(d))
		}
	}
	got, err := os.ReadFile(filepath.Join(filepath.Dir(sh.log), "hostadd.sha"))
	if err != nil {
		t.Fatalf("nexus host add was not called with the token on stdin: %v", err)
	}
	if want := fmt.Sprintf("%x", sha256.Sum256([]byte(tok))); strings.TrimSpace(string(got)) != want {
		t.Errorf("nexus host add read sha256 %s on stdin, want the token's %s", strings.TrimSpace(string(got)), want)
	}
	if regexp.MustCompile(`(?m)^nexus .*` + regexp.QuoteMeta(tok)).MatchString(sh.calls(t)) {
		t.Errorf("the token is in a nexus argv")
	}
}

// ndIdentityLabels are the "Run identity" lines of the live page
// (test-cases.md TC-102, filled by TC-L0 and TC-L7).
var ndIdentityLabels = []string{
	"nexusd version", "nexusd commit", "PR head", "installed binary sha256",
	"release binary sha256", "kernel", "Engine version", "image digest",
}

var (
	ndStatusRE  = regexp.MustCompile("(?m)^\\*\\*Status: `([a-z-]+)`")
	ndHex40RE   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	ndHex64RE   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	ndTagRE     = regexp.MustCompile(`^v\d+\.\d+\.\d+(-rc\d+)?$`)
	ndKernelRE  = regexp.MustCompile(`^(\d+)\.(\d+)`)
	ndDigestRE  = regexp.MustCompile(`^nginx@sha256:[0-9a-f]{64}$`)
	ndNFR5Items = 6
)

// ndField returns the value of the first "- <label>: <value>" line in text.
func ndField(text, label string) (string, bool) {
	m := regexp.MustCompile(`(?m)^- ` + regexp.QuoteMeta(label) + `:[ \t]*(.*?)[ \t]*$`).FindStringSubmatch(text)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// ndLivePageProblems is the TC-102 gate. It returns every reason the page
// is malformed, or, when it says passed, every reason the evidence does not
// bind to the shipped binary or does not pass. An empty result accepts it.
func ndLivePageProblems(doc string) []string {
	var p []string
	add := func(f string, a ...any) { p = append(p, fmt.Sprintf(f, a...)) }

	status := ""
	if m := ndStatusRE.FindStringSubmatch(doc); m == nil {
		add("no **Status: `...`** line")
	} else if status = m[1]; status != "pending-live-gate" && status != "passed" {
		add("status %q, want pending-live-gate or passed", status)
	}
	id := section(doc, "Run identity")
	if id == "" {
		add(`no "Run identity" section`)
	}
	vals := map[string]string{}
	for _, l := range ndIdentityLabels {
		v, ok := ndField(id, l)
		if !ok {
			add("Run identity has no %q line", l)
			continue
		}
		vals[l] = v
	}
	verdicts := map[int]string{}
	for i := 1; i <= ndNFR5Items; i++ {
		item := section(doc, fmt.Sprintf("NFR-5 item %d", i))
		if item == "" {
			add("no NFR-5 item %d checklist heading", i)
			continue
		}
		for _, f := range []string{"expected", "observed", "verdict"} {
			v, ok := ndField(item, f)
			if !ok {
				add("NFR-5 item %d has no %q line", i, f)
				continue
			}
			if f == "verdict" {
				verdicts[i] = v
			}
		}
	}
	if status != "passed" {
		return p
	}

	if n := strings.Count(doc, "______"); n > 0 {
		add("says passed but %d slot(s) are still blank", n)
	}
	for i := 1; i <= ndNFR5Items; i++ {
		if v, ok := verdicts[i]; ok && v != "pass" {
			add("says passed but NFR-5 item %d verdict is %q", i, v)
		}
	}
	c, h := vals["nexusd commit"], vals["PR head"]
	switch {
	case !ndHex40RE.MatchString(c) || !ndHex40RE.MatchString(h):
		add("nexusd commit %q and PR head %q must both be 40 lowercase hex digits", c, h)
	case c != h:
		add("nexusd commit %s is not the PR head %s: the run did not exercise the code the PR merges", c, h)
	}
	is, rs := vals["installed binary sha256"], vals["release binary sha256"]
	switch {
	case !ndHex64RE.MatchString(is) || !ndHex64RE.MatchString(rs):
		add("installed binary sha256 %q and release binary sha256 %q must both be 64 lowercase hex digits", is, rs)
	case is != rs:
		add("installed binary sha256 %s is not the release binary sha256 %s: the run did not exercise the shipped binary", is, rs)
	}
	if v := vals["nexusd version"]; !ndTagRE.MatchString(v) {
		add("nexusd version %q is not exactly a release tag (v<major>.<minor>.<patch>[-rc<n>])", v)
	}
	if m := ndKernelRE.FindStringSubmatch(vals["kernel"]); m == nil {
		add("kernel %q is not a kernel release", vals["kernel"])
	} else {
		var maj, minor int
		fmt.Sscan(m[1], &maj)
		fmt.Sscan(m[2], &minor)
		if maj < 5 || maj == 5 && minor < 3 {
			add("kernel %s is older than 5.3 (A-31)", vals["kernel"])
		}
	}
	if v := vals["image digest"]; !ndDigestRE.MatchString(v) {
		add("image digest %q is not nginx@sha256:<64 hex>", v)
	}
	return p
}

// ndGoodLivePage is a synthetic passed page that the gate accepts. Its
// values are placeholders, never real evidence.
func ndGoodLivePage() string {
	var b strings.Builder
	b.WriteString("# nginx in Docker: live verification\n\n**Status: `passed`**\n\n## Run identity\n\n")
	commit := strings.Repeat("a1", 20)
	sum := strings.Repeat("b2", 32)
	for _, kv := range [][2]string{
		{"nexusd version", "v0.2.0-rc1"}, {"nexusd commit", commit}, {"PR head", commit},
		{"installed binary sha256", sum}, {"release binary sha256", sum},
		{"kernel", "6.1.0-18-amd64"}, {"Engine version", "27.3.1"},
		{"image digest", "nginx@sha256:" + strings.Repeat("c3", 32)},
	} {
		fmt.Fprintf(&b, "- %s: %s\n", kv[0], kv[1])
	}
	b.WriteString("\n## Checklist\n\n")
	for i := 1; i <= ndNFR5Items; i++ {
		fmt.Fprintf(&b, "### NFR-5 item %d\n\n- expected: e%d\n- observed: e%d\n- verdict: pass\n\n", i, i, i)
	}
	return b.String()
}

// nginx-docker-runtime TC-102: The live verification page has its structure and cannot claim a pass
// unless the evidence is bound to the shipped binary and every verdict passes
// Owner WI 6.2. Type: unit. Requirements: NFR-5, CON-1, FR-16.
func TestNginxDockerLiveDoc(t *testing.T) {
	// Step 1 and 2: the gate rejects each defect and accepts the good page.
	good := ndGoodLivePage()
	if p := ndLivePageProblems(good); len(p) != 0 {
		t.Fatalf("the gate rejects the good synthetic page: %q", p)
	}
	commit := strings.Repeat("a1", 20)
	for _, d := range []struct{ name, old, new, want string }{
		{"failing verdict", "- observed: e4\n- verdict: pass", "- observed: e4\n- verdict: fail", "item 4"},
		{"missing verdict", "- observed: e6\n- verdict: pass\n", "- observed: e6\n", "item 6"},
		{"commit is not the PR head", "- PR head: " + commit, "- PR head: " + commit[:39] + "0", "PR head"},
		{"binary sum differs", "- release binary sha256: " + strings.Repeat("b2", 32), "- release binary sha256: " + strings.Repeat("b2", 31) + "b0", "shipped binary"},
		{"old kernel", "- kernel: 6.1.0-18-amd64", "- kernel: 5.2.0", "A-31"},
		{"blank slot", "- observed: e2\n", "- observed: ______\n", "blank"},
		{"dirty version", "- nexusd version: v0.2.0-rc1", "- nexusd version: v0.2.0-rc1-dirty", "release tag"},
		{"describe version", "- nexusd version: v0.2.0-rc1", "- nexusd version: v0.1.0-rc5-3-g1a2b3c4", "release tag"},
	} {
		if strings.Count(good, d.old) != 1 {
			t.Fatalf("%s: the defect's anchor %q is not in the good page exactly once", d.name, d.old)
		}
		p := ndLivePageProblems(strings.Replace(good, d.old, d.new, 1))
		if !strings.Contains(strings.Join(p, "\n"), d.want) {
			t.Errorf("%s: the gate's problems %q do not name %q", d.name, p, d.want)
		}
	}

	// Step 3: the committed page.
	doc := readDoc(t, nginxDockerLiveDoc)
	for _, prob := range ndLivePageProblems(doc) {
		t.Errorf("%s: %s", nginxDockerLiveDoc, prob)
	}
	for _, s := range []string{"What the check proves", "Before you start", "What it touches", "Procedure",
		"An interrupted run", "How the readbacks are done", "Run identity", "Transcript", "Known before the run"} {
		if section(doc, s) == "" {
			t.Errorf("%s has no %q section", nginxDockerLiveDoc, s)
		}
	}
	requireAll(t, nginxDockerLiveDoc+" known-before-run", section(doc, "Known before the run"), "A-3", "A-7", "ASM-1")
	// Each item's expected text is the one the script's verdict writer
	// compares with, so a filled page and a transcript agree.
	script := readDoc(t, nginxDockerCheck)
	for i := 1; i <= ndNFR5Items; i++ {
		m := regexp.MustCompile(fmt.Sprintf(`(?m)^EXP%d='([^']*)'$`, i)).FindStringSubmatch(script)
		if m == nil {
			t.Errorf("%s has no EXP%d='...' line", nginxDockerCheck, i)
			continue
		}
		if got, _ := ndField(section(doc, fmt.Sprintf("NFR-5 item %d", i)), "expected"); got != m[1] {
			t.Errorf("%s NFR-5 item %d expected %q, but the script compares with %q", nginxDockerLiveDoc, i, got, m[1])
		}
	}
	if m := ndStatusRE.FindStringSubmatch(doc); m != nil && m[1] == "passed" {
		v, _ := ndField(section(doc, "Run identity"), "nexusd version")
		c, _ := ndField(section(doc, "Run identity"), "nexusd commit")
		if _, err := exec.LookPath("git"); err != nil {
			t.Logf("git not on PATH: the release tag check is skipped")
		} else if out, err := exec.Command("git", "-C", repoRoot(t), "rev-parse", "--verify", "--quiet", v+"^{commit}").Output(); err != nil {
			t.Logf("tag %s is not in this checkout: the release tag check is skipped", v)
		} else if got := strings.TrimSpace(string(out)); got != c {
			t.Errorf("%s: tag %s is commit %s, but the page records nexusd commit %s", nginxDockerLiveDoc, v, got, c)
		}
	}
	ndScanSensitive(t, nginxDockerLiveDoc, doc)
	requireAll(t, "docs/nginx.md", readDoc(t, "docs/nginx.md"), "verification/nginx-docker-live.md")
}

// nginx-docker-runtime TC-103: Every new file carries the SPDX header and Linux-only files are paired
// Owner WI 6.2. Type: unit. Requirements: CON-7.
func TestNginxDockerFilesFollowConventions(t *testing.T) {
	root := repoRoot(t)
	const goHead = "// SPDX-FileCopyrightText: 2026 Mauktik Gandhi\n// SPDX-License-Identifier: Apache-2.0\n"
	var files []string
	for _, n := range []string{"runtime", "engine", "dockerctl", "dockerexec", "dockerexec_linux", "dockerexec_other",
		"dockerprovider", "dockerhelper", "nsjoin_linux", "dockershadow_linux", "shadowseccomp_linux"} {
		files = append(files, "internal/providers/nginx/"+n+".go")
	}
	for _, n := range []string{"dockermode", "engine_fidelity", "fakeengine", "dockerctl", "dockerexec", "dockerprovider",
		"dockerhelper", "reloadverify_docker", "dockerreload", "nsjoin_linux", "fakecontainer_linux", "dockershadow_linux",
		"shadowseccomp_linux"} {
		files = append(files, "internal/providers/nginx/"+n+"_test.go")
	}
	files = append(files, "internal/providers/nginx/dockerspike_test.go",
		"internal/providers/nginx/testdata/docker/spike/probe/main.go",
		"internal/dockerengine/dockerengine.go", "internal/dockerengine/dockerengine_test.go")
	files = append(files, "internal/config/nginx_docker_config_test.go", "test/integration/nginx_docker_test.go",
		"test/buildsys/nginx_docker_live_test.go")
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			t.Errorf("read %s: %v", f, err)
			continue
		}
		if !strings.HasPrefix(string(b), goHead) {
			t.Errorf("%s does not start with the SPDX header (CON-7)", f)
		}
	}
	const shHead = "#!/bin/sh\n# SPDX-FileCopyrightText: 2026 Mauktik Gandhi\n# SPDX-License-Identifier: Apache-2.0\n"
	if b, err := os.ReadFile(filepath.Join(root, nginxDockerCheck)); err != nil {
		t.Errorf("read %s: %v", nginxDockerCheck, err)
	} else if !strings.HasPrefix(string(b), shHead) {
		t.Errorf("%s does not start with #!/bin/sh and the SPDX header (CON-7)", nginxDockerCheck)
	}
	if _, err := os.Stat(filepath.Join(root, "internal/providers/nginx/dockerexec_other.go")); err != nil {
		t.Errorf("dockerexec_linux.go has no dockerexec_other.go: %v", err)
	}
	// shadowseccomp_linux.go (D-13) is reached only from dockershadow_linux.go: its two
	// identifiers appear in no other production file of the package.
	nginxDir := filepath.Join(root, "internal/providers/nginx")
	entries, err := os.ReadDir(nginxDir)
	if err != nil {
		t.Fatalf("read %s: %v", nginxDir, err)
	}
	filterUse := regexp.MustCompile(`\b(?:installShadowFilter|shadowFilter)\b`)
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") ||
			n == "shadowseccomp_linux.go" || n == "dockershadow_linux.go" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(nginxDir, n))
		if err != nil {
			t.Errorf("read %s: %v", n, err)
			continue
		}
		if filterUse.Match(b) {
			t.Errorf("%s references the shadow filter; only dockershadow_linux.go may (TC-103)", n)
		}
	}
	// The package builds without the Linux-only files: nsjoin_linux.go and dockershadow_linux.go
	// are reached only from other _linux.go files.
	cmd := exec.Command("go", "vet", "./internal/providers/nginx/")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=darwin")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("GOOS=darwin go vet ./internal/providers/nginx/: %v\n%s", err, out)
	}
	// internal/problem declares no new type: TestRegistryMatchesTable (internal/problem) passes
	// unedited; the CI gate's git diff of internal/problem/types.go against the base is empty.
}

// TestNginxDockerStoppedWhatIfSlug is CR-4: the docs give a whatIf on a
// stopped container the slug the code returns, nginx-not-running (OQ-1,
// TC-ERR37), in the stopped-container table and the Problem types table.
func TestNginxDockerStoppedWhatIfSlug(t *testing.T) {
	doc := readDoc(t, "docs/nginx.md")
	var rows int
	for _, l := range strings.Split(doc, "\n") {
		switch {
		case strings.HasPrefix(l, "| `whatIf` |"):
			rows++
			if !strings.Contains(l, "`nginx-not-running`") || strings.Contains(l, "dependency-unavailable") {
				t.Errorf("the stopped-container row for whatIf must say nginx-not-running: %s", l)
			}
		case strings.HasPrefix(l, "| `nginx-not-running`"):
			if !strings.Contains(l, "`whatIf`") {
				t.Errorf("the nginx-not-running Problem types row does not name a whatIf: %s", l)
			}
		case strings.HasPrefix(l, "| `dependency-unavailable`"):
			if strings.Contains(l, "`whatIf`") {
				t.Errorf("the dependency-unavailable Problem types row names a whatIf: %s", l)
			}
		}
	}
	if rows != 1 {
		t.Errorf("found %d whatIf rows in the stopped-container table; want 1", rows)
	}
}

// ndEnv is the live script's environment for a shim run: a token and a plain
// http URL (so no fingerprint is read), the shims on PATH, and TMPDIR inside
// the test's directory.
func ndEnv(sh ndShim, state string) []string {
	return append(envWithout("NEXUS_TOKEN", "NEXUS_URL", "NEXUS_HOST", "NGINX_DOCKER_CHECK_TOKEN_FD", "TMPDIR"),
		"PATH="+sh.dir+":/usr/bin:/bin", "NEXUS_TOKEN=nexus-tok-"+strings.Repeat("7a", 8),
		"NEXUS_URL=http://127.0.0.1:7443", "NGINX_DOCKER_CHECK_STATE="+state, "TMPDIR="+sh.work)
}

// TestNginxDockerCheckCleanupKeepsForeignFiles is CR-2: --cleanup deletes
// only the files the script wrote in its state directory, by name, then
// rmdir; a directory holding anything else, or none of them, is refused and
// untouched, and the script has no rm -rf of the directory.
func TestNginxDockerCheckCleanupKeepsForeignFiles(t *testing.T) {
	root := repoRoot(t)
	script := filepath.Join(root, nginxDockerCheck)
	if b, err := os.ReadFile(script); err != nil {
		t.Fatal(err)
	} else if regexp.MustCompile(`rm\s+-[a-zA-Z]*r[a-zA-Z]*f?\s+[^\n]*H_STATE`).Match(b) {
		t.Errorf("%s removes its state directory recursively", nginxDockerCheck)
	}
	stateText := "site=nexus-check-0123abcd\nport=18123\nincdir=%s\nsuffix=.conf\ndsuffix=.disabled\nctr=nginx\n" +
		"rootdir=\nenabled_ever=0\nstopped_by_us=0\nlifecycle=0\ninflight=\nnxhost=\n"
	for _, row := range []struct {
		name    string
		files   map[string]string
		refused bool
		gone    bool // the directory is removed
	}{
		{"an operator's directory", map[string]string{"tokens.db": "x", "config.yaml": "y"}, true, false},
		{"our state beside a foreign file", map[string]string{"state": "", "keep.txt": "z"}, true, false},
		{"an empty directory", map[string]string{}, true, false},
		{"only our files", map[string]string{"state": "", "snap.before": "F\n", "state.new": "x"}, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			sh := ndShims(t)
			state := filepath.Join(sh.work, "operator-dir")
			if err := os.MkdirAll(state, 0o755); err != nil {
				t.Fatal(err)
			}
			inc := filepath.Join(filepath.Dir(sh.work), "srv", "conf.d")
			for name, text := range row.files {
				if name == "state" {
					text = fmt.Sprintf(stateText, inc)
				}
				if err := os.WriteFile(filepath.Join(state, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			out, code := run(t, sh.work, ndEnv(sh, state), "sh", script, "--yes", "--cleanup",
				"--transcript", filepath.Join(sh.work, "t.txt"))
			t.Logf("exit %d\n%s", code, out)
			if row.refused {
				if code != 2 || !strings.Contains(out, "REFUSED") {
					t.Errorf("exit %d; want 2 with REFUSED", code)
				}
				for name := range row.files {
					if _, err := os.Stat(filepath.Join(state, name)); err != nil {
						t.Errorf("the refused cleanup removed %s: %v", name, err)
					}
				}
				return
			}
			if _, err := os.Stat(state); err == nil {
				t.Errorf("the state directory is still there after a cleanup of only the script's files")
			}
		})
	}
}

// TestNginxDockerCheckStateWriteFailure is CR-10: a run that cannot write
// its state refuses before it changes anything, instead of going on with no
// snapshot to compare and nothing for --cleanup to recover from.
func TestNginxDockerCheckStateWriteFailure(t *testing.T) {
	root := repoRoot(t)
	sh := ndShims(t)
	blocker := filepath.Join(sh.work, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := run(t, sh.work, ndEnv(sh, filepath.Join(blocker, "state")), "sh", filepath.Join(root, nginxDockerCheck),
		"--yes", "--release-sha256", sh.sum, "--transcript", filepath.Join(sh.work, "t.txt"))
	t.Logf("exit %d\n%s", code, out)
	if code != 2 || !strings.Contains(out, "cannot write the state") {
		t.Errorf("exit %d; want 2 with \"cannot write the state\"", code)
	}
	// Before the state is written, the run reads only: no operation, no
	// container lifecycle call. (ndMutatingCalls also flags the read-only
	// docker exec of curl, which the plan needs.)
	for _, p := range ndMutatingCalls(sh.calls(t)) {
		if strings.HasPrefix(p, "nexus ") || !strings.HasPrefix(p, "docker exec ") {
			t.Errorf("a run that could not write its state made a changing call: %s", p)
		}
	}
}

// TestNginxDockerCheckTranscriptLocation is CR-11: the default transcript is
// outside the working directory, and a transcript inside a git work tree is
// refused unless git ignores it.
func TestNginxDockerCheckTranscriptLocation(t *testing.T) {
	root := repoRoot(t)
	script := filepath.Join(root, nginxDockerCheck)
	t.Run("default", func(t *testing.T) {
		sh := ndShims(t)
		out, code := run(t, sh.work, ndEnv(sh, sh.state), "sh", script)
		if code != 0 {
			t.Fatalf("plan-only exit %d\n%s", code, out)
		}
		if m, _ := filepath.Glob(filepath.Join(sh.work, "nginx-docker-check-*.txt")); len(m) != 0 {
			t.Errorf("the default transcript is in the working directory: %v", m)
		}
		m, _ := filepath.Glob(filepath.Join(sh.work, "nexus-live", "nginx-docker-check-*.txt"))
		if len(m) != 1 {
			t.Errorf("want one default transcript under $TMPDIR/nexus-live, got %v", m)
		}
	})
	t.Run("inside a work tree", func(t *testing.T) {
		gitPath, err := exec.LookPath("git")
		if err != nil {
			t.Skip("git is not on PATH")
		}
		sh := ndShims(t)
		repo := filepath.Join(sh.work, "repo")
		if err := os.MkdirAll(repo, 0o755); err != nil {
			t.Fatal(err)
		}
		if o, err := exec.Command(gitPath, "-C", repo, "init", "-q").CombinedOutput(); err != nil {
			t.Skipf("git init: %v\n%s", err, o)
		}
		if err := os.Remove(filepath.Join(sh.dir, "git")); err != nil {
			t.Fatal(err)
		}
		env := append(ndEnv(sh, sh.state), "PATH="+sh.dir+":"+filepath.Dir(gitPath)+":/usr/bin:/bin")
		tr := filepath.Join(repo, "nginx-docker-check-x.txt")
		out, code := run(t, sh.work, env, "sh", script, "--transcript", tr)
		if code != 2 || !strings.Contains(out, "inside a git work tree") {
			t.Errorf("exit %d; want 2 and a refusal of a transcript in a work tree\n%s", code, out)
		}
		if _, err := os.Stat(tr); err == nil {
			t.Errorf("the refused transcript was created")
		}
		if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("/nginx-docker-check-*.txt\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, code := run(t, sh.work, env, "sh", script, "--transcript", tr); code != 0 {
			t.Errorf("an ignored transcript: exit %d\n%s", code, out)
		}
		// CR-22: a relative --transcript with a directory part is judged by
		// its name inside that directory, not resolved twice.
		if err := os.MkdirAll(filepath.Join(repo, "out"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("/out/nginx-docker-check-*.txt\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		rel := filepath.Join("out", "nginx-docker-check-y.txt")
		if out, code := run(t, repo, env, "sh", script, "--transcript", rel); code != 0 {
			t.Errorf("an ignored relative transcript %s: exit %d\n%s", rel, code, out)
		}
	})
}

// TestNginxDockerCheckIgnoredTranscriptNames is CR-11: the repository's
// .gitignore covers the names the script and the page use.
func TestNginxDockerCheckIgnoredTranscriptNames(t *testing.T) {
	root := repoRoot(t)
	b, err := os.ReadFile(filepath.Join(root, ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/nginx-docker-check-*.txt", "/nginx-docker-*-check.txt"} {
		if !strings.Contains(string(b), want+"\n") {
			t.Errorf(".gitignore lacks %s", want)
		}
	}
	page := readDoc(t, "docs/verification/nginx-docker-live.md")
	for _, l := range strings.Split(page, "\n") {
		if i := strings.Index(l, "--transcript "); i >= 0 {
			arg := strings.Fields(l[i+len("--transcript "):])[0]
			if !strings.Contains(arg, "TMPDIR") && !strings.HasPrefix(arg, "/") {
				t.Errorf("the page writes a raw transcript into the checkout: %s", l)
			}
		}
	}
}
