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
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	nginxDockerCheck   = "test/live/nginx-docker-check.sh"
	nginxDockerLiveDoc = "docs/verification/nginx-docker-live.md"
)

// ndDocRanges are the IPv4 ranges a public file may name (CON-1): loopback,
// the unspecified address and the three documentation ranges.
var ndDocRanges = []string{"127.0.0.0/8", "0.0.0.0/32", "192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24"}

var (
	ndIPv4RE = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)
	ndIPv6RE = regexp.MustCompile(`(?i)\b[0-9a-f]{0,4}(?::[0-9a-f]{0,4}){2,7}\b`)
	// A name with a public or LAN-style top-level domain.
	ndHostRE = regexp.MustCompile(`(?i)\b(?:[a-z0-9-]+\.)+(?:com|net|org|io|dev|lan|local|home|internal|arpa|localdomain)\b`)
)

// ndScanSensitive fails the test for any IP literal outside the CON-1
// ranges and any hostname that is not example.com or a subdomain of it.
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
}

// nginx-docker-runtime TC-61: docs/nginx.md documents running nginx in Docker
// Owner WI 3.3. Type: unit. Requirements: FR-16, CON-1, ASM-5 (OQ-5), OOS-3, OOS-4.
func TestNginxDockerDocsPart1(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-61 (WI 3.3)")

	doc := readDoc(t, "docs/nginx.md")
	sec := section(doc, "Running nginx in Docker")
	if sec == "" {
		t.Fatal(`docs/nginx.md has no "Running nginx in Docker" section`)
	}
	requireAll(t, `docs/nginx.md "Running nginx in Docker"`, sec,
		"runtime", "container.name", "container.includeDir", "container.nginx", "/usr/sbin/nginx",
		"/srv/nginx", "/etc/nginx", "/srv/nginx/conf.d", "/etc/nginx/conf.d",
		"stop grace", "PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "initSystem: docker",
		"nginx-not-running", "rootless", "userns-remap", "not supported", "nexus container")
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
	t.Skip("not implemented: nginx-docker-runtime TC-62 (WI 3.3)")

	// Setup: Extract the commented docker example block from deploy/nexusd.default.yaml (the lines
	//   between its marker comments, which WI 3.3 chooses and this test names), strip one leading
	//   "# ", and merge it into a copy of the default yaml in t.TempDir().
	// Steps:
	//   1. run(t, root, nil, "go", "run", "./cmd/nexusd", "validate-config", "--config", copy).
	//   2. ndScanSensitive over the block, and check every absolute path in it is one of
	//      /srv/nginx/conf.d, /etc/nginx/conf.d, /usr/sbin/nginx, /run/docker.sock.
	// Expected:
	//   - Step 1 exits 0.
	//   - The block names container `nginx`, /srv/nginx/conf.d and /etc/nginx/conf.d only.
	//   - TestTCRA92 and TestDefaultConfigMatchesDefaultsAndHasEveryKey still pass (comments only).
}

// nginx-docker-runtime TC-63: Spec descriptions mention docker, and the generated references are
// current
// Owner WI 3.3. Type: unit. Requirements: FR-16, OQ-4.
func TestNginxSpecMentionsDocker(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-63 (WI 3.3)")

	api := readDoc(t, "docs/api.md")
	requireAll(t, "docs/api.md", api,
		"systemd, openrc or docker",
		"inside the container with runtime: docker")
	// The Start, Stop, Restart and Status op descriptions each mention the container; the
	// developer pins the exact sentences WI 3.3 writes in spec.go here, and the existing
	// gendocs_test.go docs-check guard keeps docs/api.md, docs/cli/* and docs/mcp.md current.
}

