// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

//go:build integration

// Platform gating of the T1 suites (WI 3.4) and the Alpine harness's own
// checks: TC-37, TC-46, TC-49 and TC-50 of planning/nginx-provider.

package integration

import (
	"bufio"
	"debug/elf"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mauktik/nexus/internal/apitypes"
	"github.com/mauktik/nexus/internal/platform"
)

// detectedInit is the harness container's init system, detected as nexusd
// detects it.
func detectedInit() platform.InitSystem { return platform.Current().Init }

// requireInit skips a test written for one init system on the other, with
// the reason TC-46 reads in test.log: "requires systemd (detected openrc)".
func requireInit(t testing.TB, want platform.InitSystem) {
	t.Helper()
	if skip, reason := initGate(want, detectedInit()); skip {
		t.Skip(reason)
	}
}

// requireApt skips a test that measures or drives the apt provider on a
// host without apt and dpkg (Alpine), with the reason TC-46 reads:
// "requires apt (detected alpine)".
func requireApt(t testing.TB) {
	t.Helper()
	if o := platform.Current().OS; !o.IsDebianFamily() {
		t.Skipf("requires apt (detected %s)", o.ID)
	}
}

// initGate is requireInit's decision and skip reason.
func initGate(want, got platform.InitSystem) (bool, string) {
	return got != want, fmt.Sprintf("requires %s (detected %s)", want, got)
}

// openrcStarted reports whether rc-status output lists service as started.
func openrcStarted(rcStatus, service string) bool {
	re := regexp.MustCompile(`(?m)^ ` + regexp.QuoteMeta(service) + ` +\[ +started`)
	return re.MatchString(rcStatus)
}

// nginx-provider TC-37: The Alpine harness boots real OpenRC with cgroup v2
// and no bind mounts. run.sh asserts the host side: no bind: mount, the
// container removed, dist/ untouched, rc.log and /var/log/messages collected.
func TestAlpineHarnessSelfCheck(t *testing.T) {
	requireInit(t, platform.OpenRC)
	cmdline, err := os.ReadFile("/proc/1/cmdline")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimRight(string(cmdline), "\x00"); got != "/sbin/init" {
		t.Fatalf("PID 1 is %q, want /sbin/init", got)
	}
	if target, err := os.Readlink("/sbin/init"); err != nil || !strings.HasSuffix(target, "busybox") {
		t.Fatalf("/sbin/init -> %q (%v), want BusyBox init", target, err)
	}
	rc := mustSh(t, "rc-status", "default")
	if !openrcStarted(rc, "docker") {
		t.Fatalf("docker is not started in the default runlevel:\n%s", rc)
	}
	controllers, err := os.ReadFile("/sys/fs/cgroup/cgroup.controllers")
	if err != nil {
		t.Fatalf("no cgroup v2 hierarchy: %v", err)
	}
	probe := "/sys/fs/cgroup/nexus-ops-probe"
	if err := os.Mkdir(probe, 0o755); err != nil {
		t.Fatalf("cgroup v2 is not writable: %v", err)
	}
	if err := os.Remove(probe); err != nil {
		t.Fatalf("rmdir %s: %v", probe, err)
	}
	// ID=alpine, as platform parses the base's identification file; the
	// suite reads no release data itself (TC-141).
	p := platform.Current()
	if p.OS.ID != "alpine" {
		t.Fatalf("platform.Current().OS.ID = %q, want alpine (%+v)", p.OS.ID, p.OS)
	}
	if p.Init != platform.OpenRC || !p.OS.IsAlpine() {
		t.Fatalf("platform.Current() = %+v, want OpenRC on alpine", p)
	}
	t.Logf("PID 1 /sbin/init (BusyBox), docker started, cgroup v2 writable (controllers: %s), %s, platform %+v",
		strings.TrimSpace(string(controllers)), strings.TrimSpace(mustSh(t, "openrc", "--version")), p)
}

// testResult is one --- PASS/FAIL/SKIP line of a `go test -v` log, with the
// reason lines indented under a SKIP.
type testResult struct {
	name, verdict, reason string
}

var (
	resultLine = regexp.MustCompile(`^(\s*)--- (PASS|FAIL|SKIP): (\S+) \(`)
	headerLine = regexp.MustCompile(`^=== (?:RUN|CONT|NAME|PAUSE)\s+(\S+)`)
)

// readResults parses a `go test -v` log. A test's output, its skip reason
// included, streams between its === header and its --- result, so the
// reason is the output since the test's last header. A result whose output
// was not streamed has it after the --- line, indented further.
func readResults(t *testing.T, path string) []testResult {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var (
		out     []testResult
		current string
		trailer = -1 // Index in out of a SKIP whose reason may follow it
		indent  string
	)
	output := map[string]string{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		line := sc.Text()
		if m := headerLine.FindStringSubmatch(line); m != nil {
			current, trailer = m[1], -1
			continue
		}
		if m := resultLine.FindStringSubmatch(line); m != nil {
			r := testResult{name: m[3], verdict: m[2]}
			if r.verdict == "SKIP" {
				r.reason = output[r.name]
			}
			out = append(out, r)
			trailer, indent = -1, m[1]
			if r.verdict == "SKIP" && r.reason == "" {
				trailer = len(out) - 1
			}
			current = ""
			continue
		}
		switch {
		case trailer >= 0 && strings.HasPrefix(line, indent+"    "):
			out[trailer].reason += strings.TrimSpace(line) + "\n"
		case current != "" && strings.HasPrefix(line, "    "):
			output[current] += strings.TrimSpace(line) + "\n"
		default:
			trailer = -1
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func verdictOf(rs []testResult, name string) (testResult, bool) {
	for _, r := range rs {
		if r.name == name {
			return r, true
		}
	}
	return testResult{}, false
}

// gateRE is requireInit's skip reason, after the file:line prefix;
// aptGateRE is requireApt's.
var (
	gateRE    = regexp.MustCompile(`requires (systemd|openrc) \(detected (\w+)\)`)
	aptGateRE = regexp.MustCompile(`requires apt \(detected (\w+)\)`)
)

// privilegedSkipRE is a skip reason that names root, cgroups or an init
// system: such a case must run on its own platform.
var privilegedSkipRE = regexp.MustCompile(`(?i)root|cgroup|systemd|openrc|init system`)

// rootOnlyCgroupTests are TC-19, TC-20 and TC-21 of internal/detach.
var rootOnlyCgroupTests = []string{"TestOperationCgroupContainment", "TestCancelKillsSetsidGrandchild",
	"TestLeftoverSweepOnlyForControlGroup"}

// perInitCases are parity cases whose verdict as root depends on the init
// system by design: TestSystemdAvailabilityRefusesSilentDowngrade's
// negative case needs a host without systemd.
var perInitCases = map[string]map[platform.InitSystem]string{
	"TestSystemdAvailabilityRefusesSilentDowngrade": {platform.Systemd: "SKIP", platform.OpenRC: "PASS"},
}

// scanDir is where the completeness scans find the sources they read: kind
// is "nginx" (the nginx package's test files) or "integration" (this
// package's). run.sh copies them to $NEXUS_SCAN_DIR/<kind> and sets it, and
// there a missing source fails the scan; elsewhere the repository tree
// beside this package is used, and a missing one skips it.
func scanDir(t *testing.T, kind string) (dir string, required bool) {
	t.Helper()
	if d := os.Getenv("NEXUS_SCAN_DIR"); d != "" {
		return filepath.Join(d, kind), true
	}
	if kind == "nginx" {
		return filepath.Join("..", "..", "internal", "providers", "nginx"), false
	}
	return ".", false
}

// scanMissing skips the scan, or fails it where run.sh required it.
func scanMissing(t *testing.T, required bool, format string, args ...any) {
	t.Helper()
	if required {
		t.Fatalf(format, args...)
	}
	t.Skipf(format, args...)
}

// nginxRootCases are the nginx package's T0-root cases (nginx-docker-runtime
// TC-78). run.sh runs them as root into nginx-root.log, and each must PASS
// there: a missing case, a FAIL or a skip for root fails the check, so a
// requireShadowRoot skip cannot turn a namespace test into a no-op. WI 5.3
// added the Phase 5 cases (TC-116); TestNginxRootCasesComplete keeps the
// list whole.
var nginxRootCases = []string{
	// WI 5.1: TC-73 to TC-77, TC-ERR32, TC-115 and TC-123.
	"TestFakeContainerFidelity", "TestJoinContainerRepeated", "TestJoinedProcSelfIsENOENT",
	"TestJoinsLeaveMountTablesUnchanged", "TestJoinWithoutUnshareFSFails", "TestJoinContainerErrorsNamed",
	"TestJoinRealContainer", "TestJoinDialOnLockedThreadOnly",
	// The host shadow tests of shadow_linux_test.go.
	"TestShadowMatchesLiveAndLeavesHostUnchanged", "TestShadowTreeConstruction", "TestShadowPropagationPrivate",
	"TestShadowSizeCap", "TestShadowMakesMissingPidDir", "TestShadowChildNeedsOwnNamespace",
	// WI 5.3: TC-79 to TC-83, TC-117, TC-120, TC-121, TC-130, TC-131,
	// TC-133, TC-134, TC-ERR33 to TC-ERR36, TC-ERR38, TC-ERR40 and TC-ERR42.
	"TestDockerShadowWhatIf", "TestDockerShadowDisabledWrite", "TestDockerShadowInvisible",
	"TestDockerShadowCapabilities", "TestDockerShadowRepeated", "TestDockerShadowFdHygiene",
	"TestFakeContainerConfinementControls", "TestDockerShadowConfinement", "TestDockerShadowBlockDeviceDenied",
	"TestHostShadowSysProcAttrUnchanged", "TestDockerShadowChildKilledMidTest", "TestDockerShadowHelperKilled",
	"TestDockerShadowIncludeDirMismatch", "TestDockerShadowTooLarge", "TestDockerShadowRestartSandwich",
	"TestDockerShadowTimeout", "TestDockerShadowChildFailures", "TestDockerShadowIncludeDirThroughProc",
	"TestDockerShadowContainerStoppedMidTest",
	// CR-7: joinContainer's private remount, against a shared bind.
	"TestJoinRemountIsolatesSharedBind",
	// SEC-1 and SEC-2: the include directory's ancestor swap, and the pin on
	// the container's main process once it is gone.
	"TestDockerShadowIncludeDirAncestorSwap", "TestDockerShadowPinGone",
}

// nginxRootSources are the nginx package's files of T0-root cases, and
// nginxRootCasesNotHere the listed cases the scan does not find: the host
// shadow tests of shadow_linux_test.go, and TestJoinRealContainer, whose
// gate is joinEnv's.
var (
	nginxRootSources = []string{"dockershadow_linux_test.go", "nsjoin_linux_test.go",
		"fakecontainer_linux_test.go", "nsjoin_shared_linux_test.go", "dockershadow_pin_linux_test.go",
		"dockershadow_swap_linux_test.go"}
	nginxRootCasesNotHere = []string{"TestShadowMatchesLiveAndLeavesHostUnchanged", "TestShadowTreeConstruction",
		"TestShadowPropagationPrivate", "TestShadowSizeCap", "TestShadowMakesMissingPidDir",
		"TestShadowChildNeedsOwnNamespace", "TestJoinRealContainer"}
)

// rootCaseNames are the Test functions of src whose bodies call
// requireShadowRoot.
func rootCaseNames(src string) []string {
	var out []string
	for _, chunk := range strings.Split(src, "\nfunc ")[1:] {
		name, _, ok := strings.Cut(chunk, "(t *testing.T) {")
		if !ok || !strings.HasPrefix(name, "Test") || strings.ContainsAny(name, " \n") {
			continue
		}
		body, _, _ := strings.Cut(chunk, "\n}\n")
		if strings.Contains(body, "requireShadowRoot(t)") {
			out = append(out, name)
		}
	}
	return out
}

// nginx-docker-runtime TC-116: every case of nginxRootSources whose body
// calls requireShadowRoot is in nginxRootCases, and every listed case is
// one of them or of the host shadow tests.
func TestNginxRootCasesComplete(t *testing.T) {
	dir, req := scanDir(t, "nginx")
	var found []string
	for _, f := range nginxRootSources {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			scanMissing(t, req, "the nginx package source is not beside this test: %v", err)
		}
		found = append(found, rootCaseNames(string(b))...)
	}
	for _, name := range found {
		if !slices.Contains(nginxRootCases, name) {
			t.Errorf("%s calls requireShadowRoot but is not in nginxRootCases", name)
		}
	}
	for _, name := range nginxRootCases {
		if !slices.Contains(found, name) && !slices.Contains(nginxRootCasesNotHere, name) {
			t.Errorf("nginxRootCases lists %s, which is no case of %v that calls requireShadowRoot", name,
				nginxRootSources)
		}
	}
	for _, nonRoot := range []string{"TestReadShadowInputDocker", "TestShadowInputDockerKeySet",
		"TestDockerShadowAppArmorStaged", "TestContainerCgroups", "TestDockerShadowReplaced",
		"TestDockerShadowSELinuxRefused", "TestReapGroup"} {
		if slices.Contains(nginxRootCases, nonRoot) {
			t.Errorf("nginxRootCases lists the non-root case %s", nonRoot)
		}
	}
	// The scan itself: a planted case is found.
	if got := rootCaseNames("x\nfunc TestPlanted(t *testing.T) {\n\trequireShadowRoot(t)\n}\n"); !slices.Equal(got,
		[]string{"TestPlanted"}) {
		t.Errorf("rootCaseNames of a planted case: %q", got)
	}
}

// nginxRootProblems checks nginx-root.log's results: no case fails, and
// every case of nginxRootCases ran and passed.
func nginxRootProblems(rs []testResult) []string {
	var p []string
	for _, r := range rs {
		if r.verdict == "FAIL" {
			p = append(p, fmt.Sprintf("nginx-root.log: %s FAIL", r.name))
		}
	}
	for _, name := range nginxRootCases {
		r, ok := verdictOf(rs, name)
		switch {
		case !ok:
			p = append(p, fmt.Sprintf("nginx-root.log: %s is missing: the nginx T0-root case did not run", name))
		case r.verdict == "SKIP" && privilegedSkipRE.MatchString(r.reason):
			p = append(p, fmt.Sprintf("nginx-root.log: %s skipped as root: %s", name, strings.TrimSpace(r.reason)))
		case r.verdict != "PASS":
			p = append(p, fmt.Sprintf("nginx-root.log: %s is %s %s, want PASS as root", name, r.verdict,
				strings.TrimSpace(r.reason)))
		}
	}
	return p
}

// nginx-docker-runtime TC-78, step 3: the nginx-root.log check fails on a
// synthetic log with one listed case missing, one FAIL, and one skipped
// for root, naming the case each time.
func TestNginxRootCasesChecked(t *testing.T) {
	line := func(name, verdict, reason string) string {
		s := "=== RUN   " + name + "\n"
		if reason != "" {
			s += "    nsjoin_linux_test.go:1: " + reason + "\n"
		}
		return s + "--- " + verdict + ": " + name + " (0.01s)\n"
	}
	logOf := func(edit map[string]string) []testResult {
		var b strings.Builder
		for _, name := range nginxRootCases {
			v, ok := edit[name]
			switch {
			case !ok:
				b.WriteString(line(name, "PASS", ""))
			case v == "FAIL":
				b.WriteString(line(name, "FAIL", "joinContainer: invalid argument"))
			case v == "SKIP":
				b.WriteString(line(name, "SKIP", "needs root: the shadow test makes a mount namespace and mounts in it"))
			}
		}
		path := filepath.Join(t.TempDir(), "nginx-root.log")
		if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		return readResults(t, path)
	}
	if p := nginxRootProblems(logOf(nil)); len(p) != 0 {
		t.Errorf("a log with every case PASS: %v", p)
	}
	for _, c := range []struct {
		name, verdict, want string
	}{
		{"TestJoinRealContainer", "missing", "TestJoinRealContainer is missing"},
		{"TestJoinContainerRepeated", "FAIL", "TestJoinContainerRepeated FAIL"},
		{"TestFakeContainerFidelity", "SKIP", "TestFakeContainerFidelity skipped as root"},
	} {
		got := strings.Join(nginxRootProblems(logOf(map[string]string{c.name: c.verdict})), "\n")
		if !strings.Contains(got, c.want) {
			t.Errorf("%s %s: problems %q, want one naming %q", c.name, c.verdict, got, c.want)
		}
	}
}

// nginxLinuxCases are the nginx package's T0-linux cases (nginx-docker-
// runtime CR-1): the Linux-only cases that need no root, which a macOS
// `make check` skips or does not compile and the root harness run does not
// name. run.sh runs them as the unprivileged parity user into
// nginx-linux.log, and each must PASS there: a missing case, a FAIL or a
// SKIP fails the check. TestNginxLinuxCasesComplete keeps the list whole,
// and run.sh reads its -test.run from it.
var nginxLinuxCases = []string{
	// WI 4.2, TC-69 to TC-72 and TC-59: the docker reload, toggle and
	// enabled-write cases, which need Linux for renames and fchown.
	"TestDockerToggleWithReload", "TestDockerEnabledWrite", "TestDockerBadEnabledWriteRolledBack",
	"TestDockerRejectedReloadRolledBack", "TestDockerReplacedBeforeReload", "TestDockerRestartedMidOperation",
	"TestDockerReloadPausedAfterIdentification", "TestDockerReloadIdentityRecheck",
	"TestDockerLongestPathWithinBound",
	// WI 2.3, TC-36: the pidfd kill of an exec.
	"TestExecPidfdKillIdentity",
	// The Linux-only files' non-root cases: TC-138, TC-136, TC-135, TC-128
	// and the docker shadow's input, AppArmor, SELinux and replacement
	// refusals.
	"TestPidfdSignal", "TestRunNginxChildTermGuard", "TestReapGroup", "TestContainerCgroups",
	"TestShadowFilterRules", "TestForkExecUnderShadowFilter", "TestDockerShadowReplaced",
	"TestDockerShadowAppArmorStaged", "TestDockerShadowSELinuxRefused", "TestReadShadowInputDocker",
	"TestShadowInputDockerKeySet",
	// CR-12: containerCgroups' mount-root boundary and the mountinfo unescape.
	"TestContainerCgroupsBoundary", "TestUnescape",
	// SEC-2: the pin's no-pidfd refusal, and the /proc/<pid>/stat start time.
	"TestDockerShadowPinNoPidfd", "TestStatStartTime",
	// The shadow selection's Linux branch (its helper.go source half needs
	// run.sh's copy).
	"TestDockerShadowSelection",
}

// nginxLinuxSources are the nginx package's Linux-only test files: a case
// there that is neither a root case nor in nginxRootCasesNotHere must be in
// nginxLinuxCases. nginxLinuxExtra are listed cases the scans below do not
// find: TestDockerShadowSelection skips without helper.go beside the test
// binary, and its Linux branch is selected by runtime.GOOS.
var (
	nginxLinuxSources = append(slices.Clone(nginxRootSources), "pidfd_linux_test.go", "shadowseccomp_linux_test.go",
		"reviewfix_linux_test.go")
	nginxLinuxExtra = []string{"TestDockerShadowSelection"}
)

// testBodies maps each Test function of src to its body, up to the next
// top-level function.
func testBodies(src string) map[string]string {
	out := map[string]string{}
	for _, chunk := range strings.Split(src, "\nfunc ")[1:] {
		name, _, ok := strings.Cut(chunk, "(t *testing.T) {")
		if !ok || !strings.HasPrefix(name, "Test") || strings.ContainsAny(name, " \n") {
			continue
		}
		body, _, _ := strings.Cut(chunk, "\n}\n")
		out[name] = body
	}
	return out
}

// linuxCaseNames are the cases of the nginx package's test files that run
// only on Linux and need no root, given the sources by file name: a case of
// a Linux-only file with no requireShadowRoot call, and a case of any file
// that calls needLinux or skips when runtime.GOOS is not linux.
func linuxCaseNames(srcs map[string]string) []string {
	var out []string
	for file, src := range srcs {
		for name, body := range testBodies(src) {
			switch {
			case slices.Contains(nginxLinuxSources, file):
				if !strings.Contains(body, "requireShadowRoot(t)") && !slices.Contains(nginxRootCasesNotHere, name) {
					out = append(out, name)
				}
			case strings.Contains(body, "needLinux(t)"),
				strings.Contains(body, `runtime.GOOS != "linux"`) && strings.Contains(body, "t.Skip("):
				out = append(out, name)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// nginx-docker-runtime CR-1: every T0-linux case the package declares is in
// nginxLinuxCases, and every listed case is one of them, an extra, or a
// root case's sibling that exists in the package.
func TestNginxLinuxCasesComplete(t *testing.T) {
	dir, req := scanDir(t, "nginx")
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil || len(files) == 0 {
		scanMissing(t, req, "the nginx package source is not beside this test: %v", err)
	}
	srcs := map[string]string{}
	all := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		srcs[filepath.Base(f)] = string(b)
		for name := range testBodies(string(b)) {
			all[name] = true
		}
	}
	found := linuxCaseNames(srcs)
	for _, name := range found {
		if !slices.Contains(nginxLinuxCases, name) {
			t.Errorf("%s runs only on Linux without root but is not in nginxLinuxCases", name)
		}
	}
	for _, name := range nginxLinuxCases {
		switch {
		case !all[name]:
			t.Errorf("nginxLinuxCases lists %s, which is no Test function of the nginx package", name)
		case !slices.Contains(found, name) && !slices.Contains(nginxLinuxExtra, name):
			t.Errorf("nginxLinuxCases lists %s, which no scan of the Linux-only cases finds", name)
		case slices.Contains(nginxRootCases, name):
			t.Errorf("nginxLinuxCases lists the root case %s", name)
		}
	}
	// The scan itself: planted cases are found, and a root case is not.
	planted := linuxCaseNames(map[string]string{
		"x_test.go": "x\nfunc TestPlantedA(t *testing.T) {\n\tneedLinux(t)\n}\n\nfunc TestPlantedB(t *testing.T) {\n" +
			"\tif runtime.GOOS != \"linux\" {\n\t\tt.Skip(\"x\")\n\t}\n}\n\nfunc TestNotPlanted(t *testing.T) {\n}\n",
		"pidfd_linux_test.go": "x\nfunc TestPlantedC(t *testing.T) {\n}\n\nfunc TestPlantedRoot(t *testing.T) {\n" +
			"\trequireShadowRoot(t)\n}\n",
	})
	if want := []string{"TestPlantedA", "TestPlantedB", "TestPlantedC"}; !slices.Equal(planted, want) {
		t.Errorf("linuxCaseNames of planted cases: %q, want %q", planted, want)
	}
}

// nginxLinuxProblems checks nginx-linux.log's results: no case, subtest
// included, fails or skips, and every case of nginxLinuxCases ran and
// passed.
func nginxLinuxProblems(rs []testResult) []string {
	var p []string
	for _, r := range rs {
		if r.verdict == "FAIL" {
			p = append(p, fmt.Sprintf("nginx-linux.log: %s FAIL", r.name))
		}
		top, _, _ := strings.Cut(r.name, "/")
		if r.verdict == "SKIP" && top != r.name && slices.Contains(nginxLinuxCases, top) {
			p = append(p, fmt.Sprintf("nginx-linux.log: %s skipped: %s", r.name, strings.TrimSpace(r.reason)))
		}
	}
	for _, name := range nginxLinuxCases {
		r, ok := verdictOf(rs, name)
		switch {
		case !ok:
			p = append(p, fmt.Sprintf("nginx-linux.log: %s is missing: the nginx T0-linux case did not run", name))
		case r.verdict != "PASS":
			p = append(p, fmt.Sprintf("nginx-linux.log: %s is %s %s, want PASS as a non-root user on Linux", name,
				r.verdict, strings.TrimSpace(r.reason)))
		}
	}
	return p
}

// nginx-docker-runtime CR-1: the nginx-linux.log check fails on a synthetic
// log with one listed case missing, one FAIL, one SKIP, and one skipped
// subtest, naming the case each time.
func TestNginxLinuxCasesChecked(t *testing.T) {
	logOf := func(edit map[string]string) []testResult {
		var b strings.Builder
		for _, name := range nginxLinuxCases {
			v, ok := edit[name]
			if !ok {
				v = "PASS"
			}
			b.WriteString("=== RUN   " + name + "\n")
			switch v {
			case "sub-skip":
				b.WriteString("=== RUN   " + name + "/sub\n    x_test.go:1: toggles and writes need Linux\n" +
					"    --- SKIP: " + name + "/sub (0.00s)\n--- PASS: " + name + " (0.01s)\n")
				continue
			case "SKIP":
				b.WriteString("    x_test.go:1: toggles and writes need Linux\n")
			}
			b.WriteString("--- " + v + ": " + name + " (0.01s)\n")
		}
		path := filepath.Join(t.TempDir(), "nginx-linux.log")
		if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		return readResults(t, path)
	}
	if p := nginxLinuxProblems(logOf(nil)); len(p) != 0 {
		t.Errorf("a log with every case PASS: %v", p)
	}
	// Leaving a case out of the log is what a -test.run that dropped its name does.
	var dropped strings.Builder
	for _, name := range nginxLinuxCases[1:] {
		dropped.WriteString("=== RUN   " + name + "\n--- PASS: " + name + " (0.01s)\n")
	}
	path := filepath.Join(t.TempDir(), "nginx-linux.log")
	if err := os.WriteFile(path, []byte(dropped.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		got  []string
		want string
	}{
		{nginxLinuxProblems(readResults(t, path)), nginxLinuxCases[0] + " is missing"},
		{nginxLinuxProblems(logOf(map[string]string{"TestDockerEnabledWrite": "FAIL"})), "TestDockerEnabledWrite FAIL"},
		{nginxLinuxProblems(logOf(map[string]string{"TestPidfdSignal": "SKIP"})), "TestPidfdSignal is SKIP"},
		{nginxLinuxProblems(logOf(map[string]string{"TestDockerToggleWithReload": "sub-skip"})),
			"TestDockerToggleWithReload/sub skipped"},
	} {
		if g := strings.Join(c.got, "\n"); !strings.Contains(g, c.want) {
			t.Errorf("problems %q, want one naming %q", g, c.want)
		}
	}
}

// nginxDockerT1Cases are the T1 cases of nginx_docker_test.go (nginx-docker-
// runtime CR-8): the harness sets NEXUS_REQUIRE_DOCKER_NGINX=1, so each runs
// and passes in test.log. TestNginxDockerT1CasesComplete keeps the list whole.
var nginxDockerT1Cases = []string{
	"TestNginxDockerCapabilityAvailable", "TestNginxDockerStatusReadback", "TestNginxDockerLifecycleConverges",
	"TestNginxDockerConfigTest", "TestNginxDockerReloadConfirmed", "TestNginxDockerRestartPolicyAfterReload",
	"TestNginxDockerBadWriteRolledBack", "TestNginxDockerWhatIf", "TestNginxDockerDisabledWrite",
	"TestNginxDockerShadowUsesContainerDNS", "TestNginxDockerStoppedRefusals", "TestNginxDockerCrashLoopStart",
	"TestNginxDockerHostModeRestored",
}

func TestNginxDockerT1CasesComplete(t *testing.T) {
	dir, req := scanDir(t, "integration")
	b, err := os.ReadFile(filepath.Join(dir, "nginx_docker_test.go"))
	if err != nil {
		scanMissing(t, req, "nginx_docker_test.go is not beside this test: %v", err)
	}
	var found []string
	for name := range testBodies(string(b)) {
		found = append(found, name)
	}
	slices.Sort(found)
	for _, name := range found {
		if !slices.Contains(nginxDockerT1Cases, name) {
			t.Errorf("%s is a case of nginx_docker_test.go but not in nginxDockerT1Cases", name)
		}
	}
	for _, name := range nginxDockerT1Cases {
		if !slices.Contains(found, name) {
			t.Errorf("nginxDockerT1Cases lists %s, which is no case of nginx_docker_test.go", name)
		}
	}
}

// nginxDockerT1Problems checks test.log for the docker T1 cases: each ran and
// passed. A narrowed run (RUN set) checks nothing: it is the one reason a
// case may be absent, and the caller logs that it was not checked.
func nginxDockerT1Problems(rs []testResult) []string {
	var p []string
	for _, name := range nginxDockerT1Cases {
		r, ok := verdictOf(rs, name)
		switch {
		case !ok:
			p = append(p, fmt.Sprintf("test.log: %s is missing: the nginx docker T1 case did not run", name))
		case r.verdict != "PASS":
			p = append(p, fmt.Sprintf("test.log: %s is %s %s, want PASS", name, r.verdict, strings.TrimSpace(r.reason)))
		}
	}
	return p
}

func TestNginxDockerT1CasesChecked(t *testing.T) {
	var b strings.Builder
	for _, name := range nginxDockerT1Cases[1:] {
		if name != "TestNginxDockerWhatIf" {
			b.WriteString("=== RUN   " + name + "\n--- PASS: " + name + " (0.01s)\n")
		}
	}
	b.WriteString("=== RUN   TestNginxDockerWhatIf\n    x_test.go:1: the nested Engine is unavailable\n" +
		"--- SKIP: TestNginxDockerWhatIf (0.00s)\n")
	path := filepath.Join(t.TempDir(), "test.log")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(nginxDockerT1Problems(readResults(t, path)), "\n")
	for _, want := range []string{nginxDockerT1Cases[0] + " is missing", "TestNginxDockerWhatIf is SKIP"} {
		if !strings.Contains(got, want) {
			t.Errorf("problems %q, want one naming %q", got, want)
		}
	}
}

// harnessLogs is the directory run.sh copied the harness logs to. The tests
// that read it run on their own, after integration.test (run.sh skips them
// in that run).
func harnessLogs(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("NEXUS_HARNESS_LOGS")
	if dir == "" {
		t.Fatal("NEXUS_HARNESS_LOGS is unset: run.sh runs this after the parity suites and integration.test")
	}
	return dir
}

// nginx-docker-runtime TC-78, CR-21: the nginx package's T0-root cases ran as
// root and passed. Its verdict is its own test, so a regression here is not
// hidden inside TestParitySuitesRanAsRoot, which the known test.log FAILs
// keep red.
func TestNginxRootSuiteRan(t *testing.T) {
	for _, p := range nginxRootProblems(readResults(t, filepath.Join(harnessLogs(t), "nginx-root.log"))) {
		t.Error(p)
	}
}

// nginx-docker-runtime CR-1, CR-21: the T0-linux cases ran as the
// unprivileged parity user and passed.
func TestNginxLinuxSuiteRan(t *testing.T) {
	for _, p := range nginxLinuxProblems(readResults(t, filepath.Join(harnessLogs(t), "nginx-linux.log"))) {
		t.Error(p)
	}
}

// nginx-docker-runtime CR-8, CR-21: the docker T1 cases ran and passed in
// test.log. run.sh sets NEXUS_HARNESS_NGINX_DOCKER_T1=0 on a narrowed run
// (RUN) and on the Pi-hole image, which has no nested Engine.
func TestNginxDockerT1Ran(t *testing.T) {
	switch v := os.Getenv("NEXUS_HARNESS_NGINX_DOCKER_T1"); v {
	case "1":
	case "0":
		t.Skip("the nginx docker T1 cases are not required on this run (RUN is set, or the Pi-hole image)")
	default:
		t.Fatalf("NEXUS_HARNESS_NGINX_DOCKER_T1 is %q: run.sh sets it to 1 or 0", v)
	}
	for _, p := range nginxDockerT1Problems(readResults(t, filepath.Join(harnessLogs(t), "test.log"))) {
		t.Error(p)
	}
}

// nginx-provider TC-46: Parity suites run as root on both harnesses, and
// gated cases are not silently skipped. run.sh runs this test on its own,
// after integration.test, with the logs copied to $NEXUS_HARNESS_LOGS.
func TestParitySuitesRanAsRoot(t *testing.T) {
	dir := harnessLogs(t)
	here := detectedInit()
	other := map[platform.InitSystem]platform.InitSystem{platform.Systemd: platform.OpenRC, platform.OpenRC: platform.Systemd}[here]
	if other == "" {
		t.Fatalf("harness init system %s", here)
	}

	// The parity suites as root: every process-backend subtest and every
	// root-only cgroup test passes, and nothing root, cgroup or
	// init-related is skipped.
	for _, log := range []string{"ops.log", "detach.log"} {
		rs := readResults(t, filepath.Join(dir, log))
		var process int
		for _, r := range rs {
			if r.verdict == "FAIL" {
				t.Errorf("%s: %s FAIL", log, r.name)
			}
			if slices.Contains(strings.Split(r.name, "/"), "process") {
				process++
				if r.verdict != "PASS" {
					t.Errorf("%s: process-backend subtest %s is %s %s", log, r.name, r.verdict, r.reason)
				}
			}
			if want, ok := perInitCases[r.name]; ok {
				if r.verdict != want[here] {
					t.Errorf("%s (root): %s is %s on %s, want %s %s", log, r.name, r.verdict, here, want[here], r.reason)
				}
				continue
			}
			if r.verdict == "SKIP" && privilegedSkipRE.MatchString(r.reason) {
				t.Errorf("%s (root): %s skipped: %s", log, r.name, strings.TrimSpace(r.reason))
			}
		}
		t.Logf("%s: %d results, %d process-backend subtests", log, len(rs), process)
		if log == "ops.log" && process == 0 {
			t.Errorf("ops.log has no process-backend subtest: the parity suites did not run per backend")
		}
		if log == "detach.log" {
			for _, name := range rootOnlyCgroupTests {
				if r, ok := verdictOf(rs, name); !ok || r.verdict != "PASS" {
					t.Errorf("detach.log: %s is %q %s, want PASS as root with cgroup v2", name, r.verdict, r.reason)
				}
			}
		}
	}
	// The nginx gates (T0-root, T0-linux and docker T1) report under their own
	// test names below, not here (CR-21).
	// The same suites as an unprivileged user pass too; there the root-only
	// cases skip with "needs root" (CON-10 is the process backend without
	// a cgroup).
	for _, log := range []string{"ops-nonroot.log", "detach-nonroot.log"} {
		rs := readResults(t, filepath.Join(dir, log))
		var skips []string
		for _, r := range rs {
			switch r.verdict {
			case "FAIL":
				t.Errorf("%s: %s FAIL", log, r.name)
			case "SKIP":
				skips = append(skips, r.name+": "+strings.TrimSpace(r.reason))
			}
		}
		t.Logf("%s: %d results; skips:\n%s", log, len(rs), strings.Join(skips, "\n"))
		if len(rs) == 0 {
			t.Errorf("%s has no results", log)
		}
	}

	// integration.test: gated cases skip only on the other platform, with
	// requireInit's reason; any other skip naming root, cgroups or an init
	// system fails.
	rs := readResults(t, filepath.Join(dir, "test.log"))
	var gated []string
	for _, r := range rs {
		if r.verdict == "FAIL" {
			t.Errorf("test.log: %s FAIL", r.name)
		}
		if r.verdict != "SKIP" {
			continue
		}
		if m := gateRE.FindStringSubmatch(r.reason); m != nil {
			if m[1] != string(other) || m[2] != string(here) {
				t.Errorf("test.log: %s skipped on %s with %q: a gate must name the other init system", r.name, here, m[0])
			}
			gated = append(gated, r.name)
			continue
		}
		if m := aptGateRE.FindStringSubmatch(r.reason); m != nil {
			if platform.Current().OS.IsDebianFamily() {
				t.Errorf("test.log: %s skipped for apt on %s, which has apt", r.name, m[1])
			}
			gated = append(gated, r.name)
			continue
		}
		if privilegedSkipRE.MatchString(r.reason) {
			t.Errorf("test.log: %s skipped on its own platform: %s", r.name, strings.TrimSpace(r.reason))
		}
	}
	t.Logf("test.log: %d results; %d gated to %s or to apt: %s", len(rs), len(gated), other, strings.Join(gated, ", "))
	// TC-50: the systemd cgroup control runs on systemd and is gated on
	// OpenRC, and the reverse for the OpenRC survival suite.
	for name, on := range map[string]platform.InitSystem{
		"TestSetsidChildInDaemonCgroupDies": platform.Systemd,
		"TestOpenRCServiceLifecycle":        platform.OpenRC,
	} {
		r, ok := verdictOf(rs, name)
		if !ok {
			t.Logf("test.log: %s did not run (RUN narrowed the run)", name)
			continue
		}
		want := "PASS"
		if on != here {
			want = "SKIP"
		}
		if r.verdict != want {
			t.Errorf("test.log: %s is %s on %s, want %s", name, r.verdict, here, want)
		}
	}
}

// nginx-provider TC-49: The release nexusd is static and runs on musl. The
// harness nexusd is built CGO_ENABLED=0, as RELEASE_BUILD is.
func TestReleaseBinaryStaticOnMusl(t *testing.T) {
	requireInit(t, platform.OpenRC)
	if out, err := sh(time.Minute, "apk", "info", "-e", "gcompat"); err == nil {
		t.Fatalf("gcompat is installed (%s): the musl check would prove nothing", strings.TrimSpace(out))
	}
	f, err := elf.Open(nexusdBin)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			t.Fatalf("%s has a PT_INTERP program header", nexusdBin)
		}
	}
	if f.Section(".dynamic") != nil {
		needed, err := f.DynString(elf.DT_NEEDED)
		if err != nil || len(needed) > 0 {
			t.Fatalf("%s: DT_NEEDED %v (%v)", nexusdBin, needed, err)
		}
	}
	t.Logf("%s: no PT_INTERP, no DT_NEEDED; %s", nexusdBin, strings.TrimSpace(mustSh(t, nexusdBin, "-version")))

	// serve, then GET /healthz, with the C library being musl only.
	startPlainNexusd(t, "tc49")

	// runAs resolves from /etc/passwd through pure-Go os/user. validate-config
	// accepts the catalog but does not look the account up; the scripts
	// provider does at invoke (integrity.go lookupAccount), so a real user's
	// script runs under its UID and an unknown user's is refused.
	if _, err := sh(time.Minute, "id", "nexusrun"); err != nil {
		mustSh(t, "adduser", "-D", "-H", "nexusrun")
	}
	uid := strings.TrimSpace(mustSh(t, "id", "-u", "nexusrun"))
	dir := testDir(t, "tc49")
	script := installScript(t, filepath.Join(dir, "id.sh"), "#!/bin/sh\necho \"uid=$(id -u)\"\n")
	catalog := catalogYAML(entry{id: "known", path: script, runAs: "nexusrun"}, entry{id: "unknown", path: script, runAs: "nexus-no-such-user"})
	cfg := filepath.Join(t.TempDir(), "nexusd.yaml")
	body := fmt.Sprintf("listen: [\"127.0.0.1:7443\"]\ntls: {mode: off}\nproviders:\n  scripts:\n    enabled: true\n    catalog:\n%s", catalog)
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	out := mustSh(t, nexusdBin, "validate-config", "--config", cfg)
	t.Logf("validate-config: %s", strings.TrimSpace(out))

	d := newScriptsd(t, "tc49", catalog)
	op, _ := d.waitTerminal(d.invoke("known", nil).ID, time.Minute)
	logs := d.logs(op.ID)
	t.Logf("runAs nexusrun: %s %v %q", op.Status, op.Error, logs)
	if op.Status != apitypes.StatusSucceeded || !strings.Contains(logs, "uid="+uid+"\n") {
		t.Errorf("runAs nexusrun: %s %v, output %q, want uid=%s", op.Status, op.Error, logs, uid)
	}
	code, resp := d.post("unknown", nil)
	refused := code >= 400
	if code == http.StatusAccepted {
		var started apitypes.Operation
		if err := json.Unmarshal(resp, &started); err != nil {
			t.Fatal(err)
		}
		op, _ := d.waitTerminal(started.ID, time.Minute)
		refused = op.Status == apitypes.StatusFailed
		resp = fmt.Appendf(resp, " -> %s %v", op.Status, op.Error)
	}
	t.Logf("runAs nexus-no-such-user: %d %s", code, resp)
	if !refused || !strings.Contains(string(resp), "nexus-no-such-user") {
		t.Errorf("runAs nexus-no-such-user: %d %s, want the invoke refused naming the user", code, resp)
	}
}

// nginx-provider TC-50: The Ubuntu harness still passes every existing
// suite, with platform gating. The run as a whole, its log committed to
// docs/verification/, is the evidence that the existing suites pass; this
// test checks the gate itself.
func TestRequireInitGating(t *testing.T) {
	requireInit(t, platform.Systemd)
	ran := false
	gated := t.Run("openrc-gated", func(t *testing.T) {
		requireInit(t, platform.OpenRC)
		ran = true
	})
	if ran || !gated {
		t.Fatalf("requireInit(OpenRC) on systemd did not skip (ran %v)", ran)
	}
	// The reason test.log shows for that skip, which TC-46 reads.
	if _, reason := initGate(platform.OpenRC, detectedInit()); reason != "requires openrc (detected systemd)" {
		t.Fatalf("the gate's reason is %q", reason)
	}
}