// nginx-docker-runtime TC-72: docs/nginx.md documents docker reload and outcome-unknown
// Owner WI 4.3. Type: unit. Requirements: FR-16.
func TestNginxDockerDocsPart2(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-72 (WI 4.3)")

	doc := readDoc(t, "docs/nginx.md")
	requireAll(t, `docs/nginx.md "Reload verification"`, section(doc, "Reload verification"),
		"SIGHUP", "not a restart", "PID namespace", "initExitCode")
	requireAll(t, `docs/nginx.md "What outcome-unknown means"`, section(doc, "outcome-unknown` means"),
		"runtime: docker", "restarted", "replaced")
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
// Owner WI 5.4. Type: unit. Requirements: FR-16, OQ-3.
func TestNginxDockerDocsPart3(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-86 (WI 5.4)")

	doc := readDoc(t, "docs/nginx.md")
	requireAll(t, `docs/nginx.md "Validation: live and shadow tests"`, section(doc, "Validation: live and shadow tests"),
		"mount, network and UTS namespaces", "not its user or PID namespace", "procfs",
		"tmpfs", "container.includeDir", "resolv")
	secText := []string{"seccomp", "AppArmor", "capability bounding set", "no_new_privs", "nginx:config"}
	requireAll(t, `docs/nginx.md "Security"`, section(doc, "Security"), secText...)
	requireAll(t, "docs/security.md", readDoc(t, "docs/security.md"), secText...)
	if strings.Contains(section(doc, "Running nginx in Docker"), "not yet supported") {
		t.Error(`the docker section of docs/nginx.md still says "not yet supported"`)
	}
}

// nginx-docker-runtime TC-99: The live gate script lints as POSIX sh and carries no sensitive data
// Owner WI 6.2. Type: unit. Requirements: NFR-5, CON-1, CON-7.
func TestNginxDockerCheckScriptLints(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-99 (WI 6.2)")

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
}

// nginx-docker-runtime TC-100: The live script without --yes only plans, and changes nothing
// Owner WI 6.2. Type: integration. Requirements: NFR-5.
func TestNginxDockerCheckPlanOnly(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-100 (WI 6.2)")

	// Setup: A PATH directory in t.TempDir() of shims (nexus, docker, ssh, curl, sha256sum), each a
	//   #!/bin/sh script appending "$0 $*" to <tmp>/calls.log and printing canned read-only output
	//   (docker inspect -> "running 4242", nexus capability get -> available JSON).
	// Steps:
	//   1. run(t, root, env with PATH=<shims>:/usr/bin:/bin, "sh", nginxDockerCheck).
	// Expected:
	//   - Exit 0, and the output contains the plan.
	//   - calls.log has no `nexus nginx start|stop|restart|reload`, no `nexus nginxsite
	//     add|update|start|stop`, no `docker exec` other than `cat` and `ls`, and no
	//     `docker stop|start|restart|update`.
}

// nginx-docker-runtime TC-101: NEXUS_TOKEN never reaches a child environment or the transcript
// Owner WI 6.2. Type: integration. Requirements: NFR-5, CON-1.
func TestNginxDockerCheckTokenHandling(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-101 (WI 6.2)")

	// Setup: TC-100's shims, each also writing `env` to <tmp>/env.<n>. NEXUS_TOKEN is
	//   nexus-tok-<random>.
	// Steps:
	//   1. Run the script with --yes --transcript <tmp>/t.txt against shims that answer each step.
	// Expected:
	//   - No env.<n> file contains the token.
	//   - t.txt does not contain the token.
	//   - The nexus shim's `host add` call received the token on stdin only (the shim records
	//     sha256 of its stdin, which equals sha256 of the token).
}

// nginx-docker-runtime TC-102: The live verification page has its structure and cannot claim a pass
// with blank slots
// Owner WI 6.2. Type: unit. Requirements: NFR-5, CON-1, FR-16.
func TestNginxDockerLiveDoc(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-102 (WI 6.2)")

	doc := readDoc(t, nginxDockerLiveDoc)
	m := regexp.MustCompile("(?m)^\\*\\*Status: `([a-z-]+)`").FindStringSubmatch(doc)
	if m == nil {
		t.Fatalf("%s has no **Status: `...`** line", nginxDockerLiveDoc)
	}
	switch m[1] {
	case "pending-live-gate":
	case "passed":
		if n := strings.Count(doc, "______"); n > 0 {
			t.Errorf("%s says passed but %d observed slot(s) are still blank", nginxDockerLiveDoc, n)
		}
	default:
		t.Errorf("%s status %q, want pending-live-gate or passed", nginxDockerLiveDoc, m[1])
	}
	for _, s := range []string{"What the check proves", "Before you start", "What it touches", "Procedure",
		"An interrupted run", "How the readbacks are done", "Transcript", "Known before the run"} {
		if section(doc, s) == "" {
			t.Errorf("%s has no %q section", nginxDockerLiveDoc, s)
		}
	}
	for i := 1; i <= 6; i++ {
		requireAll(t, nginxDockerLiveDoc, doc, "NFR-5 item "+string(rune('0'+i)))
	}
	requireAll(t, nginxDockerLiveDoc+" known-before-run", section(doc, "Known before the run"), "A-3", "A-7", "ASM-1")
	ndScanSensitive(t, nginxDockerLiveDoc, doc)
	requireAll(t, "docs/nginx.md", readDoc(t, "docs/nginx.md"), "verification/nginx-docker-live.md")
}

// nginx-docker-runtime TC-103: Every new file carries the SPDX header and Linux-only files are paired
// Owner WI 6.2. Type: unit. Requirements: CON-7.
func TestNginxDockerFilesFollowConventions(t *testing.T) {
	t.Skip("not implemented: nginx-docker-runtime TC-103 (WI 6.2)")

	root := repoRoot(t)
	const goHead = "// SPDX-FileCopyrightText: 2026 Mauktik Gandhi\n// SPDX-License-Identifier: Apache-2.0\n"
	var files []string
	for _, n := range []string{"runtime", "engine", "dockerctl", "dockerexec", "dockerexec_linux", "dockerexec_other",
		"dockerprovider", "dockerhelper", "nsjoin_linux", "dockershadow_linux"} {
		files = append(files, "internal/providers/nginx/"+n+".go")
	}
	for _, n := range []string{"dockermode", "engine_fidelity", "fakeengine", "dockerctl", "dockerexec", "dockerprovider",
		"dockerhelper", "reloadverify_docker", "dockerreload", "nsjoin_linux", "fakecontainer_linux", "dockershadow_linux"} {
		files = append(files, "internal/providers/nginx/"+n+"_test.go")
	}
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
	if _, err := os.Stat(filepath.Join(root, "internal/providers/nginx/dockerexec_other.go")); err != nil {
		t.Errorf("dockerexec_linux.go has no dockerexec_other.go: %v", err)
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
