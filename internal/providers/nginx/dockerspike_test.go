// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Stub-style: SKIP-only (nginx-docker-runtime)
//
// planning/nginx-docker-runtime/test-cases.md TC-S1 to TC-S11, TC-S13 and
// TC-124 (WI 1.4), TC-118 (WI 5.1), TC-119 (WI 2.3) and TC-125 (WI 5.2).
// Every owner has removed its skip. An un-skipped passing test is the GREEN
// signal (test-strategy.md, RED Stub Style).
//
// The spike's T0 half: everything here reads committed files, so it runs on
// every platform without root or an Engine. The verdicts are recomputed
// from the readbacks under testdata/docker/spike/ by WI 1.4's rules, and the
// README's verdicts are compared with them, never the other way round.
//
// The verdicts that read the exec'd stand-in apply the liveness rule
// (standLive): a child that died before its execve is a zombie whose other
// readings prove nothing. The negative control confine-pdeathsig.txt is the
// same confinement run on the same container by probe confine
// --neg-pdeathsig, with the fork's Pdeathsig that WI 1.4's first run
// falsified; its verdicts are recomputed too, and it must be rejected
// (Replanning (spike, WI 1.4)).

package nginx

import (
	"bytes"
	"debug/elf"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/scanner"
	"go/token"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	spikeDirRel = "testdata/docker/spike"
	// spikeNegReadback is the negative control: the confine run with the
	// fork's Pdeathsig, which WI 1.4's first run falsified. It has a
	// provenance header and a README row and is scrubbed like the others,
	// but it gates nothing (README.md, "Negative control").
	spikeNegReadback = "confine-pdeathsig.txt"
	tmpfsMagic       = 0x01021994 // TMPFS_MAGIC, statfs(2)
)

var (
	spikeReadbacks   = []string{"env.txt", "proc-master.txt", "exec-pid.txt", "join.txt", "confine.txt", "devino.txt", "tmpfs.txt"}
	spikeHeaderKeys  = []string{"host-kind", "kernel", "engine", "runc", "image-digest", "date", "command"}
	spikeAssumptions = []string{"A-1", "A-3", "A-4", "A-5", "A-7", "A-9", "A-27", "A-28", "A-40", "A-41", "A-43", "A-44", "A-45", "A-46", "A-47", "A-48"}
	// spikeRetiredReadbacks are files of earlier formats that must not be
	// present: D-12's procfs.txt, and the first run's diagnostic.
	spikeRetiredReadbacks = []string{"procfs.txt", "confine-no-pdeathsig.txt"}
	// spikeNegAssumptions are the ones the negative control recomputes,
	// those that read confine.txt, with the outcomes it must give. A-48 has
	// none: a zombie keeps its process group (N-21). A-46 is falsified or,
	// without AppArmor, not-exercised. A-45 stays confirmed: the cgroup
	// entry happens before the fork.
	spikeNegAssumptions = []spikeNegOutcome{
		{"A-3", []string{"falsified"}},
		{"A-5", []string{"falsified"}},
		{"A-40", []string{"falsified"}},
		{"A-41", []string{"falsified"}},
		{"A-43", []string{"falsified"}},
		{"A-44", []string{"falsified"}},
		{"A-45", []string{"confirmed"}},
		{"A-46", []string{"falsified", "not-exercised"}},
		{"A-47", []string{"falsified"}},
	}
	spikePlaceholderID   = strings.Repeat("0123456789abcdef", 4)
	spikePlaceholderHost = spikePlaceholderID[:12]
	// spikeHashKeys are tmpfs.txt's sha256 values, the only 64-hex strings
	// besides the placeholder and the image digest.
	spikeHashKeys = []string{"ctr_mountinfo_before", "ctr_mountinfo_after", "host_mountinfo_before", "host_mountinfo_after", "tree_before", "tree_after"}
)

// spikeGateTable is the architecture's "Entry gates from the contract
// spike" (Phases), with D-13's rows.
var spikeGateTable = []struct {
	wi          string
	assumptions []string
}{
	{"2.3", []string{"A-7", "A-9"}},
	{"4.1", []string{"A-7", "A-9"}},
	{"5.1", []string{"A-1", "A-3", "A-43"}},
	{"5.2", []string{"A-1", "A-3", "A-4", "A-5", "A-27", "A-28", "A-40", "A-41", "A-43", "A-44", "A-45", "A-46", "A-47", "A-48"}},
}

// spikeNegOutcome is an assumption the negative control recomputes, with
// the verdicts it may give.
type spikeNegOutcome struct {
	id   string
	want []string
}

type spikeFile struct {
	header map[string]string
	kv     map[string]string
	errors []string
	lines  []string
}

type spikeData struct {
	files  map[string]*spikeFile
	readme string
	load   []string // problems found while loading
}

type spikeVerdict struct {
	status string // confirmed, falsified, not-exercised or invalid
	why    []string
}

func (v spikeVerdict) String() string {
	if len(v.why) == 0 {
		return v.status
	}
	return v.status + " (" + strings.Join(v.why, "; ") + ")"
}

func spikeDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(spikeDirRel)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// spikeModuleRoot is the directory of go.mod above the package.
func spikeModuleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the package")
		}
		dir = parent
	}
}

// spikeToolchain is the module's toolchain: go.mod's toolchain line, else
// "go" plus its go line.
func spikeToolchain(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(spikeModuleRoot(t), "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	var goLine string
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[0] == "toolchain" {
			return f[1]
		}
		if len(f) == 2 && f[0] == "go" {
			goLine = "go" + f[1]
		}
	}
	if goLine == "" {
		t.Fatal("go.mod has neither a toolchain nor a go line")
	}
	return goLine
}

func parseSpikeFile(b []byte) *spikeFile {
	f := &spikeFile{header: map[string]string{}, kv: map[string]string{}}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "# "); ok {
			if k, v, ok := strings.Cut(rest, ":"); ok {
				f.header[k] = strings.TrimSpace(v)
			}
			continue
		}
		f.lines = append(f.lines, line)
		k, v, _ := strings.Cut(line, "=")
		if k == "error" {
			f.errors = append(f.errors, v)
			continue
		}
		f.kv[k] = v
	}
	return f
}

// loadSpike reads the seven readbacks, the negative control and README.md.
func loadSpike(dir string) *spikeData {
	d := &spikeData{files: map[string]*spikeFile{}}
	for _, name := range spikeAllReadbacks() {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			d.load = append(d.load, fmt.Sprintf("%s: missing readback (%v)", name, err))
			continue
		}
		d.files[name] = parseSpikeFile(b)
	}
	b, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if err != nil {
		d.load = append(d.load, fmt.Sprintf("README.md: %v", err))
	}
	d.readme = string(b)
	return d
}

// spikeAllReadbacks is the seven readbacks and the negative control.
func spikeAllReadbacks() []string {
	return append(slices.Clone(spikeReadbacks), spikeNegReadback)
}

// v is file's value of key, or a marker that fails every comparison.
func (d *spikeData) v(file, key string) string {
	f := d.files[file]
	if f == nil {
		return "<no " + file + ">"
	}
	v, ok := f.kv[key]
	if !ok {
		return "<missing>"
	}
	return v
}

// withConfine is d with confine.txt's body replaced by the named file's.
func (d *spikeData) withConfine(name string) *spikeData {
	c := &spikeData{files: map[string]*spikeFile{}, readme: d.readme}
	for k, f := range d.files {
		c.files[k] = f
	}
	c.files["confine.txt"] = d.files[name]
	return c
}

// spikeTable returns the rows of the README table whose header's first
// cell is first, as trimmed cells with backticks removed.
func spikeTable(readme, first string) [][]string {
	var rows [][]string
	in := false
	for _, line := range strings.Split(readme, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			in = false
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.Trim(strings.TrimSpace(cells[i]), "`")
		}
		switch {
		case !in && cells[0] == first:
			in = true
		case in && strings.HasPrefix(cells[0], "---"):
		case in:
			rows = append(rows, cells)
		}
	}
	return rows
}

// ---- TC-S1: provenance ----

func spikeProvenanceProblems(d *spikeData) []string {
	p := slices.Clone(d.load)
	rows := spikeTable(d.readme, "File")
	for _, name := range spikeAllReadbacks() {
		f := d.files[name]
		if f == nil {
			continue
		}
		for _, k := range spikeHeaderKeys {
			if f.header[k] == "" {
				p = append(p, fmt.Sprintf("%s: header %s is missing or empty", name, k))
			}
		}
		if hk := f.header["host-kind"]; hk != "harness-nested" && hk != "real-host" {
			p = append(p, fmt.Sprintf("%s: header host-kind %q is neither harness-nested nor real-host", name, hk))
		}
		var mine [][]string
		for _, r := range rows {
			if r[0] == name {
				mine = append(mine, r)
			}
		}
		if len(mine) != 1 {
			p = append(p, fmt.Sprintf("README.md: %d provenance rows for %s, want 1", len(mine), name))
			continue
		}
		r := mine[0]
		if len(r) != 8 {
			p = append(p, fmt.Sprintf("README.md: the provenance row of %s has %d cells, want 8", name, len(r)))
			continue
		}
		for i, k := range []string{"host-kind", "kernel", "engine", "runc", "image-digest", "command", "date"} {
			if r[i+1] != f.header[k] {
				p = append(p, fmt.Sprintf("README.md: %s's %s is %q, its header's is %q", name, k, r[i+1], f.header[k]))
			}
		}
		if f.header["image-digest"] != d.v("env.txt", "image_digest") {
			p = append(p, fmt.Sprintf("%s: header image-digest %s is not env.txt's image_digest %s", name, f.header["image-digest"], d.v("env.txt", "image_digest")))
		}
	}
	if so := d.v("env.txt", "security_options"); strings.Contains(so, "name=rootless") || strings.Contains(so, "name=userns") {
		p = append(p, fmt.Sprintf("env.txt security_options=%s: the spike did not run on a rootful Engine without userns-remap", so))
	}
	if r := d.v("env.txt", "runc"); r == "" || strings.HasPrefix(r, "<") {
		p = append(p, "env.txt runc is empty: the Engine's runtime is not runc")
	}
	if aa := d.v("env.txt", "apparmor"); aa != "Y" && aa != "N" && aa != "absent" {
		p = append(p, fmt.Sprintf("env.txt apparmor=%s, want Y, N or absent", aa))
	}
	return append(p, spikeOneRunProblems(d)...)
}

// spikeOneRunProblems checks that the eight files come from one run on one
// container: the same host and image in every header, the master's PID in
// both confine commands, and the negative control marked as such.
func spikeOneRunProblems(d *spikeData) []string {
	var p []string
	ref := d.files["env.txt"]
	for _, name := range spikeAllReadbacks() {
		f := d.files[name]
		if f == nil || ref == nil || name == "env.txt" {
			continue
		}
		for _, k := range []string{"host-kind", "kernel", "engine", "runc", "image-digest"} {
			if f.header[k] != ref.header[k] {
				p = append(p, fmt.Sprintf("%s: header %s %q differs from env.txt's %q: the readbacks are not from one run", name, k, f.header[k], ref.header[k]))
			}
		}
	}
	pid := d.v("proc-master.txt", "pid")
	for _, name := range []string{"confine.txt", spikeNegReadback} {
		f := d.files[name]
		if f == nil {
			continue
		}
		m := regexp.MustCompile(`--pid (\S+)`).FindStringSubmatch(f.header["command"])
		if m == nil || m[1] != pid {
			p = append(p, fmt.Sprintf("%s: the command's --pid is not proc-master.txt's pid %s: %s", name, pid, f.header["command"]))
		}
	}
	if f := d.files[spikeNegReadback]; f != nil {
		if !strings.HasSuffix(f.header["command"], " --neg-pdeathsig") {
			p = append(p, fmt.Sprintf("%s: the command does not end in --neg-pdeathsig: %s", spikeNegReadback, f.header["command"]))
		}
		if len(f.lines) == 0 || f.lines[0] != "neg=pdeathsig" {
			first := "<empty>"
			if len(f.lines) > 0 {
				first = f.lines[0]
			}
			p = append(p, fmt.Sprintf("%s: the first body line is %s, want neg=pdeathsig (key neg)", spikeNegReadback, first))
		}
	}
	return p
}

// spikeGatedRunProblems checks that confine.txt is the gated run, forked
// without Pdeathsig: no flag after --sleep <path> in its command, and no neg
// or diag key in its body (TC-S5).
func spikeGatedRunProblems(d *spikeData) []string {
	f := d.files["confine.txt"]
	if f == nil {
		return nil
	}
	var p []string
	if m := regexp.MustCompile(`--sleep \S+(.*)$`).FindStringSubmatch(f.header["command"]); m == nil {
		p = append(p, fmt.Sprintf("confine.txt is not the gated run: its command has no --sleep <path>: %s", f.header["command"]))
	} else if rest := strings.TrimSpace(m[1]); rest != "" {
		p = append(p, fmt.Sprintf("confine.txt is not the gated run: %s after --sleep <path>", rest))
	}
	for _, k := range []string{"neg", "diag"} {
		if v, ok := f.kv[k]; ok {
			p = append(p, fmt.Sprintf("confine.txt is not the gated run: %s=%s", k, v))
		}
	}
	return p
}

// spikeExtraFileProblems reports files beside the readbacks that the
// format does not have: D-12's procfs.txt above all.
func spikeExtraFileProblems(dir string) []string {
	var p []string
	ents, err := os.ReadDir(dir)
	if err != nil {
		return []string{err.Error()}
	}
	for _, e := range ents {
		n := e.Name()
		switch n {
		case "procfs.txt":
			p = append(p, "procfs.txt: D-12's readback is present; D-13 replaced it with confine.txt")
			continue
		case "confine-no-pdeathsig.txt":
			p = append(p, "confine-no-pdeathsig.txt: the first run's diagnostic is present; the re-run's confine.txt is that sequence")
			continue
		}
		if strings.HasSuffix(n, ".txt") && !slices.Contains(spikeAllReadbacks(), n) {
			p = append(p, fmt.Sprintf("%s: not a readback of the format", n))
		}
	}
	return p
}

// ---- verdicts (TC-S2 to TC-S6, TC-S13) ----

type spikeCheck struct {
	d   *spikeData
	why []string
}

func (c *spikeCheck) failf(format string, a ...any) { c.why = append(c.why, fmt.Sprintf(format, a...)) }

// is requires file's key to be want.
func (c *spikeCheck) is(file, key, want string) {
	if got := c.d.v(file, key); got != want {
		c.failf("%s %s=%s, want %s", file, key, got, want)
	}
}

// same requires file's key to equal other's oKey.
func (c *spikeCheck) same(file, key, other, oKey string) {
	got, want := c.d.v(file, key), c.d.v(other, oKey)
	if got != want || strings.HasPrefix(want, "<") {
		c.failf("%s %s=%s, want %s's %s %s", file, key, got, other, oKey, want)
	}
}

func (c *spikeCheck) verdict() spikeVerdict {
	if len(c.why) == 0 {
		return spikeVerdict{status: "confirmed"}
	}
	return spikeVerdict{status: "falsified", why: c.why}
}

func spikeHex(s string) (uint64, bool) {
	n, err := strconv.ParseUint(s, 16, 64)
	return n, err == nil
}

func spikeCSV(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// spikeErrnoRe is an errno name, such as ENOENT or ESRCH: the probe could
// not read the stand-in.
var spikeErrnoRe = regexp.MustCompile(`^E[A-Z0-9]+$`)

// standLive checks that the stand-in was a live exec of exec_path when the
// probe read it: a child that died before its execve is a zombie whose
// other readings are not those of the exec'd process.
func (c *spikeCheck) standLive() {
	st, exe, want := c.d.v("confine.txt", "stand_state"), c.d.v("confine.txt", "stand_exe"), c.d.v("exec-pid.txt", "exec_path")
	if strings.HasPrefix(st, "Z") || strings.HasPrefix(st, "X") || strings.HasPrefix(st, "<") || spikeErrnoRe.MatchString(st) || (exe != want && exe != want+" (deleted)") {
		c.failf("confine.txt stand_state=%s, stand_exe=%s: the forked stand-in did not reach its execve of %s, so its readings are not an exec'd process's", st, exe, want)
	}
}

// aaExercised is A-46's condition: AppArmor is on and the container has a
// profile.
func aaExercised(d *spikeData) bool {
	p := d.v("proc-master.txt", "apparmor_profile")
	return d.v("env.txt", "apparmor") == "Y" && p != "" && p != "unconfined" && !strings.HasPrefix(p, "<")
}

// spikeVerdicts recomputes every assumption's verdict from the readbacks.
func spikeVerdicts(d *spikeData, toolchain string) map[string]spikeVerdict {
	v := map[string]spikeVerdict{}
	const pm, ep, jn, cf, dv, tf, env = "proc-master.txt", "exec-pid.txt", "join.txt", "confine.txt", "devino.txt", "tmpfs.txt", "env.txt"
	check := func() *spikeCheck { return &spikeCheck{d: d} }

	// A-7 (TC-S2).
	c := check()
	if exe := d.v(pm, "exe"); exe != "/usr/sbin/nginx" && exe != "/usr/sbin/nginx (deleted)" {
		c.failf("%s exe=%s, want /usr/sbin/nginx or /usr/sbin/nginx (deleted)", pm, exe)
	}
	exe, path := d.v(ep, "exe"), d.v(ep, "exec_path")
	if !strings.HasPrefix(path, "/") || strings.TrimSuffix(exe, " (deleted)") == "/usr"+path {
		v["A-7"] = spikeVerdict{status: "invalid", why: []string{fmt.Sprintf("%s exec_path=%s against exe=%s: exec_path is not canonical: use readlink -f (review F30)", ep, path, exe)}}
	} else {
		if exe != path && exe != path+" (deleted)" {
			c.failf("%s exe=%s, want its exec_path %s or %s (deleted)", ep, exe, path, path)
		}
		v["A-7"] = c.verdict()
	}

	// A-9 (TC-S3).
	c = check()
	c.is(ep, "running", "true")
	if n, err := strconv.Atoi(d.v(ep, "exec_pid")); err != nil || n <= 0 || d.v(ep, "exec_pid") == d.v(pm, "pid") {
		c.failf("%s exec_pid=%s, want a positive PID other than the master's %s", ep, d.v(ep, "exec_pid"), d.v(pm, "pid"))
	}
	c.same(ep, "ns_pid", pm, "ns_pid")
	if d.v(ep, "ns_pid") == d.v(pm, "host_ns_pid") {
		c.failf("%s ns_pid=%s is the host's PID namespace (%s host_ns_pid)", ep, d.v(ep, "ns_pid"), pm)
	}
	c.is(ep, "cmdline", "sleep 30")
	c.is(ep, "kill", "ok")
	c.is(ep, "after_running", "false")
	c.is(ep, "after_exit_code", "137")
	v["A-9"] = c.verdict()

	// A-1 (TC-S4).
	c = check()
	for _, k := range []string{"joins", "ok", "hostname_ok", "osrelease_ok", "http_ok"} {
		c.is(jn, k, "100")
	}
	switch h := d.v(jn, "host_http"); h {
	case "refused":
	case "answered":
		c.failf("%s host_http=answered: the network check is vacuous: the host answers on the marker port", jn)
	default:
		c.failf("%s host_http=%s, want refused", jn, h)
	}
	if p, err := strconv.Atoi(d.v(jn, "join_port")); err != nil || p < 20000 || p > 29999 {
		c.failf("%s join_port=%s, want 20000 to 29999", jn, d.v(jn, "join_port"))
	}
	if f := d.files[jn]; f != nil {
		for _, e := range f.errors {
			c.failf("%s error=%s", jn, e)
		}
	}
	v["A-1"] = c.verdict()

	// A-43 (TC-S4).
	c = check()
	c.is(jn, "ipcns_ok", "100")
	c.is(jn, "pidns_ok", "100")
	if f := d.files[jn]; f != nil {
		for _, e := range f.errors {
			if strings.HasPrefix(e, "setns-ipc") || strings.HasPrefix(e, "setns-pid") {
				c.failf("%s error=%s", jn, e)
			}
		}
	}
	c.same(cf, "stand_ns_pid", pm, "ns_pid")
	c.same(cf, "stand_ns_ipc", pm, "ns_ipc")
	v["A-43"] = c.verdict()

	// A-3 (TC-S5).
	c = check()
	c.is(cf, "pre_readlink_self", "ENOENT")
	c.is(cf, "setup_readlink_self", "ok")
	c.is(cf, "nginx_t_exit", "0")
	v["A-3"] = c.verdict()

	// A-4 (TC-S5).
	c = check()
	c.is(cf, "setup_proc", "ok")
	c.is(cf, "setup_detach", "ok")
	c.same(tf, "ctr_mountinfo_after", tf, "ctr_mountinfo_before")
	c.same(tf, "host_mountinfo_after", tf, "host_mountinfo_before")
	v["A-4"] = c.verdict()

	// A-27 (TC-S6).
	c = check()
	c.same(dv, "ctr_dev", dv, "host_dev")
	c.same(dv, "ctr_ino", dv, "host_ino")
	v["A-27"] = c.verdict()

	// A-28 (TC-S6).
	c = check()
	if m, err := strconv.ParseUint(strings.TrimPrefix(d.v(tf, "fstatfs_magic"), "0x"), 16, 64); err != nil || m != tmpfsMagic {
		c.failf("%s fstatfs_magic=%s, want TMPFS_MAGIC 0x%x", tf, d.v(tf, "fstatfs_magic"), tmpfsMagic)
	}
	c.is(tf, "entries", "default.conf,extra,nexus-spike-marker.conf")
	c.is(tf, "marker", "ok")
	c.same(tf, "ctr_mountinfo_after", tf, "ctr_mountinfo_before")
	c.same(tf, "tree_after", tf, "tree_before")
	v["A-28"] = c.verdict()

	// D-13 (TC-S13).
	capBnd, bndOK := spikeHex(d.v(pm, "cap_bnd"))

	c = check() // A-5
	c.is(cf, "narrow", "ok")
	for _, k := range []string{"stand_cap_bnd", "stand_cap_prm", "stand_cap_eff"} {
		if got, ok := spikeHex(d.v(cf, k)); !ok || !bndOK || got != capBnd {
			c.failf("%s %s=%s, want %s's cap_bnd %s", cf, k, d.v(cf, k), pm, d.v(pm, "cap_bnd"))
		}
	}
	for _, k := range []string{"stand_cap_inh", "stand_cap_amb"} {
		if got, ok := spikeHex(d.v(cf, k)); !ok || got != 0 {
			c.failf("%s %s=%s, want 0", cf, k, d.v(cf, k))
		}
	}
	c.is(cf, "stand_nnp", "1")
	c.standLive()
	v["A-5"] = c.verdict()

	c = check() // A-40
	standPIDs, ctrPIDs := spikeCSV(d.v(cf, "stand_proc_pids")), spikeCSV(d.v(cf, "ctr_pids"))
	for _, p := range standPIDs {
		if _, err := strconv.Atoi(p); err != nil {
			c.failf("%s stand_proc_pids=%s is not a PID list", cf, d.v(cf, "stand_proc_pids"))
			break
		}
		if !slices.Contains(ctrPIDs, p) {
			c.failf("%s stand_proc_pids=%s holds %s, not in ctr_pids %s: the shadow's /proc lists a process outside the container", cf, d.v(cf, "stand_proc_pids"), p, d.v(cf, "ctr_pids"))
			break
		}
	}
	if !slices.Equal(standPIDs, ctrPIDs) {
		c.failf("%s stand_proc_pids=%s, want ctr_pids %s", cf, d.v(cf, "stand_proc_pids"), d.v(cf, "ctr_pids"))
	}
	if !slices.Contains(standPIDs, d.v(cf, "stand_ctr_pid")) {
		c.failf("%s stand_proc_pids=%s lacks stand_ctr_pid %s", cf, d.v(cf, "stand_proc_pids"), d.v(cf, "stand_ctr_pid"))
	}
	c.is(cf, "stand_core_pattern_wronly", "EROFS")
	if m := d.v(cf, "stand_ns_mnt"); !strings.HasPrefix(m, "mnt:[") || m == d.v(pm, "ns_mnt") {
		c.failf("%s stand_ns_mnt=%s, want a mount namespace other than %s's ns_mnt %s (the private copy)", cf, m, pm, d.v(pm, "ns_mnt"))
	}
	c.standLive()
	v["A-40"] = c.verdict()

	c = check() // A-45
	c.is(cf, "cgroup_enter", "ok")
	c.is(cf, "cgroup_match", "true")
	c.same(cf, "stand_cgroup", pm, "cgroup")
	if !regexp.MustCompile(`^\S+ \d+:\d+$`).MatchString(d.v(cf, "blk_dev")) {
		c.failf("%s blk_dev=%s, want <name> <major>:<minor>", cf, d.v(cf, "blk_dev"))
	}
	if o := d.v(cf, "blk_open_outside"); o != "ok" {
		c.failf("%s blk_open_outside=%s: the device check is vacuous: the node did not open outside the cgroup", cf, o)
	}
	c.is(cf, "blk_open_inside", "EPERM")
	v["A-45"] = c.verdict()

	c = check() // A-47
	c.is(cf, "filter", "ok")
	c.is(cf, "stand_seccomp", "2")
	for _, k := range []string{"f_keyctl", "f_unshare_userns", "f_personality"} {
		c.is(cf, k, "EPERM")
	}
	c.is(cf, "f_clone3", "ENOSYS")
	c.is(cf, "nginx_t_exit", "0")
	v["A-47"] = c.verdict()

	c = check() // A-44
	if n, err := strconv.Atoi(d.v(cf, "stand_pid")); err != nil || n <= 0 {
		c.failf("%s stand_pid=%s, want a positive PID (the fork under the filter)", cf, d.v(cf, "stand_pid"))
	}
	c.is(cf, "go_version", toolchain)
	c.standLive()
	v["A-44"] = c.verdict()

	if aaExercised(d) { // A-46
		c = check()
		c.same(cf, "stand_apparmor", pm, "apparmor")
		c.standLive()
		v["A-46"] = c.verdict()
	} else {
		v["A-46"] = spikeVerdict{status: "not-exercised", why: []string{fmt.Sprintf("%s apparmor=%s, %s apparmor_profile=%s", env, d.v(env, "apparmor"), pm, d.v(pm, "apparmor_profile"))}}
	}

	c = check() // A-41
	c.is(cf, "nginx_t_exit", "0")
	if tail := d.v(cf, "nginx_t_tail"); !strings.Contains(tail, "test is successful") {
		c.failf("%s nginx_t_tail=%q, want it to contain \"test is successful\"", cf, tail)
	}
	v["A-41"] = c.verdict()

	// A-48: no liveness rule, since a zombie keeps its process group.
	c = check()
	pg, sg := d.v(cf, "probe_pgrp"), d.v(cf, "stand_pgrp")
	if n, err := strconv.Atoi(pg); err != nil || n <= 0 {
		c.failf("%s probe_pgrp=%s, stand_pgrp=%s: probe_pgrp is not a positive integer", cf, pg, sg)
	} else if sg != pg {
		c.failf("%s stand_pgrp=%s, want probe_pgrp=%s: the fork did not keep the caller's process group", cf, sg, pg)
	}
	v["A-48"] = c.verdict()
	return v
}

// spikeInputProblems are the checks of the cases that are not a verdict:
// the master's title and uid (TC-S2), the kernel (TC-S3), the vacuity of the
// PID check and the scrubbed hostname (TC-S4), and D-13's inputs (TC-S13).
// They are keyed by the subtest that reports them.
func spikeInputProblems(d *spikeData) map[string][]string {
	const pm = "proc-master.txt"
	p := map[string][]string{}
	add := func(group, format string, a ...any) { p[group] = append(p[group], fmt.Sprintf(format, a...)) }
	if cl := d.v(pm, "cmdline"); !strings.HasPrefix(cl, "nginx: master process") {
		add("A-7", "%s cmdline=%s, want it to start with \"nginx: master process\"", pm, cl)
	}
	if f := strings.Fields(d.v(pm, "uid")); len(f) == 0 || f[0] != "0" {
		add("A-7", "%s uid=%s, want real uid 0 (ASM-1)", pm, d.v(pm, "uid"))
	}
	if maj, min, ok := spikeKernel(d.v("env.txt", "kernel")); !ok || maj < 5 || (maj == 5 && min < 3) {
		add("A-9", "env.txt kernel=%s, want 5.3 or later (pidfd_open and pidfd_send_signal, A-31)", d.v("env.txt", "kernel"))
	}
	if d.v(pm, "ns_pid") == d.v(pm, "host_ns_pid") {
		add("A-1 and A-43", "%s ns_pid=%s equals host_ns_pid: the PID check is vacuous: the container shares the host's PID namespace", pm, d.v(pm, "ns_pid"))
	}
	if h := d.v("join.txt", "container_hostname"); h != spikePlaceholderHost {
		add("A-1 and A-43", "join.txt container_hostname=%s, want the scrubbed placeholder %s", h, spikePlaceholderHost)
	}
	if id := d.v("join.txt", "image_os_id"); id == "" || strings.HasPrefix(id, "<") {
		add("A-1 and A-43", "join.txt image_os_id is empty")
	}
	bnd, ok := spikeHex(d.v(pm, "cap_bnd"))
	switch {
	case !ok:
		add("D-13", "%s cap_bnd=%s is not hex", pm, d.v(pm, "cap_bnd"))
	case bnd&(1<<21) != 0 || bnd&(1<<19) != 0:
		add("D-13", "%s cap_bnd=%s has CAP_SYS_ADMIN or CAP_SYS_PTRACE: the spike container is not a default one: A-5's narrowing would be vacuous", pm, d.v(pm, "cap_bnd"))
	}
	for _, c := range []struct {
		bit  uint
		name string
	}{{0, "CAP_CHOWN"}, {1, "CAP_DAC_OVERRIDE"}, {3, "CAP_FOWNER"}, {27, "CAP_MKNOD"}, {10, "CAP_NET_BIND_SERVICE"}} {
		if ok && bnd&(1<<c.bit) == 0 {
			add("D-13", "%s cap_bnd=%s lacks %s", pm, d.v(pm, "cap_bnd"), c.name)
		}
	}
	if eff, eok := spikeHex(d.v(pm, "cap_eff")); !eok || eff != bnd {
		add("D-13", "%s cap_eff=%s, want cap_bnd %s", pm, d.v(pm, "cap_eff"), d.v(pm, "cap_bnd"))
	}
	if cg := d.v(pm, "cgroup"); cg == "" || strings.HasPrefix(cg, "<") {
		add("D-13", "%s cgroup is empty", pm)
	}
	if l := d.v(pm, "process_label"); l != "" {
		add("D-13", "%s process_label=%s: the spike host labels containers: the docker shadow test refuses them (A-49)", pm, l)
	}
	return p
}

func spikeKernel(s string) (major, minor int, ok bool) {
	m := regexp.MustCompile(`^(\d+)\.(\d+)`).FindStringSubmatch(s)
	if m == nil {
		return 0, 0, false
	}
	major, _ = strconv.Atoi(m[1])
	minor, _ = strconv.Atoi(m[2])
	return major, minor, true
}

// ---- TC-S7: the README's verdicts and the gates ----

func spikeReadmeVerdictProblems(d *spikeData, v map[string]spikeVerdict) []string {
	var p []string
	rows := spikeTable(d.readme, "Assumption")
	seen := map[string]int{}
	for _, r := range rows {
		line := strings.Join(r, " | ")
		for _, d12 := range []string{"minimalProc", "procfs.txt", "shadowCapAllow"} {
			if strings.Contains(line, d12) {
				p = append(p, fmt.Sprintf("README.md: the verdict row %s names D-12's %s", r[0], d12))
			}
		}
		seen[r[0]]++
		if len(r) != 5 {
			p = append(p, fmt.Sprintf("README.md: the verdict row %s has %d cells, want 5", r[0], len(r)))
			continue
		}
		want, ok := v[r[0]]
		if !ok {
			p = append(p, fmt.Sprintf("README.md: verdict row %s is not a spike assumption", r[0]))
			continue
		}
		if r[4] != want.status {
			p = append(p, fmt.Sprintf("README.md: the %s verdict is %s, the readbacks give %s", r[0], r[4], want))
		}
	}
	for _, a := range spikeAssumptions {
		if seen[a] != 1 {
			p = append(p, fmt.Sprintf("README.md: %d verdict rows for %s, want 1", seen[a], a))
		}
	}
	return p
}

// spikeGateProblems reads each gate row's recomputed verdicts. It also
// returns the log lines for an A-46 that is owed.
func spikeGateProblems(d *spikeData, v map[string]spikeVerdict) (problems, logs []string) {
	for _, g := range spikeGateTable {
		for _, a := range g.assumptions {
			s := v[a]
			if s.status == "confirmed" {
				continue
			}
			if a == "A-46" && s.status == "not-exercised" && !aaExercised(d) {
				logs = append(logs, "A-46 is owed: WI 6.2 must exercise it on a host with AppArmor, or record it owed")
				continue
			}
			problems = append(problems, fmt.Sprintf("WI %s may not start: %s is %s; the architect revises WI %s first", g.wi, a, s, g.wi))
		}
	}
	return problems, slices.Compact(logs)
}

// spikeNegControlProblems recomputes the verdicts with the negative
// control's body as confine.txt, requires each to be its expected outcome,
// and compares the README's "Negative control" table with them (TC-S13).
func spikeNegControlProblems(d *spikeData, toolchain string) []string {
	var p []string
	if len(spikeTable(d.readme, "Diagnostic")) > 0 {
		p = append(p, "README.md: the first run's Diagnostic table is present; the re-run has a Negative control table")
	}
	if d.files[spikeNegReadback] == nil {
		return append(p, spikeNegReadback+": missing readback; the negative control cannot be recomputed")
	}
	v := spikeVerdicts(d.withConfine(spikeNegReadback), toolchain)
	for _, a := range spikeNegAssumptions {
		got := v[a.id].status
		if slices.Contains(a.want, got) {
			continue
		}
		if a.id == "A-45" {
			p = append(p, fmt.Sprintf("the negative control falsifies A-45, which the fork does not touch: %s", v[a.id]))
			continue
		}
		p = append(p, fmt.Sprintf("the negative control does not bite: %s is %s with %s", a.id, got, spikeNegReadback))
	}
	seen := map[string]int{}
	for _, r := range spikeTable(d.readme, "Negative control") {
		seen[r[0]]++
		if !slices.ContainsFunc(spikeNegAssumptions, func(a spikeNegOutcome) bool { return a.id == r[0] }) {
			p = append(p, fmt.Sprintf("README.md: negative-control row %s is not a confine.txt assumption", r[0]))
			continue
		}
		if got := v[r[0]].status; r[len(r)-1] != got {
			p = append(p, fmt.Sprintf("README.md: the negative-control %s verdict is %s, %s gives %s", r[0], r[len(r)-1], spikeNegReadback, got))
		}
	}
	for _, a := range spikeNegAssumptions {
		if seen[a.id] != 1 {
			p = append(p, fmt.Sprintf("README.md: %d negative-control rows for %s, want 1", seen[a.id], a.id))
		}
	}
	return p
}

// ---- TC-S9: the scrub ----

var (
	spikeIPv4Re   = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`)
	spikeIPv6Re   = regexp.MustCompile(`[0-9A-Fa-f]*:[0-9A-Fa-f]*:[0-9A-Fa-f:]*`)
	spikeURLRe    = regexp.MustCompile(`https?://([^/\s:"'<>()\]\x60]+)`)
	spikeDomainRe = regexp.MustCompile(`(?i)\b(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+(?:com|net|org|io|dev|app|cloud|local|lan|home|internal|arpa|localdomain|corp)\b`)
	spikeHomeRe   = regexp.MustCompile(`/(?:Users|home)/[A-Za-z0-9._-]+`)
	spikeMktempRe = regexp.MustCompile(`/tmp/tmp\.[A-Za-z0-9]+`)
	spikeHex64Re  = regexp.MustCompile(`\b[0-9a-f]{64}\b`)
	// An address, not \w@\w: the image digest's nginx@sha256: is allowed.
	spikeEmailRe = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+`)
	spikeDocV4   = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24")}
	spikeDocV6   = netip.MustParsePrefix("2001:db8::/32")
)

func spikeIPAllowed(a netip.Addr) bool {
	if a.Is4() {
		if a == netip.IPv4Unspecified() {
			return true
		}
		for _, p := range spikeDocV4 {
			if p.Contains(a) {
				return true
			}
		}
		return false
	}
	return a.IsUnspecified() || a.IsLoopback() || spikeDocV6.Contains(a)
}

// spikeHostAllowed is TC-S9's list: example.com and its subdomains, the
// image registry docker.io, and github.com in a source URL. golang.org is
// the probe's import path of x/sys, not a host the spike talked to.
func spikeHostAllowed(h string) bool {
	h = strings.ToLower(h)
	if a, err := netip.ParseAddr(h); err == nil {
		return spikeIPAllowed(a)
	}
	return h == "example.com" || strings.HasSuffix(h, ".example.com") || h == "docker.io" || h == "github.com" || h == "golang.org"
}

// spikeScanText is what the hostname scan reads: for Go source, its string
// literals and comments only (a selector such as ns.net is not a host).
func spikeScanText(name string, b []byte) string {
	if !strings.HasSuffix(name, ".go") {
		return string(b)
	}
	var s scanner.Scanner
	fset := token.NewFileSet()
	s.Init(fset.AddFile(name, -1, len(b)), b, nil, scanner.ScanComments)
	var out strings.Builder
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.STRING || tok == token.COMMENT || tok == token.CHAR {
			out.WriteString(lit)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

// spikeSelfHost is the scanning machine's hostname (its first label, lower
// case) when the scrub looks for it, else "". The exemption (N-22): a
// label shorter than 6 characters cannot be told from common words in the
// readbacks and the source, a 12-hex label is a container's default
// hostname (the placeholder's form), and localhost has its own rule.
func spikeSelfHost() string {
	self, _ := os.Hostname()
	self = strings.ToLower(strings.SplitN(self, ".", 2)[0])
	if len(self) < 6 || regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(self) || self == "localhost" {
		return ""
	}
	return self
}

// spikeScrubProblems scans every file under dir (CON-1).
func spikeScrubProblems(dir string) []string {
	var p []string
	self := spikeSelfHost()
	err := filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		for i, line := range strings.Split(string(b), "\n") {
			at := fmt.Sprintf("%s:%d", rel, i+1)
			for _, m := range spikeIPv4Re.FindAllString(line, -1) {
				if a, err := netip.ParseAddr(m); err == nil && !spikeIPAllowed(a) {
					p = append(p, fmt.Sprintf("%s: IPv4 literal %s outside loopback and the documentation ranges", at, m))
				}
			}
			for _, m := range spikeIPv6Re.FindAllString(line, -1) {
				for _, c := range []string{m, strings.TrimRight(m, ":")} {
					if a, err := netip.ParseAddr(c); err == nil && a.Is6() && !spikeIPAllowed(a) {
						p = append(p, fmt.Sprintf("%s: IPv6 literal %s", at, c))
						break
					}
				}
			}
			for _, m := range spikeHomeRe.FindAllString(line, -1) {
				p = append(p, fmt.Sprintf("%s: home path %s", at, m))
			}
			for _, m := range spikeMktempRe.FindAllString(line, -1) {
				p = append(p, fmt.Sprintf("%s: unscrubbed work directory %s (it must read /srv/nginx)", at, m))
			}
			for _, m := range spikeEmailRe.FindAllString(line, -1) {
				p = append(p, fmt.Sprintf("%s: email address %s", at, m))
			}
			key, _, _ := strings.Cut(line, "=")
			for _, loc := range spikeHex64Re.FindAllStringIndex(line, -1) {
				m := line[loc[0]:loc[1]]
				switch {
				case m == spikePlaceholderID:
				case strings.HasSuffix(line[:loc[0]], "sha256:"):
				case rel == "tmpfs.txt" && slices.Contains(spikeHashKeys, key):
				default:
					p = append(p, fmt.Sprintf("%s: 64-hex string %s… in %s is not the placeholder container ID", at, m[:12], key))
				}
			}
			if strings.Contains(strings.ToLower(line), "localhost") {
				p = append(p, fmt.Sprintf("%s: hostname localhost", at))
			}
			if self != "" && strings.Contains(strings.ToLower(line), self) {
				p = append(p, fmt.Sprintf("%s: this machine's hostname %s", at, self))
			}
		}
		text := spikeScanText(rel, b)
		for _, m := range spikeURLRe.FindAllStringSubmatch(text, -1) {
			if !spikeHostAllowed(m[1]) {
				p = append(p, fmt.Sprintf("%s: URL host %s", rel, m[1]))
			}
		}
		for _, m := range spikeDomainRe.FindAllString(text, -1) {
			if !spikeHostAllowed(m) {
				p = append(p, fmt.Sprintf("%s: hostname %s", rel, m))
			}
		}
		if rel == "join.txt" {
			if h := parseSpikeFile(b).kv["container_hostname"]; h != spikePlaceholderHost {
				p = append(p, fmt.Sprintf("join.txt: container_hostname %s is not the placeholder %s", h, spikePlaceholderHost))
			}
		}
		return nil
	})
	if err != nil {
		p = append(p, err.Error())
	}
	return p
}

// spikeProblems is every check of TC-S1 to TC-S7, TC-S9 and TC-S13 on dir.
// TestDockerSpikeGateRejectsDefects calls it on defective copies.
func spikeProblems(dir, toolchain string) []string {
	d := loadSpike(dir)
	v := spikeVerdicts(d, toolchain)
	p := spikeProvenanceProblems(d)
	p = append(p, spikeExtraFileProblems(dir)...)
	in := spikeInputProblems(d)
	for _, g := range []string{"A-7", "A-9", "A-1 and A-43", "D-13"} {
		p = append(p, in[g]...)
	}
	for _, a := range spikeAssumptions {
		if s := v[a]; s.status == "invalid" {
			p = append(p, s.why...)
		}
	}
	p = append(p, spikeReadmeVerdictProblems(d, v)...)
	gates, _ := spikeGateProblems(d, v)
	p = append(p, gates...)
	p = append(p, spikeGatedRunProblems(d)...)
	p = append(p, spikeNegControlProblems(d, toolchain)...)
	p = append(p, spikeScrubProblems(dir)...)
	return p
}

// ---- TestDockerSpikeVerdicts (TC-S1 to TC-S7, TC-S13) ----

// spikeAssumptionsHold reports, for each id, a README verdict that is not
// the recomputed one and a recomputed verdict that is not confirmed (A-46
// may be not-exercised).
func spikeAssumptionsHold(t *testing.T, d *spikeData, v map[string]spikeVerdict, ids ...string) {
	t.Helper()
	readme := map[string]string{}
	for _, r := range spikeTable(d.readme, "Assumption") {
		readme[r[0]] = r[len(r)-1]
	}
	for _, id := range ids {
		got := v[id]
		if readme[id] != got.status {
			t.Errorf("README.md: the %s verdict is %q, the readbacks give %s", id, readme[id], got)
		}
		ok := got.status == "confirmed" || (id == "A-46" && got.status == "not-exercised")
		if !ok {
			t.Errorf("%s is %s", id, got)
		}
	}
}

// TestDockerSpikeVerdicts is WI 1.4's evidence (architecture, WI 1.4): it
// parses the committed readbacks under testdata/docker/spike/ and recomputes
// each verdict, one subtest per case.
func TestDockerSpikeVerdicts(t *testing.T) {
	dir := spikeDir(t)
	toolchain := spikeToolchain(t)
	d := loadSpike(dir)
	v := spikeVerdicts(d, toolchain)
	in := spikeInputProblems(d)

	// nginx-docker-runtime TC-S1: every readback exists, with a complete
	// provenance header and README row. Requirements: NFR-4, NFR-5, CON-1.
	t.Run("provenance", func(t *testing.T) {
		for _, p := range append(spikeProvenanceProblems(d), spikeExtraFileProblems(dir)...) {
			t.Error(p)
		}
	})

	// nginx-docker-runtime TC-S2: A-7, the host reads the in-container exe
	// path for the master and for an exec'd process. Requirements: FR-9,
	// ASM-3, NFR-4.
	t.Run("A-7", func(t *testing.T) {
		for _, p := range in["A-7"] {
			t.Error(p)
		}
		spikeAssumptionsHold(t, d, v, "A-7")
	})

	// nginx-docker-runtime TC-S3: A-9, ExecInspect's Pid is the host PID and
	// the pidfd kill ends the exec. Requirements: FR-6, ASM-6, NFR-4.
	t.Run("A-9", func(t *testing.T) {
		for _, p := range in["A-9"] {
			t.Error(p)
		}
		if maj, min, ok := spikeKernel(d.v("env.txt", "kernel")); ok {
			t.Logf("kernel %d.%d: close_range (5.11, F12) is %v", maj, min, maj > 5 || (maj == 5 && min >= 11))
		}
		spikeAssumptionsHold(t, d, v, "A-9")
	})

	// nginx-docker-runtime TC-S4: A-1 and A-43, 100 of 100 real-container
	// joins with every check true, the IPC and PID joins included.
	// Requirements: CON-6, FR-11, OQ-3.
	t.Run("A-1 and A-43", func(t *testing.T) {
		for _, p := range in["A-1 and A-43"] {
			t.Error(p)
		}
		spikeAssumptionsHold(t, d, v, "A-1", "A-43")
	})

	// nginx-docker-runtime TC-S5: A-3 and A-4, /proc/self is ENOENT after the
	// join, resolves only under the setup procfs, and the setup procfs is
	// detached unseen. Requirements: FR-11 (D-7, D-13).
	t.Run("A-3 and A-4", func(t *testing.T) {
		for _, p := range spikeGatedRunProblems(d) {
			t.Error(p)
		}
		spikeAssumptionsHold(t, d, v, "A-3", "A-4")
	})

	// nginx-docker-runtime TC-S6: A-27 and A-28, equal dev/ino, and the old
	// fd still reads what the tmpfs covers. Requirements: FR-11, ASM-2.
	t.Run("A-27 and A-28", func(t *testing.T) {
		spikeAssumptionsHold(t, d, v, "A-27", "A-28")
	})

	// nginx-docker-runtime TC-S7: the entry gates hold, and the README verdict
	// table is the recomputed one. Requirements: NFR-4, NFR-5 (F5, D-13).
	t.Run("gates", func(t *testing.T) {
		for _, p := range spikeReadmeVerdictProblems(d, v) {
			t.Error(p)
		}
		gates, logs := spikeGateProblems(d, v)
		for _, l := range logs {
			t.Log(l)
		}
		for _, p := range gates {
			t.Error(p)
		}
	})

	// nginx-docker-runtime TC-S13: D-13, a stand-in forked by the shipped
	// sequence is in the container's PID and IPC namespaces and cgroup, holds
	// the master's capability set under no_new_privs and the filter, sees
	// the container's masked /proc and cannot open a host block device; the
	// image's nginx -t passes; the stand-in is live and in the probe's
	// process group (A-48). Requirements: FR-11, CON-6, OQ-3 (revised).
	t.Run("D-13", func(t *testing.T) {
		for _, p := range in["D-13"] {
			t.Error(p)
		}
		spikeAssumptionsHold(t, d, v, "A-5", "A-40", "A-41", "A-44", "A-45", "A-46", "A-47", "A-48")
	})

	// nginx-docker-runtime TC-S13: the negative control. confine-pdeathsig.txt,
	// the fork with the Pdeathsig the first run falsified, is rejected by the
	// liveness rule, and the README's "Negative control" table is the
	// recomputed one. Requirements: FR-11, CON-6 (A-2; Replanning (spike,
	// WI 1.4)).
	t.Run("negative control", func(t *testing.T) {
		for _, p := range spikeNegControlProblems(d, toolchain) {
			t.Error(p)
		}
	})
}

// ---- TC-S8: the gate rejects defects ----

func spikeCopyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		to := filepath.Join(dst, rel)
		if e.IsDir() {
			return os.MkdirAll(to, 0o755)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(to, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// spikeEdit rewrites file in dir line by line; f returns the new line, or
// false to drop it.
func spikeEdit(t *testing.T, dir, file string, f func(line string) (string, bool)) {
	t.Helper()
	path := filepath.Join(dir, file)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if l, ok := f(line); ok {
			out = append(out, l)
		}
	}
	if err := os.WriteFile(path, []byte(strings.Join(out, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func spikeSet(t *testing.T, dir, file, key, value string) {
	t.Helper()
	found := false
	spikeEdit(t, dir, file, func(line string) (string, bool) {
		if strings.HasPrefix(line, key+"=") {
			found = true
			return key + "=" + value, true
		}
		return line, true
	})
	if !found {
		t.Fatalf("%s has no %s line to set", file, key)
	}
}

func spikeAppend(t *testing.T, dir, file, line string) {
	t.Helper()
	spikeEdit(t, dir, file, func(l string) (string, bool) { return l, true })
	path := filepath.Join(dir, file)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, []byte(line+"\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
}

// spikeSetReadmeVerdicts sets the verdict cell of the rows of the README
// table headed first, for the assumptions in v.
func spikeSetReadmeVerdicts(t *testing.T, dir, first string, v map[string]string) {
	t.Helper()
	in := false
	spikeEdit(t, dir, "README.md", func(line string) (string, bool) {
		tl := strings.TrimSpace(line)
		if !strings.HasPrefix(tl, "|") {
			in = false
			return line, true
		}
		cells := strings.Split(strings.Trim(tl, "|"), "|")
		c0 := strings.Trim(strings.TrimSpace(cells[0]), "`")
		if !in {
			in = c0 == first
			return line, true
		}
		if s, ok := v[c0]; ok {
			cells[len(cells)-1] = " " + s + " "
			return "|" + strings.Join(cells, "|") + "|", true
		}
		return line, true
	})
}

// spikeGreenBaseline copies the committed spike directory to a temp
// directory. It is not repaired from another readback: a committed directory
// that fails its own checks fails here at once.
func spikeGreenBaseline(t *testing.T, toolchain string) string {
	t.Helper()
	dst := t.TempDir()
	spikeCopyDir(t, spikeDir(t), dst)
	if p := spikeProblems(dst, toolchain); len(p) != 0 {
		t.Fatalf("the committed spike directory fails its checks: %s", strings.Join(p, "\n"))
	}
	return dst
}

// nginx-docker-runtime TC-S8: the recompute gate rejects defective
// readbacks (negative control). Owner WI 1.4. Requirements: NFR-4, CON-1.
func TestDockerSpikeGateRejectsDefects(t *testing.T) {
	toolchain := spikeToolchain(t)
	base := spikeGreenBaseline(t, toolchain)
	bd := loadSpike(base)
	val := func(file, key string) string { return bd.v(file, key) }
	other64 := strings.Repeat("fedcba9876543210", 4)
	bnd, _ := spikeHex(val("proc-master.txt", "cap_bnd"))
	ino, _ := strconv.ParseUint(val("devino.txt", "ctr_ino"), 10, 64)
	set := func(file, key, value string) func(*testing.T, string) {
		return func(t *testing.T, dir string) { spikeSet(t, dir, file, key, value) }
	}
	// notLive is what a stand-in that did not reach its execve must falsify.
	notLive := func(key string) (want, without []string) {
		want = []string{key, "did not reach its execve", "A-5 is falsified", "A-40 is falsified", "A-44 is falsified"}
		if aaExercised(bd) {
			return append(want, "A-46 is falsified"), nil
		}
		return want, []string{"A-46 is falsified"}
	}
	zombieWant, zombieWithout := notLive("confine.txt stand_state=Z (zombie)")
	noExeWant, noExeWithout := notLive("stand_exe=ENOENT")
	esrchWant, esrchWithout := notLive("confine.txt stand_state=ESRCH")
	noStateWant, noStateWithout := notLive("confine.txt stand_state=<missing>")
	pgrp, _ := strconv.Atoi(val("confine.txt", "probe_pgrp"))
	var othersFalsified []string
	for _, a := range spikeAssumptions {
		if a != "A-48" {
			othersFalsified = append(othersFalsified, a+" is falsified")
		}
	}
	// negBites are the assumptions the negative control must falsify.
	negBites := []string{"A-3", "A-5", "A-40", "A-41", "A-43", "A-44", "A-47"}
	if aaExercised(bd) {
		negBites = append(negBites, "A-46")
	}
	var notBitten []string
	for _, a := range negBites {
		notBitten = append(notBitten, "the negative control does not bite: "+a+" is confirmed with confine-pdeathsig.txt")
	}
	cases := []struct {
		name    string
		mutate  func(*testing.T, string)
		want    []string
		without []string
	}{
		{"readback removed", func(t *testing.T, dir string) { must(t, os.Remove(filepath.Join(dir, "devino.txt"))) }, []string{"devino.txt: missing readback", "A-27"}, nil},
		{"blank kernel header", func(t *testing.T, dir string) {
			spikeEdit(t, dir, "join.txt", func(l string) (string, bool) {
				if strings.HasPrefix(l, "# kernel:") {
					return "# kernel: ", true
				}
				return l, true
			})
		}, []string{"join.txt: header kernel is missing or empty"}, nil},
		{"README verdict changed", func(t *testing.T, dir string) {
			spikeSetReadmeVerdicts(t, dir, "Assumption", map[string]string{"A-27": "falsified"})
		}, []string{"README.md: the A-27 verdict is falsified, the readbacks give confirmed"}, nil},
		{"master exe in the overlay", set("proc-master.txt", "exe", "/var/lib/docker/overlay2/x/merged/usr/sbin/nginx"), []string{"proc-master.txt exe=/var/lib/docker/overlay2/x/merged/usr/sbin/nginx", "WI 2.3 may not start: A-7 is falsified", "WI 4.1 may not start: A-7"}, nil},
		{"exec ns_pid is the host's", set("exec-pid.txt", "ns_pid", val("proc-master.txt", "host_ns_pid")), []string{"exec-pid.txt ns_pid=" + val("proc-master.txt", "host_ns_pid"), "WI 2.3 may not start: A-9 is falsified"}, nil},
		{"exec exit code 0", set("exec-pid.txt", "after_exit_code", "0"), []string{"exec-pid.txt after_exit_code=0", "WI 4.1 may not start: A-9 is falsified"}, nil},
		{"exec_path not canonical", func(t *testing.T, dir string) {
			spikeSet(t, dir, "exec-pid.txt", "exec_path", "/bin/sleep")
			spikeSet(t, dir, "exec-pid.txt", "exe", "/usr/bin/sleep")
		}, []string{"exec_path is not canonical: use readlink -f (review F30)"}, []string{"A-7 is falsified"}},
		{"a join failed", func(t *testing.T, dir string) {
			spikeSet(t, dir, "join.txt", "ok", "99")
			spikeAppend(t, dir, "join.txt", "error=setns-mnt EINVAL")
		}, []string{"join.txt ok=99", "join.txt error=setns-mnt EINVAL", "WI 5.1 may not start: A-1 is falsified"}, nil},
		{"host answers on the marker port", set("join.txt", "host_http", "answered"), []string{"join.txt host_http=answered: the network check is vacuous", "WI 5.1 may not start: A-1"}, nil},
		{"ipc join missed", set("join.txt", "ipcns_ok", "99"), []string{"join.txt ipcns_ok=99", "WI 5.1 may not start: A-43 is falsified"}, nil},
		{"pid join missed", set("join.txt", "pidns_ok", "0"), []string{"join.txt pidns_ok=0", "WI 5.2 may not start: A-43"}, nil},
		{"/proc/self resolves after the join", set("confine.txt", "pre_readlink_self", "ok"), []string{"confine.txt pre_readlink_self=ok", "WI 5.1 may not start: A-3 is falsified"}, nil},
		{"setup procfs not detached", set("confine.txt", "setup_detach", "EBUSY"), []string{"confine.txt setup_detach=EBUSY", "WI 5.2 may not start: A-4 is falsified"}, nil},
		{"D-12 posture: stand-in in the host PID namespace", set("confine.txt", "stand_ns_pid", val("proc-master.txt", "host_ns_pid")), []string{"confine.txt stand_ns_pid=" + val("proc-master.txt", "host_ns_pid"), "WI 5.2 may not start: A-43"}, nil},
		{"stand-in in another IPC namespace", set("confine.txt", "stand_ns_ipc", "ipc:[1]"), []string{"confine.txt stand_ns_ipc=ipc:[1]", "WI 5.1 may not start: A-43"}, nil},
		{"/proc lists a host process", set("confine.txt", "stand_proc_pids", val("confine.txt", "stand_proc_pids")+",99999"), []string{"the shadow's /proc lists a process outside the container", "WI 5.2 may not start: A-40 is falsified"}, nil},
		{"read-only mask lost", set("confine.txt", "stand_core_pattern_wronly", "ok"), []string{"confine.txt stand_core_pattern_wronly=ok", "A-40 is falsified"}, nil},
		{"no private mount copy", set("confine.txt", "stand_ns_mnt", val("proc-master.txt", "ns_mnt")), []string{"confine.txt stand_ns_mnt=" + val("proc-master.txt", "ns_mnt"), "A-40 is falsified"}, nil},
		{"stand-in in a host cgroup", set("confine.txt", "stand_cgroup", "0::/init.scope"), []string{"confine.txt stand_cgroup=0::/init.scope", "WI 5.2 may not start: A-45 is falsified"}, nil},
		{"cgroup lines not matched", set("confine.txt", "cgroup_match", "false"), []string{"confine.txt cgroup_match=false", "A-45 is falsified"}, nil},
		{"device rules not applied", set("confine.txt", "blk_open_inside", "ok"), []string{"confine.txt blk_open_inside=ok", "A-45 is falsified"}, nil},
		{"device check vacuous", set("confine.txt", "blk_open_outside", "EPERM"), []string{"the device check is vacuous", "A-45 is falsified"}, nil},
		{"CAP_SYS_ADMIN in the bounding set", set("confine.txt", "stand_cap_bnd", fmt.Sprintf("%016x", bnd|1<<21)), []string{"confine.txt stand_cap_bnd=", "WI 5.2 may not start: A-5 is falsified"}, nil},
		{"ambient capability", set("confine.txt", "stand_cap_amb", "0000000000000001"), []string{"confine.txt stand_cap_amb=0000000000000001", "A-5 is falsified"}, nil},
		{"no no_new_privs", set("confine.txt", "stand_nnp", "0"), []string{"confine.txt stand_nnp=0", "A-5 is falsified"}, nil},
		{"no filter", set("confine.txt", "stand_seccomp", "0"), []string{"confine.txt stand_seccomp=0", "WI 5.2 may not start: A-47 is falsified"}, nil},
		{"keyctl allowed", set("confine.txt", "f_keyctl", "ok"), []string{"confine.txt f_keyctl=ok", "A-47 is falsified"}, nil},
		{"clone3 EPERM", set("confine.txt", "f_clone3", "EPERM"), []string{"confine.txt f_clone3=EPERM", "A-47 is falsified"}, nil},
		{"personality allowed", set("confine.txt", "f_personality", "ok"), []string{"confine.txt f_personality=ok", "A-47 is falsified"}, nil},
		{"no stand_pid", func(t *testing.T, dir string) {
			spikeEdit(t, dir, "confine.txt", func(l string) (string, bool) { return l, !strings.HasPrefix(l, "stand_pid=") })
		}, []string{"confine.txt stand_pid=<missing>", "WI 5.2 may not start: A-44 is falsified"}, nil},
		{"another toolchain", set("confine.txt", "go_version", "go1.21.0"), []string{"confine.txt go_version=go1.21.0", "A-44 is falsified"}, nil},
		{"stand-in unconfined under AppArmor", func(t *testing.T, dir string) {
			spikeSet(t, dir, "confine.txt", "stand_apparmor", "unconfined")
			spikeSet(t, dir, "env.txt", "apparmor", "Y")
			spikeSet(t, dir, "proc-master.txt", "apparmor_profile", "docker-default")
		}, []string{"confine.txt stand_apparmor=unconfined", "WI 5.2 may not start: A-46 is falsified"}, nil},
		{"A-46 not-exercised under AppArmor", func(t *testing.T, dir string) {
			spikeSet(t, dir, "env.txt", "apparmor", "Y")
			spikeSet(t, dir, "proc-master.txt", "apparmor_profile", "docker-default")
			spikeSetReadmeVerdicts(t, dir, "Assumption", map[string]string{"A-46": "not-exercised"})
		}, []string{"README.md: the A-46 verdict is not-exercised"}, nil},
		{"nginx -t failed", set("confine.txt", "nginx_t_exit", "1"), []string{"confine.txt nginx_t_exit=1", "A-3 is falsified", "A-41 is falsified", "A-47 is falsified"}, nil},
		{"SELinux label", set("proc-master.txt", "process_label", "system_u:system_r:svirt_lxc_net_t:s0:c1,c2"), []string{"the spike host labels containers: the docker shadow test refuses them (A-49)"}, nil},
		{"dev/ino differ", set("devino.txt", "ctr_ino", strconv.FormatUint(ino+1, 10)), []string{"devino.txt ctr_ino=" + strconv.FormatUint(ino+1, 10), "WI 5.2 may not start: A-27 is falsified"}, nil},
		{"no entries through the old fd", set("tmpfs.txt", "entries", ""), []string{"tmpfs.txt entries=,", "WI 5.2 may not start: A-28 is falsified"}, nil},
		{"container mountinfo changed", set("tmpfs.txt", "ctr_mountinfo_after", strings.Repeat("ab", 32)), []string{"tmpfs.txt ctr_mountinfo_after=", "A-4 is falsified", "A-28 is falsified"}, nil},
		{"D-12 procfs.txt present", func(t *testing.T, dir string) {
			must(t, os.WriteFile(filepath.Join(dir, "procfs.txt"), []byte("proc=1\n"), 0o644))
		}, []string{"procfs.txt: D-12's readback is present"}, nil},
		{"container ID in env.txt", func(t *testing.T, dir string) { spikeAppend(t, dir, "env.txt", "container_id="+other64) }, []string{"env.txt:", "64-hex string fedcba987654… in container_id is not the placeholder"}, nil},
		{"container ID in stand_cgroup", set("confine.txt", "stand_cgroup", "0::/docker/"+other64), []string{"confine.txt:", "in stand_cgroup is not the placeholder", "A-45 is falsified"}, nil},

		// Added at the replanning (Replanning (spike, WI 1.4)): the liveness
		// rule, A-48, and the gated run.
		{"stand-in is a zombie", set("confine.txt", "stand_state", "Z (zombie)"), zombieWant, zombieWithout},
		{"stand-in has no exe", set("confine.txt", "stand_exe", "ENOENT"), noExeWant, noExeWithout},
		{"stand-in gone when read", set("confine.txt", "stand_state", "ESRCH"), esrchWant, esrchWithout},
		{"no stand_state", func(t *testing.T, dir string) {
			spikeEdit(t, dir, "confine.txt", func(l string) (string, bool) { return l, !strings.HasPrefix(l, "stand_state=") })
		}, noStateWant, noStateWithout},
		{"stand-in in another process group", set("confine.txt", "stand_pgrp", strconv.Itoa(pgrp+1)), []string{"confine.txt stand_pgrp=" + strconv.Itoa(pgrp+1), "WI 5.2 may not start: A-48 is falsified"}, othersFalsified},
		{"probe_pgrp not positive", set("confine.txt", "probe_pgrp", "0"), []string{"confine.txt probe_pgrp=0", "A-48 is falsified"}, nil},
		{"neg key in confine.txt", func(t *testing.T, dir string) { spikeAppend(t, dir, "confine.txt", "neg=pdeathsig") }, []string{"confine.txt is not the gated run: neg=pdeathsig"}, nil},
		{"diag key in confine.txt", func(t *testing.T, dir string) { spikeAppend(t, dir, "confine.txt", "diag=no-pdeathsig") }, []string{"confine.txt is not the gated run: diag=no-pdeathsig"}, nil},
		{"confine.txt command with --neg-pdeathsig", func(t *testing.T, dir string) {
			spikeEdit(t, dir, "confine.txt", func(l string) (string, bool) {
				if strings.HasPrefix(l, "# command:") {
					return l + " --neg-pdeathsig", true
				}
				return l, true
			})
		}, []string{"confine.txt is not the gated run: --neg-pdeathsig after --sleep <path>"}, nil},

		// The negative control (TC-S13).
		{"negative control removed", func(t *testing.T, dir string) { must(t, os.Remove(filepath.Join(dir, spikeNegReadback))) }, []string{"confine-pdeathsig.txt: missing readback"}, nil},
		{"negative control not marked", set(spikeNegReadback, "neg", "none"), []string{"confine-pdeathsig.txt: the first body line is neg=none, want neg=pdeathsig (key neg)"}, nil},
		{"negative control does not bite", func(t *testing.T, dir string) {
			var header, body []string
			spikeEdit(t, dir, spikeNegReadback, func(l string) (string, bool) {
				if strings.HasPrefix(l, "#") {
					header = append(header, l)
				}
				return l, true
			})
			spikeEdit(t, dir, "confine.txt", func(l string) (string, bool) {
				if !strings.HasPrefix(l, "#") {
					body = append(body, l)
				}
				return l, true
			})
			all := append(append(header, "neg=pdeathsig"), body...)
			must(t, os.WriteFile(filepath.Join(dir, spikeNegReadback), []byte(strings.Join(all, "\n")+"\n"), 0o644))
		}, notBitten, nil},
		{"README negative-control verdict changed", func(t *testing.T, dir string) {
			spikeSetReadmeVerdicts(t, dir, "Negative control", map[string]string{"A-44": "confirmed"})
		}, []string{"README.md: the negative-control A-44 verdict is confirmed, confine-pdeathsig.txt gives falsified"}, nil},
		{"README Diagnostic table", func(t *testing.T, dir string) {
			spikeEdit(t, dir, "README.md", func(l string) (string, bool) {
				if strings.HasPrefix(strings.TrimSpace(l), "| Negative control |") {
					return strings.Replace(l, "| Negative control |", "| Diagnostic |", 1), true
				}
				return l, true
			})
		}, []string{"README.md: the first run's Diagnostic table is present; the re-run has a Negative control table"}, nil},
		{"first run's diagnostic present", func(t *testing.T, dir string) {
			b, err := os.ReadFile(filepath.Join(dir, spikeNegReadback))
			must(t, err)
			must(t, os.WriteFile(filepath.Join(dir, "confine-no-pdeathsig.txt"), bytes.Replace(b, []byte("\nneg=pdeathsig\n"), []byte("\ndiag=no-pdeathsig\n"), 1), 0o644))
		}, []string{"confine-no-pdeathsig.txt: the first run's diagnostic is present; the re-run's confine.txt is that sequence"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			spikeCopyDir(t, base, dir)
			tc.mutate(t, dir)
			all := strings.Join(spikeProblems(dir, toolchain), "\n")
			if all == "" {
				t.Fatal("the defect is not reported")
			}
			for _, w := range tc.want {
				if !strings.Contains(all, w) {
					t.Errorf("no problem names %q; got:\n%s", w, all)
				}
			}
			for _, w := range tc.without {
				if strings.Contains(all, w) {
					t.Errorf("a problem names %q; got:\n%s", w, all)
				}
			}
		})
	}
	t.Run("unmodified copy passes", func(t *testing.T) {
		if p := spikeProblems(base, toolchain); len(p) != 0 {
			t.Errorf("the baseline reports:\n%s", strings.Join(p, "\n"))
		}
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// nginx-docker-runtime TC-S9: the spike directory is scrubbed (CON-1).
// Owner WI 1.4. Requirements: CON-1.
func TestDockerSpikeScrub(t *testing.T) {
	for _, p := range spikeScrubProblems(spikeDir(t)) {
		t.Error(p)
	}
	// Negative control: each planted leak is reported.
	leaks := []string{
		"ip=10.1.2.3", "ip6=fd00::1", "host=nas.lan", "url=https://files.internal/x", "path=/home/devuser/x",
		"path=/Users/devuser/x", "id=" + strings.Repeat("fedcba9876543210", 4), "mail=user@example.com",
		"work=/tmp/tmp.AbC123", "host=localhost",
	}
	if self := spikeSelfHost(); self != "" {
		leaks = append(leaks, "host="+self)
	} else {
		t.Log("this machine's hostname is exempt from the scrub (shorter than 6 characters or a 12-hex container default, N-22): its plant is skipped")
	}
	for _, leak := range leaks {
		dir := t.TempDir()
		must(t, os.WriteFile(filepath.Join(dir, "env.txt"), []byte(leak+"\n"), 0o644))
		if len(spikeScrubProblems(dir)) == 0 {
			t.Errorf("the planted %q is not reported", leak)
		}
	}
	// Allowed control: nothing is reported.
	dir := t.TempDir()
	hash := strings.Repeat("ab", 32)
	must(t, os.WriteFile(filepath.Join(dir, "env.txt"), []byte("image_digest=nginx@sha256:"+hash+"\nhost=127.0.0.1 ::1 0.0.0.0 192.0.2.7 2001:db8::5\nid="+spikePlaceholderID+"\n"), 0o644))
	var tmpfs strings.Builder
	for _, k := range spikeHashKeys {
		tmpfs.WriteString(k + "=" + hash + "\n")
	}
	must(t, os.WriteFile(filepath.Join(dir, "tmpfs.txt"), []byte(tmpfs.String()), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "probe.go"), []byte("package main\n\nimport \"golang.org/x/sys/unix\"\n\ntype nsFiles struct{ net int }\n\nfunc f(ns nsFiles) int { return ns.net + unix.CLONE_NEWNET }\n"), 0o644))
	if p := spikeScrubProblems(dir); len(p) != 0 {
		t.Errorf("allowed values are reported: %v", p)
	}
	// A hash key's 64-hex value is allowed in tmpfs.txt only.
	dir = t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "env.txt"), []byte(spikeHashKeys[0]+"="+hash+"\n"), 0o644))
	if len(spikeScrubProblems(dir)) == 0 {
		t.Errorf("a 64-hex value under %s in env.txt is not reported", spikeHashKeys[0])
	}
}

// spikeForbidden is test/buildsys/posix_sh_test.go's forbidden-construct
// scan (TC-32).
var spikeForbidden = map[string]*regexp.Regexp{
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

// nginx-docker-runtime TC-S10: spike.sh is POSIX sh, plans by default,
// takes --host-kind, and refuses a rootless or remapped Engine or an unknown
// host kind with nothing started. Owner WI 1.4. Requirements: CON-7, CON-1,
// NFR-4.
func TestDockerSpikeScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("spike.sh needs a POSIX sh")
	}
	script := filepath.Join(spikeDir(t), "spike.sh")
	b, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), "#!/bin/sh\n") {
		t.Error("spike.sh: first line is not #!/bin/sh")
	}
	if !strings.Contains(string(b), "SPDX-License-Identifier: Apache-2.0") {
		t.Error("spike.sh: no SPDX header")
	}
	for _, parser := range [][]string{{"sh", "-n"}, {"dash", "-n"}, {"busybox", "sh", "-n"}} {
		if _, err := exec.LookPath(parser[0]); err != nil {
			t.Logf("%s not on PATH: its parse is skipped", parser[0])
			continue
		}
		if out, err := exec.Command(parser[0], append(parser[1:], script)...).CombinedOutput(); err != nil {
			t.Errorf("%s rejects spike.sh: %v\n%s", strings.Join(parser, " "), err, out)
		}
	}
	if _, err := exec.LookPath("shellcheck"); err == nil {
		if out, err := exec.Command("shellcheck", "-s", "sh", script).CombinedOutput(); err != nil {
			t.Errorf("shellcheck -s sh spike.sh: %v\n%s", err, out)
		}
	} else {
		t.Log("shellcheck not on PATH: its lint is skipped")
	}
	for i, line := range strings.Split(string(b), "\n") {
		code := line
		if j := strings.Index(code, "#"); j >= 0 && (j == 0 || code[j-1] == ' ' || code[j-1] == '\t') {
			code = code[:j]
		}
		for name, re := range spikeForbidden {
			if re.MatchString(code) {
				t.Errorf("spike.sh:%d uses %s (not POSIX sh): %s", i+1, name, line)
			}
		}
	}

	stub := t.TempDir()
	log := filepath.Join(stub, "docker.log")
	must(t, os.WriteFile(filepath.Join(stub, "docker"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >>\"$STUB_LOG\"\ncase $1 in\ninfo) printf '[%s]\\n' \"$STUB_SECOPTS\" ;;\nesac\n"), 0o755))
	run := func(t *testing.T, secopts string, args ...string) (int, string, []string) {
		t.Helper()
		_ = os.Remove(log)
		cmd := exec.Command("sh", append([]string{script}, args...)...)
		cmd.Env = append(os.Environ(), "PATH="+stub+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB_LOG="+log, "STUB_SECOPTS="+secopts)
		out, err := cmd.CombinedOutput()
		code := 0
		if err != nil {
			ee, ok := err.(*exec.ExitError)
			if !ok {
				t.Fatal(err)
			}
			code = ee.ExitCode()
		}
		calls, _ := os.ReadFile(log)
		return code, string(out), strings.Fields(strings.Join(spikeFirstWords(string(calls)), " "))
	}
	noReadback := func(t *testing.T, out string) {
		t.Helper()
		ents, err := os.ReadDir(out)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if len(ents) != 0 {
			t.Errorf("--out holds %d entries, want none", len(ents))
		}
	}

	noStart := func(t *testing.T, calls []string) {
		t.Helper()
		for _, c := range calls {
			if slices.Contains([]string{"run", "create", "cp", "exec", "rm"}, c) {
				t.Errorf("docker %s was called", c)
			}
		}
	}

	for _, tc := range []struct {
		name string
		args []string
		kind string
	}{
		{"plan", nil, "real-host"},
		{"plan harness-nested", []string{"--host-kind", "harness-nested"}, "harness-nested"},
		{"plan real-host", []string{"--host-kind", "real-host"}, "real-host"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out")
			code, text, calls := run(t, "name=seccomp,profile=builtin", append([]string{"--out", out}, tc.args...)...)
			if code != 0 || !strings.Contains(text, "plan only") {
				t.Errorf("exit %d, want 0 and the plan:\n%s", code, text)
			}
			if !strings.Contains(text, "Host kind: "+tc.kind+".") {
				t.Errorf("the plan does not name the host kind %s:\n%s", tc.kind, text)
			}
			noStart(t, calls)
			noReadback(t, out)
		})
	}
	for _, tc := range []struct{ opt, word string }{{"name=seccomp,profile=builtin name=rootless", "rootless"}, {"name=seccomp,profile=builtin name=userns", "userns-remap"}} {
		t.Run(tc.word, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out")
			code, text, calls := run(t, tc.opt, "--yes", "--out", out)
			if code != 2 || !strings.Contains(text, tc.word) {
				t.Errorf("exit %d, want 2 and a message naming %s:\n%s", code, tc.word, text)
			}
			for _, c := range calls {
				if c == "run" || c == "create" {
					t.Errorf("docker %s was called", c)
				}
			}
			noReadback(t, out)
		})
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"host-kind laptop", []string{"--host-kind", "laptop"}},
		{"host-kind without a value", []string{"--host-kind"}},
		{"host-kind empty", []string{"--host-kind", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out")
			code, text, calls := run(t, "name=seccomp,profile=builtin", append([]string{"--yes", "--out", out}, tc.args...)...)
			if code != 2 || !strings.Contains(text, "--host-kind real-host|harness-nested") {
				t.Errorf("exit %d, want 2 and the usage naming --host-kind real-host|harness-nested:\n%s", code, text)
			}
			noStart(t, calls)
			noReadback(t, out)
		})
	}

	t.Run("static", func(t *testing.T) {
		text := string(b)
		var images []string
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "IMAGE=") {
				images = append(images, line)
			}
		}
		if !slices.Equal(images, []string{"IMAGE=nginx:1.30.8"}) {
			t.Errorf("spike.sh's IMAGE= lines are %q, want exactly IMAGE=nginx:1.30.8", images)
		}
		if !regexp.MustCompile(`printf '# host-kind: %s\\n`).MatchString(text) || !strings.Contains(text, `"$kind"`) {
			t.Error("spike.sh's provenance header does not print host-kind from the flag's value")
		}
		for _, want := range []string{"--neg-pdeathsig", "confine-pdeathsig.txt"} {
			if !strings.Contains(text, want) {
				t.Errorf("spike.sh does not contain %s", want)
			}
		}
		for _, gone := range []string{"--diag-no-pdeathsig", "confine-no-pdeathsig"} {
			if strings.Contains(text, gone) {
				t.Errorf("spike.sh still contains the first run's %s", gone)
			}
		}
	})

	// nginx-docker-runtime TC-S12 step 2: run.sh spike runs spike.sh as
	// harness-nested into /harness/out/spike.
	t.Run("run.sh spike", func(t *testing.T) {
		rb, err := os.ReadFile(filepath.Join(spikeModuleRoot(t), "test", "harness", "run.sh"))
		if err != nil {
			t.Fatal(err)
		}
		var cmds []string
		for _, line := range strings.Split(string(rb), "\n") {
			if strings.Contains(line, "spike.sh") && strings.Contains(line, "docker exec") && !strings.Contains(line, "chown") {
				cmds = append(cmds, line)
			}
		}
		if len(cmds) != 1 {
			t.Fatalf("run.sh has %d docker exec lines running spike.sh, want 1: %q", len(cmds), cmds)
		}
		for _, want := range []string{"--yes", "--host-kind harness-nested", "--out /harness/out/spike"} {
			if !strings.Contains(cmds[0], want) {
				t.Errorf("run.sh's spike command lacks %s: %s", want, cmds[0])
			}
		}
	})
}

func spikeFirstWords(log string) []string {
	var w []string
	for _, l := range strings.Split(log, "\n") {
		if f := strings.Fields(l); len(f) > 0 {
			w = append(w, f[0])
		}
	}
	return w
}

// spikeProbeSubcommands reads the case strings of main's switch over
// os.Args[1].
func spikeProbeSubcommands(f *ast.File) []string {
	var cmds []string
	ast.Inspect(f, func(n ast.Node) bool {
		sw, ok := n.(*ast.SwitchStmt)
		if !ok {
			return true
		}
		ix, ok := sw.Tag.(*ast.IndexExpr)
		if !ok {
			return true
		}
		sel, ok := ix.X.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Args" {
			return true
		}
		for _, s := range sw.Body.List {
			for _, e := range s.(*ast.CaseClause).List {
				if lit, ok := e.(*ast.BasicLit); ok {
					v, _ := strconv.Unquote(lit.Value)
					cmds = append(cmds, v)
				}
			}
		}
		return false
	})
	slices.Sort(cmds)
	return cmds
}

// nginx-docker-runtime TC-S11: the probe builds as a static Linux binary,
// and go build and go vet skip it. Owner WI 1.4. Requirements: CON-7, NFR-4.
func TestDockerSpikeProbeBuilds(t *testing.T) {
	if testing.Short() {
		t.Skip("-short: the probe's cross-builds are skipped")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	root := spikeModuleRoot(t)
	src := filepath.Join(spikeDir(t), "probe", "main.go")
	for _, arch := range []string{"amd64", "arm64"} {
		bin := filepath.Join(t.TempDir(), "probe-"+arch)
		cmd := exec.Command("go", "build", "-trimpath", "-o", bin, "./internal/providers/nginx/testdata/docker/spike/probe")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("GOARCH=%s go build: %v\n%s", arch, err, out)
			continue
		}
		f, err := elf.Open(bin)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range f.Progs {
			if p.Type == elf.PT_INTERP {
				t.Errorf("GOARCH=%s: the probe has a PT_INTERP header", arch)
			}
		}
		if libs, _ := f.DynString(elf.DT_NEEDED); len(libs) != 0 {
			t.Errorf("GOARCH=%s: the probe needs %v", arch, libs)
		}
		must(t, f.Close())
	}
	cmd := exec.Command("go", "list", "./...")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list ./...: %v", err)
	}
	for _, pkg := range strings.Fields(string(out)) {
		if strings.Contains(pkg, "/testdata/") || strings.HasSuffix(pkg, "/testdata") {
			t.Errorf("go list ./... lists %s", pkg)
		}
	}
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte("SPDX-License-Identifier: Apache-2.0")) {
		t.Error("probe/main.go has no SPDX header")
	}
	f, err := parser.ParseFile(token.NewFileSet(), src, b, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"confine", "devino", "hostdial", "join", "pidfd-kill", "tmpfs"}
	if got := spikeProbeSubcommands(f); !slices.Equal(got, want) {
		t.Errorf("the probe's subcommands are %v, want exactly %v", got, want)
	}
	if !bytes.Contains(b, []byte("probe confine --pid P --apparmor PROFILE --sleep PATH [--neg-pdeathsig]")) {
		t.Error("the probe's usage comment does not name confine's [--neg-pdeathsig]")
	}
	for _, p := range spikeProbeForkProblems(b) {
		t.Error(p)
	}
	// Negative controls: the falsified attribute on the default fork, and a
	// negative-control fork reachable outside the flag's branch.
	onDefault := strings.Replace(string(b), "\t\tFiles: []uintptr{0, 1, 2},\n\t})\n}\n\n// forkNegPdeathsig", "\t\tFiles: []uintptr{0, 1, 2},\n\t\tSys:   &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL},\n\t})\n}\n\n// forkNegPdeathsig", 1)
	if onDefault == string(b) {
		t.Fatal("the planted Pdeathsig on runNginxChild did not apply")
	}
	if p := strings.Join(spikeProbeForkProblems([]byte(onDefault)), "\n"); !strings.Contains(p, "runNginxChild") {
		t.Errorf("a Pdeathsig on the default fork is not reported: %s", p)
	}
	unguarded := string(b) + "\nfunc plantedFork() { _, _ = forkNegPdeathsig(\"/x\", nil) }\n"
	if p := strings.Join(spikeProbeForkProblems([]byte(unguarded)), "\n"); !strings.Contains(p, "outside the --neg-pdeathsig branch") {
		t.Errorf("an unguarded use of the negative-control fork is not reported: %s", p)
	}
}

// spikeProbeForkProblems checks confine's flags and the probe's forks
// (TC-S11): the flags are exactly pid, apparmor, sleep and neg-pdeathsig;
// the default fork, runNginxChild, has no Sys; exactly one function, named
// for the negative control, has a ForkExec with Sys, and that Sys is
// &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}; and it is used only in
// the branch on the flag's variable that writes neg=pdeathsig.
func spikeProbeForkProblems(src []byte) []string {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", src, 0)
	if err != nil {
		return []string{err.Error()}
	}
	var p []string
	expr := func(e ast.Node) string {
		var buf bytes.Buffer
		if err := printer.Fprint(&buf, fset, e); err != nil {
			return err.Error()
		}
		return buf.String()
	}
	funcs := map[string]*ast.FuncDecl{}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
			funcs[fd.Name.Name] = fd
		}
	}

	// confine's flags, and the variable of neg-pdeathsig.
	negVar := ""
	if cc := funcs["cmdConfine"]; cc == nil {
		p = append(p, "main.go has no cmdConfine")
	} else {
		var flags []string
		ast.Inspect(cc, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok || len(as.Rhs) != 1 {
				return true
			}
			call, ok := as.Rhs[0].(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "String" && sel.Sel.Name != "Int" && sel.Sel.Name != "Bool") {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "fs" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok {
				return true
			}
			name, _ := strconv.Unquote(lit.Value)
			flags = append(flags, name)
			if id, ok := as.Lhs[0].(*ast.Ident); ok && name == "neg-pdeathsig" {
				negVar = id.Name
			}
			return true
		})
		slices.Sort(flags)
		if want := []string{"apparmor", "neg-pdeathsig", "pid", "sleep"}; !slices.Equal(flags, want) {
			p = append(p, fmt.Sprintf("confine's flags are %v, want exactly %v", flags, want))
		}
	}

	// The ForkExec calls, by enclosing function, and whether each sets Sys.
	var withSys []string
	sysOf := map[string]string{}
	forks := map[string]bool{}
	for name, fd := range funcs {
		for _, call := range spikeCalls(fd, "ForkExec") {
			forks[name] = true
			if len(call.Args) != 3 {
				continue
			}
			u, ok := call.Args[2].(*ast.UnaryExpr)
			if !ok {
				continue
			}
			cl, ok := u.X.(*ast.CompositeLit)
			if !ok {
				continue
			}
			for _, e := range cl.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Sys" {
						withSys = append(withSys, name)
						sysOf[name] = expr(kv.Value)
					}
				}
			}
		}
	}
	slices.Sort(withSys)
	if !forks["runNginxChild"] {
		p = append(p, "main.go has no runNginxChild with a ForkExec call")
	}
	if slices.Contains(withSys, "runNginxChild") {
		p = append(p, fmt.Sprintf("runNginxChild's ForkExec sets Sys %s: the default fork must have no Sys, so no Pdeathsig (A-2)", sysOf["runNginxChild"]))
	}
	if len(withSys) != 1 {
		return append(p, fmt.Sprintf("the functions whose ForkExec sets Sys are %v, want exactly one, the negative control's", withSys))
	}
	neg := withSys[0]
	if !strings.Contains(neg, "Neg") && !strings.Contains(neg, "neg") {
		p = append(p, fmt.Sprintf("%s sets Sys on its ForkExec but is not named for the negative control", neg))
	}
	if want := "&syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}"; sysOf[neg] != want {
		p = append(p, fmt.Sprintf("%s's Sys is %s, want %s", neg, sysOf[neg], want))
	}

	// Every use of the negative-control fork is in the if on the flag's
	// variable whose branch writes neg=pdeathsig.
	if negVar == "" {
		return append(p, "confine has no neg-pdeathsig flag variable")
	}
	uses := 0
	var stack []ast.Node
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		id, ok := n.(*ast.Ident)
		if !ok || id.Name != neg || id == funcs[neg].Name {
			return true
		}
		uses++
		guarded := false
		for i := len(stack) - 1; i >= 0; i-- {
			is, ok := stack[i].(*ast.IfStmt)
			if !ok || expr(is.Cond) != "*"+negVar {
				continue
			}
			for _, c := range spikeCalls(is.Body, "add") {
				if len(c.Args) == 2 && expr(c.Args[0]) == `"neg"` && expr(c.Args[1]) == `"pdeathsig"` {
					guarded = true
				}
			}
		}
		if !guarded {
			p = append(p, fmt.Sprintf("main.go:%d: %s is used outside the --neg-pdeathsig branch that writes neg=pdeathsig", fset.Position(id.Pos()).Line, neg))
		}
		return true
	})
	if uses == 0 {
		p = append(p, fmt.Sprintf("%s is never used", neg))
	}
	return p
}

// ---- TC-124: the probe's dial and goroutine rules ----

func spikeEnclosing(f *ast.File, pos token.Pos) ast.Node {
	var inner ast.Node
	ast.Inspect(f, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.FuncDecl, *ast.FuncLit:
			if n.Pos() <= pos && pos < n.End() {
				inner = n
			}
		}
		return true
	})
	return inner
}

func spikeCalls(n ast.Node, name string) []*ast.CallExpr {
	var calls []*ast.CallExpr
	ast.Inspect(n, func(x ast.Node) bool {
		c, ok := x.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fn := c.Fun.(type) {
		case *ast.SelectorExpr:
			if fn.Sel.Name == name {
				calls = append(calls, c)
			}
		case *ast.Ident:
			if fn.Name == name {
				calls = append(calls, c)
			}
		}
		return true
	})
	return calls
}

// spikeStopLoop reports whether every condition-less for loop directly in
// body selects on a receive from stop.
func spikeStopLoop(body *ast.BlockStmt) bool {
	ok := true
	ast.Inspect(body, func(n ast.Node) bool {
		if _, lit := n.(*ast.FuncLit); lit && n != ast.Node(body) {
			return false
		}
		fs, isFor := n.(*ast.ForStmt)
		if !isFor || fs.Cond != nil {
			return true
		}
		found := false
		for _, s := range fs.Body.List {
			sel, isSel := s.(*ast.SelectStmt)
			if !isSel {
				continue
			}
			for _, cc := range sel.Body.List {
				comm := cc.(*ast.CommClause).Comm
				var x ast.Expr
				switch c := comm.(type) {
				case *ast.ExprStmt:
					x = c.X
				case *ast.AssignStmt:
					x = c.Rhs[0]
				}
				if u, isU := x.(*ast.UnaryExpr); isU && u.Op == token.ARROW {
					if id, isID := u.X.(*ast.Ident); isID && id.Name == "stop" {
						found = true
					}
				}
			}
		}
		if !found {
			ok = false
		}
		return true
	})
	return ok
}

// spikeProbeRuleProblems checks the probe source for TC-124's rules.
func spikeProbeRuleProblems(src []byte) []string {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", src, 0)
	if err != nil {
		return []string{err.Error()}
	}
	var p []string
	for _, im := range f.Imports {
		if im.Path.Value == `"net/http"` {
			p = append(p, "main.go imports net/http: its Transport dials on a goroutine of its own, outside the joined thread's network namespace (review F17)")
		}
	}
	funcs := map[string]*ast.FuncDecl{}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
			funcs[fd.Name.Name] = fd
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			sel, ok := x.Type.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Dialer" {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); !ok || id.Name != "net" {
				return true
			}
			timeout := false
			for _, e := range x.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Timeout" {
						if lit, ok := kv.Value.(*ast.BasicLit); !ok || lit.Value != "0" {
							timeout = true
						}
					}
				}
			}
			if !timeout {
				p = append(p, fmt.Sprintf("main.go:%d: a net.Dialer without a non-zero Timeout (rule custom-http-client-timeout)", fset.Position(x.Pos()).Line))
			}
		case *ast.CallExpr:
			sel, ok := x.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Dial" && sel.Sel.Name != "DialContext") {
				return true
			}
			if fn := spikeEnclosing(f, x.Pos()); fn == nil || len(spikeCalls(fn, "SetDeadline")) == 0 {
				p = append(p, fmt.Sprintf("main.go:%d: a Dial whose function sets no deadline on the connection", fset.Position(x.Pos()).Line))
			}
		case *ast.GoStmt:
			var body *ast.BlockStmt
			switch fn := x.Call.Fun.(type) {
			case *ast.FuncLit:
				body = fn.Body
			case *ast.Ident:
				if fd := funcs[fn.Name]; fd != nil {
					body = fd.Body
				}
			}
			if body != nil && !spikeStopLoop(body) {
				p = append(p, fmt.Sprintf("main.go:%d: a go statement starts a loop with no receive from stop (rule goroutine-exit-paths)", fset.Position(x.Pos()).Line))
			}
		}
		return true
	})
	if sl := funcs["startLoad"]; sl == nil {
		p = append(p, "main.go has no startLoad, the load section")
	} else {
		gos := 0
		ast.Inspect(sl, func(n ast.Node) bool {
			if _, ok := n.(*ast.GoStmt); ok {
				gos++
			}
			return true
		})
		if gos == 0 {
			p = append(p, "startLoad starts no goroutine")
		}
	}
	if cj := funcs["cmdJoin"]; cj == nil {
		p = append(p, "main.go has no cmdJoin")
	} else {
		first := func(name string, arg string) token.Pos {
			for _, c := range spikeCalls(cj, name) {
				if arg == "" {
					return c.Pos()
				}
				if len(c.Args) == 1 {
					if id, ok := c.Args[0].(*ast.Ident); ok && id.Name == arg {
						return c.Pos()
					}
				}
			}
			return token.NoPos
		}
		closeStop, wait, write := first("close", "stop"), first("Wait", ""), first("write", "")
		if closeStop == token.NoPos || wait == token.NoPos || write == token.NoPos || closeStop > write || wait > write || closeStop > wait {
			p = append(p, "cmdJoin does not close stop and wait for the load goroutines before it writes join.txt")
		}
	}
	return p
}

// nginx-docker-runtime TC-124: the spike probe's checks use a bounded
// on-thread dial and stoppable load goroutines. Owner WI 1.4.
// Requirements: CON-6, NFR-4 (review F17).
func TestSpikeProbeDialAndGoroutineRules(t *testing.T) {
	src, err := os.ReadFile(filepath.Join(spikeDir(t), "probe", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range spikeProbeRuleProblems(src) {
		t.Error(p)
	}
	// Negative controls.
	withHTTP := strings.Replace(string(src), "\t\"net\"\n", "\t\"net\"\n\t\"net/http\"\n", 1) + "\nfunc planted() { _, _ = http.Get(\"http://192.0.2.1/\") }\n"
	if p := spikeProbeRuleProblems([]byte(withHTTP)); !strings.Contains(strings.Join(p, "\n"), "imports net/http") {
		t.Errorf("a planted http.Get is not reported: %v", p)
	}
	withLoop := string(src) + "\nfunc plantedLoad() {\n\tgo func() {\n\t\tfor {\n\t\t\t_ = make([]byte, 1)\n\t\t}\n\t}()\n}\n"
	if p := spikeProbeRuleProblems([]byte(withLoop)); !strings.Contains(strings.Join(p, "\n"), "no receive from stop") {
		t.Errorf("a planted load loop without a stop receive is not reported: %v", p)
	}
}

// nginx-docker-runtime TC-118: The spike probe's join sequence is the one nsjoin_linux.go ships
// Owner WI 5.1. Type: unit. Requirements: CON-6, NFR-4 (F5, D-13).
func TestSpikeProbeJoinMatchesShipped(t *testing.T) {
	probe, err := os.ReadFile(filepath.Join(spikeDir(t), "probe", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	shipped, err := os.ReadFile("nsjoin_linux.go")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Unshare(CLONE_FS)", "Setns(…, CLONE_NEWNS)", "Setns(…, CLONE_NEWNET)", "Setns(…, CLONE_NEWUTS)",
		"Setns(…, CLONE_NEWIPC)", "Setns(…, CLONE_NEWPID)", "Unshare(CLONE_NEWNS)",
		`Mount("none", "/", "", MS_REC|MS_PRIVATE, "")`}
	probeCalls, probeDoc, err := joinCallSequence(probe)
	if err != nil {
		t.Fatalf("probe/main.go: %v", err)
	}
	shippedCalls, _, err := joinCallSequence(shipped)
	if err != nil {
		t.Fatalf("nsjoin_linux.go: %v", err)
	}
	for _, p := range joinSequenceProblems(want, shippedCalls) {
		t.Errorf("nsjoin_linux.go: %s", p)
	}
	for _, p := range joinSequenceProblems(shippedCalls, probeCalls) {
		t.Errorf("probe/main.go differs from nsjoin_linux.go: %s", p)
	}
	for _, calls := range [][]string{probeCalls, shippedCalls} {
		for _, c := range calls {
			if strings.Contains(c, "CLONE_NEWUSER") || strings.Contains(c, "CLONE_NEWCGROUP") {
				t.Errorf("the join has %s (CON-5, A-45)", c)
			}
		}
	}
	if !strings.Contains(strings.Join(strings.Fields(probeDoc), " "), "must stay identical to nsjoin_linux.go") {
		t.Errorf("the probe's joinContainer doc comment does not say it must stay identical to nsjoin_linux.go:\n%s",
			probeDoc)
	}

	// Planted copies of joinContainer: each is reported, naming the call.
	noPID := plantJoin(t, shipped, func(stmts []ast.Stmt) []ast.Stmt {
		return slices.DeleteFunc(stmts, func(s ast.Stmt) bool { return joinStmtCall(s) == "Setns(…, CLONE_NEWPID)" })
	})
	late := plantJoin(t, shipped, func(stmts []ast.Stmt) []ast.Stmt {
		var moved, out []ast.Stmt
		for _, s := range stmts {
			switch joinStmtCall(s) {
			case "Setns(…, CLONE_NEWIPC)", "Setns(…, CLONE_NEWPID)":
				moved = append(moved, s)
				continue
			}
			out = append(out, s)
			if joinStmtCall(s) == "Unshare(CLONE_NEWNS)" {
				out = append(out, moved...)
			}
		}
		return out
	})
	for name, c := range map[string]struct {
		src  []byte
		want []string
	}{
		"without the PID setns":                  {noPID, []string{"missing Setns(…, CLONE_NEWPID)"}},
		"IPC and PID after Unshare(CLONE_NEWNS)": {late, []string{"misplaced Setns(…, CLONE_NEWIPC)", "misplaced Setns(…, CLONE_NEWPID)"}},
	} {
		calls, _, err := joinCallSequence(c.src)
		if err != nil {
			t.Fatalf("planted copy %s: %v", name, err)
		}
		got := strings.Join(joinSequenceProblems(shippedCalls, calls), "\n")
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("planted copy %s: problems %q do not name %q", name, got, w)
			}
		}
	}
}

// joinCallSequence lists, in source order, the unix.* calls of the
// joinContainer function in src, each with its arguments: the fd argument
// of a Setns is "…", and the unix. prefix is dropped. It also returns the
// function's doc comment.
func joinCallSequence(src []byte) ([]string, string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "join.go", src, parser.ParseComments)
	if err != nil {
		return nil, "", err
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "joinContainer" || fn.Body == nil {
			continue
		}
		var calls []string
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if c := joinUnixCall(fset, n); c != "" {
				calls = append(calls, c)
			}
			return true
		})
		return calls, fn.Doc.Text(), nil
	}
	return nil, "", fmt.Errorf("no joinContainer function")
}

// joinUnixCall renders n when it is a unix.* call, or is "".
func joinUnixCall(fset *token.FileSet, n ast.Node) string {
	c, ok := n.(*ast.CallExpr)
	if !ok {
		return ""
	}
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "unix" {
		return ""
	}
	args := make([]string, len(c.Args))
	for i, a := range c.Args {
		var buf bytes.Buffer
		if err := printer.Fprint(&buf, fset, a); err != nil {
			return err.Error()
		}
		args[i] = strings.ReplaceAll(strings.ReplaceAll(buf.String(), "unix.", ""), " | ", "|")
	}
	if sel.Sel.Name == "Setns" && len(args) == 2 {
		args[0] = "…"
	}
	return sel.Sel.Name + "(" + strings.Join(args, ", ") + ")"
}

// joinStmtCall is the first unix.* call in s, rendered as joinUnixCall does.
func joinStmtCall(s ast.Stmt) string {
	var call string
	ast.Inspect(s, func(n ast.Node) bool {
		if call == "" {
			call = joinUnixCall(token.NewFileSet(), n)
		}
		return call == ""
	})
	return call
}

// joinSequenceProblems compares an ordered call list with the one wanted:
// each call missing, each call not wanted, and each call at another
// position.
func joinSequenceProblems(want, got []string) []string {
	if slices.Equal(want, got) {
		return nil
	}
	var p []string
	for _, w := range want {
		if !slices.Contains(got, w) {
			p = append(p, "missing "+w)
		}
	}
	for _, g := range got {
		if !slices.Contains(want, g) {
			p = append(p, "unexpected "+g)
		}
	}
	if len(p) == 0 {
		for i, g := range got {
			if j := slices.Index(want, g); j != i {
				p = append(p, fmt.Sprintf("misplaced %s: call %d, want call %d", g, i+1, j+1))
			}
		}
	}
	return p
}

// plantJoin is src with joinContainer's statements edited.
func plantJoin(t *testing.T, src []byte, edit func([]ast.Stmt) []ast.Stmt) []byte {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "nsjoin_linux.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "joinContainer" {
			fn.Body.List = edit(fn.Body.List)
		}
	}
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, f); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// nginx-docker-runtime TC-119: The spike probe's pidfd kill sequence is the one dockerexec_linux.go
// ships
// Owner WI 2.3. Type: unit. Requirements: ASM-6, NFR-4 (F5).
func TestSpikeProbeKillMatchesShipped(t *testing.T) {
	// Since D-15 the shipped kill is two files (N-25): dockerexec_linux.go's
	// killExec passes SIGKILL and its identity check to pidfd_linux.go's
	// pidfdSignal, which opens, checks and sends. The parse helpers are in
	// dockerexec_test.go.
	read := func(p string) []byte {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	probe := read(filepath.Join(spikeDir(t), "probe", "main.go"))
	execSrc, pidfdSrc := read("dockerexec_linux.go"), read("pidfd_linux.go")
	probeSeq, doc, err := pidfdKillSequence(probe)
	if err != nil {
		t.Fatalf("probe/main.go: %v", err)
	}
	shipped, err := shippedKillSequence(execSrc, pidfdSrc)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(shipped, killSequenceWant) {
		t.Errorf("the shipped kill is %q; want %q", shipped, killSequenceWant)
	}
	if !slices.Equal(probeSeq, shipped) {
		t.Errorf("the probe's pidfdKill is %q; the shipped kill is %q", probeSeq, shipped)
	}
	if !strings.Contains(strings.Join(strings.Fields(doc), " "), "must stay identical to dockerexec_linux.go") {
		t.Errorf("the probe's pidfdKill doc comment does not say it must stay identical to dockerexec_linux.go:\n%s",
			doc)
	}
	// Negative control: a pidfdSignal that sends before its check is caught.
	planted, err := shippedKillSequence(execSrc, plantSendFirst(t, pidfdSrc))
	if err != nil {
		t.Fatal(err)
	}
	if slices.Equal(planted, killSequenceWant) {
		t.Errorf("a pidfdSignal that sends before same parses as %q, the expected order", planted)
	}
}

// nginx-docker-runtime TC-125: The spike probe's D-13 sequences are the ones the shipped shadow
// child runs
// Owner WI 5.2. Type: unit. Requirements: CON-6, NFR-4, A-2, A-5, A-44, A-45, A-46, A-47 (D-13; the pattern of TC-118;
// Replanning (spike, WI 1.4)).
func TestSpikeProbeConfineMatchesShipped(t *testing.T) {
	read := func(p string) []byte {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	probePath := filepath.Join(spikeDir(t), "probe", "main.go")
	probeSrc := read(probePath)
	shippedSrc := map[string][]byte{
		"dockershadow_linux.go":  read("dockershadow_linux.go"),
		"shadowseccomp_linux.go": read("shadowseccomp_linux.go"),
	}
	problems := func(probe []byte, shipped map[string][]byte) []string {
		ps, err := parseConfineSrc(map[string][]byte{"probe/main.go": probe})
		if err != nil {
			return []string{err.Error()}
		}
		ss, err := parseConfineSrc(shipped)
		if err != nil {
			return []string{err.Error()}
		}
		var p []string
		for _, q := range confineExpectedProblems(ss, false) {
			p = append(p, "shipped: "+q)
		}
		for _, q := range confineExpectedProblems(ps, true) {
			p = append(p, "probe/main.go: "+q)
		}
		return append(p, confineParityProblems(ps, ss)...)
	}

	// Steps 1 to 3: the shipped files and the probe, each against the
	// expected sequences, and against each other.
	for _, p := range problems(probeSrc, shippedSrc) {
		t.Error(p)
	}
	for name, src := range map[string][]byte{"probe/main.go": probeSrc, "dockershadow_linux.go": shippedSrc["dockershadow_linux.go"],
		"shadowseccomp_linux.go": shippedSrc["shadowseccomp_linux.go"]} {
		for _, d12 := range []string{"minimalProc", "shadowCapAllow"} {
			if bytes.Contains(src, []byte(d12)) {
				t.Errorf("%s has %s: no D-12 function remains under D-13", name, d12)
			}
		}
	}
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", probeSrc, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.Join(strings.Fields(f.Doc.Text()), " ")
	for _, w := range []string{"must stay identical", "dockershadow_linux.go", "shadowseccomp_linux.go"} {
		if !strings.Contains(doc, w) {
			t.Errorf("the probe's doc comment does not say its D-13 sequences must stay identical to "+
				"dockershadow_linux.go and shadowseccomp_linux.go (no %q):\n%s", w, doc)
		}
	}

	// Step 4: planted copies, in t.TempDir(). Each is reported, naming the
	// function and the call.
	const (
		ds   = "dockershadow_linux.go"
		sc   = "shadowseccomp_linux.go"
		prb  = "probe/main.go"
		fork = "\t\tFiles: []uintptr{0, 1, 2},\n\t}"
	)
	plants := []struct {
		name, file, old, new string
		want                 []string
	}{
		{"narrowCredentials without PR_SET_NO_NEW_PRIVS", ds,
			"\tif err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {\n\t\treturn fmt.Errorf(\"no_new_privs: %w\", err)\n\t}\n",
			"", []string{"narrowCredentials", "PR_SET_NO_NEW_PRIVS"}},
		{"narrowCredentials with D-12's fixed allowlist", ds,
			"if capBnd&(1<<uint(c)) != 0 {", "if capBnd&shadowCapAllow&(1<<uint(c)) != 0 {",
			[]string{"narrowCredentials", "shadowCapAllow"}},
		{"installShadowFilter with TSYNC", sc,
			"unix.SECCOMP_SET_MODE_FILTER, 0,", "unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC,",
			[]string{"installShadowFilter", "SECCOMP_FILTER_FLAG_TSYNC"}},
		{"shadowFilter without the keyctl rule", sc, "unix.SYS_KEYCTL, ", "", []string{"shadowFilter", "SYS_KEYCTL"}},
		{"shadowFilter with clone3 given EPERM", sc,
			"bpfJump(jeq, unix.SYS_CLONE3, 0, 1), bpfStmt(ret, enosy)", "bpfJump(jeq, unix.SYS_CLONE3, 0, 1), bpfStmt(ret, eperm)",
			[]string{"shadowFilter", "SYS_CLONE3"}},
		{"dropSetupProc unmounting with flags 0", ds,
			`unix.Unmount("/proc", unix.MNT_DETACH)`, `unix.Unmount("/proc", 0)`, []string{"dropSetupProc", "Unmount"}},
		{"enterCgroups opening cgroup.procs by an absolute path", ds,
			`unix.Openat(fd, "cgroup.procs", unix.O_WRONLY|unix.O_CLOEXEC, 0)`,
			`unix.Open("/sys/fs/cgroup/cgroup.procs", unix.O_WRONLY|unix.O_CLOEXEC, 0)`, []string{"enterCgroups", "Openat"}},
		{"the ForkExec literal with Files 0 to 3", ds, "Files: []uintptr{0, 1, 2},", "Files: []uintptr{0, 1, 2, 3},",
			[]string{"runNginxChild", "Files"}},
		{"the ForkExec literal with UseCgroupFD", ds, fork,
			"\t\tFiles: []uintptr{0, 1, 2},\n\t\tSys:   &syscall.SysProcAttr{UseCgroupFD: true},\n\t}",
			[]string{"runNginxChild", "Sys", "UseCgroupFD"}},
		{"the shipped ForkExec literal with Pdeathsig", ds, fork,
			"\t\tFiles: []uintptr{0, 1, 2},\n\t\tSys:   &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL},\n\t}",
			[]string{"runNginxChild", "Sys", "Pdeathsig"}},
		{"the probe's default fork with Pdeathsig", prb, "\t\tFiles: []uintptr{0, 1, 2},\n\t})\n}\n\n// forkNegPdeathsig",
			"\t\tFiles: []uintptr{0, 1, 2},\n\t\tSys:   &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL},\n\t})\n}\n\n// forkNegPdeathsig",
			[]string{"runNginxChild", "Sys", "Pdeathsig"}},
	}
	for _, pl := range plants {
		t.Run("planted "+pl.name, func(t *testing.T) {
			probe, shipped := probeSrc, maps.Clone(shippedSrc)
			src := probe
			if pl.file != prb {
				src = shipped[pl.file]
			}
			if c := bytes.Count(src, []byte(pl.old)); c != 1 {
				t.Fatalf("%s holds %q %d times, want once: the plant would not apply", pl.file, pl.old, c)
			}
			planted := plantFile(t, pl.file, bytes.Replace(src, []byte(pl.old), []byte(pl.new), 1))
			if pl.file == prb {
				probe = planted
			} else {
				shipped[pl.file] = planted
			}
			got := strings.Join(problems(probe, shipped), "\n")
			if got == "" {
				t.Fatalf("the planted copy is not reported")
			}
			for _, w := range pl.want {
				if !strings.Contains(got, w) {
					t.Errorf("the problems do not name %q:\n%s", w, got)
				}
			}
		})
	}
	t.Run("planted probe whose negative-control fork is renamed to the default fork", func(t *testing.T) {
		swapped := bytes.Replace(probeSrc, []byte("func runNginxChild("), []byte("func forkFormerDefault("), 1)
		swapped = bytes.Replace(swapped, []byte("func forkNegPdeathsig("), []byte("func runNginxChild("), 1)
		if bytes.Equal(swapped, probeSrc) || bytes.Count(swapped, []byte("func runNginxChild(")) != 1 {
			t.Fatal("the rename did not apply")
		}
		got := strings.Join(problems(plantFile(t, prb, swapped), shippedSrc), "\n")
		for _, w := range []string{"runNginxChild", "Sys", "Pdeathsig"} {
			if !strings.Contains(got, w) {
				t.Errorf("the problems do not name %q: the exclusion of the negative control hides the falsified "+
					"attribute:\n%s", w, got)
			}
		}
	})
}

// plantFile writes src under t.TempDir() and reads it back: the planted
// copy is a file of its own, as TC-125 step 4 asks.
func plantFile(t *testing.T, name string, src []byte) []byte {
	t.Helper()
	p := filepath.Join(t.TempDir(), filepath.Base(name))
	if err := os.WriteFile(p, src, 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// confineFuncs are the functions whose unix.*, syscall.* and os.* calls the
// probe and the shipped child must make alike (TC-125 step 1). shadowFilter
// is compared by its rules (step 2), and runNginxChild by its ForkExec
// attributes.
var confineFuncs = []string{"containerCgroups", "setExecAppArmor", "setupProc", "enterCgroups", "dropSetupProc",
	"narrowCredentials", "installShadowFilter"}

// confineWant is each function's call sequence, typed from Data Flow 6
// steps 2.2 and 4 and A-47. Flag arguments are their identifiers, sorted
// and |-joined; the unix. and syscall. prefixes are dropped inside the
// arguments.
var confineWant = map[string][]string{
	"containerCgroups": {`os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))`,
		`os.OpenFile(dir, O_CLOEXEC|O_DIRECTORY|O_RDONLY, 0)`},
	"setExecAppArmor": {`unix.Open("/proc/thread-self/attr/apparmor/exec", O_CLOEXEC|O_WRONLY, 0)`,
		`unix.Open("/proc/thread-self/attr/exec", O_CLOEXEC|O_WRONLY, 0)`, `unix.Write(fd, data)`, `unix.Close(fd)`},
	"setupProc": {`unix.Statfs("/proc", &sfs)`, `unix.Stat("/proc", &st)`,
		`unix.Mount("proc", "/proc", "proc", MS_NODEV|MS_NOEXEC|MS_NOSUID, "")`},
	"enterCgroups": {`unix.Openat(fd, "cgroup.procs", O_CLOEXEC|O_WRONLY, 0)`,
		`unix.Write(p, []byte(strconv.Itoa(Getpid())))`, `unix.Getpid()`, `unix.Close(p)`, `unix.Close(fd)`,
		`os.ReadFile("/proc/self/cgroup")`},
	"dropSetupProc": {`unix.Unmount("/proc", MNT_DETACH)`, `unix.Stat("/proc", &st)`},
	"narrowCredentials": {`unix.Prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0)`,
		`unix.Prctl(PR_CAP_AMBIENT, PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0)`, `unix.Prctl(PR_CAPBSET_DROP, uintptr(c), 0, 0, 0)`,
		`unix.Capset(&hdr, &data[0])`},
	"installShadowFilter": {`unix.Syscall(SYS_SECCOMP, SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&fprog)))`},
}

// confineFilterWant is shadowFilter's rules in order (A-47): the
// architecture check, the x32 check (amd64), the denials, and the default.
var confineFilterWant = []string{
	"arch AUDIT_ARCH_X86_64|AUDIT_ARCH_AARCH64, else KILL_PROCESS",
	"nr >= 0x40000000: KILL_PROCESS",
	"SYS_KEYCTL: ERRNO(EPERM)", "SYS_ADD_KEY: ERRNO(EPERM)", "SYS_REQUEST_KEY: ERRNO(EPERM)",
	"SYS_USERFAULTFD: ERRNO(EPERM)", "SYS_PERF_EVENT_OPEN: ERRNO(EPERM)", "SYS_BPF: ERRNO(EPERM)",
	"SYS_IO_URING_SETUP: ERRNO(EPERM)", "SYS_IO_URING_ENTER: ERRNO(EPERM)", "SYS_IO_URING_REGISTER: ERRNO(EPERM)",
	"SYS_CLONE3: ERRNO(ENOSYS)",
	"SYS_CLONE if args[0]&0x7E020000: ERRNO(EPERM)",
	"SYS_UNSHARE if args[0]&0x7E020000: ERRNO(EPERM)",
	"SYS_PERSONALITY unless args[0] in 0x0,0x8,0x20000,0x20008,0xffffffff: ERRNO(EPERM)",
	"default: ALLOW",
}

// confineForkWant is runNginxChild's ForkExec attributes, field by field:
// no Sys (A-2; Replanning (spike, WI 1.4)).
var confineForkWant = map[string]string{"Dir": `"/"`, "Env": "nginxEnv()", "Files": "[]uintptr{0, 1, 2}"}

// confineSrc is a parsed set of files: the probe, or the two shipped files.
type confineSrc struct {
	fset   *token.FileSet
	funcs  map[string]*ast.FuncDecl
	consts map[string]string // file-level constants, rendered
}

func parseConfineSrc(srcs map[string][]byte) (*confineSrc, error) {
	s := &confineSrc{fset: token.NewFileSet(), funcs: map[string]*ast.FuncDecl{}, consts: map[string]string{}}
	for name, src := range srcs {
		f, err := parser.ParseFile(s.fset, name, src, 0)
		if err != nil {
			return nil, err
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					s.funcs[d.Name.Name] = d
				}
			case *ast.GenDecl:
				if d.Tok != token.CONST {
					continue
				}
				for _, sp := range d.Specs {
					vs := sp.(*ast.ValueSpec)
					for i, n := range vs.Names {
						if i < len(vs.Values) {
							s.consts[n.Name] = s.render(vs.Values[i])
						}
					}
				}
			}
		}
	}
	return s, nil
}

// render prints n with the unix. and syscall. prefixes dropped.
func (s *confineSrc) render(n ast.Node) string {
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, s.fset, n); err != nil {
		return err.Error()
	}
	return strings.NewReplacer("unix.", "", "syscall.", "").Replace(buf.String())
}

// arg renders a call argument: a |-joined flag expression as its sorted
// identifiers, anything else as written.
func (s *confineSrc) arg(e ast.Expr) string {
	if b, ok := e.(*ast.BinaryExpr); ok && b.Op == token.OR {
		var ids []string
		var walk func(ast.Expr)
		walk = func(e ast.Expr) {
			if b, ok := e.(*ast.BinaryExpr); ok && b.Op == token.OR {
				walk(b.X)
				walk(b.Y)
				return
			}
			ids = append(ids, s.render(e))
		}
		walk(b)
		slices.Sort(ids)
		return strings.Join(ids, "|")
	}
	return s.render(e)
}

// calls lists fn's unix.*, syscall.* and os.* calls in source order.
func (s *confineSrc) calls(fn *ast.FuncDecl) []string {
	var out []string
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var pkg, name string
		switch f := c.Fun.(type) {
		case *ast.Ident:
			// WI 5.3's file-reading seam of containerCgroups is os.ReadFile
			// in production; only _test.go files set it.
			if f.Name != "readCgroupFile" {
				return true
			}
			pkg, name = "os", "ReadFile"
		case *ast.SelectorExpr:
			x, ok := f.X.(*ast.Ident)
			if !ok || (x.Name != "unix" && x.Name != "syscall" && x.Name != "os") {
				return true
			}
			pkg, name = x.Name, f.Sel.Name
		default:
			return true
		}
		args := make([]string, len(c.Args))
		for i, a := range c.Args {
			args[i] = s.arg(a)
		}
		out = append(out, pkg+"."+name+"("+strings.Join(args, ", ")+")")
		return true
	})
	return out
}

// forkAttr is the ProcAttr literal of fn's ForkExec call: written in the
// call, or returned by the function the call passes.
func (s *confineSrc) forkAttr(fn string) (*ast.CompositeLit, error) {
	fd := s.funcs[fn]
	if fd == nil {
		return nil, fmt.Errorf("no %s", fn)
	}
	calls := spikeCalls(fd, "ForkExec")
	if len(calls) != 1 || len(calls[0].Args) != 3 {
		return nil, fmt.Errorf("%s has %d ForkExec calls, want one with three arguments", fn, len(calls))
	}
	lit := func(e ast.Expr) *ast.CompositeLit {
		if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
			if cl, ok := u.X.(*ast.CompositeLit); ok {
				return cl
			}
		}
		return nil
	}
	if cl := lit(calls[0].Args[2]); cl != nil {
		return cl, nil
	}
	if c, ok := calls[0].Args[2].(*ast.CallExpr); ok {
		if id, ok := c.Fun.(*ast.Ident); ok && s.funcs[id.Name] != nil {
			var found *ast.CompositeLit
			ast.Inspect(s.funcs[id.Name].Body, func(n ast.Node) bool {
				if r, ok := n.(*ast.ReturnStmt); ok && len(r.Results) == 1 {
					found = lit(r.Results[0])
				}
				return found == nil
			})
			if found != nil {
				return found, nil
			}
		}
	}
	return nil, fmt.Errorf("%s's ForkExec attributes are %s, not a ProcAttr literal or a function returning one", fn,
		s.render(calls[0].Args[2]))
}

// forkProblems compares fn's ForkExec attributes with confineForkWant.
func (s *confineSrc) forkProblems(fn string) []string {
	cl, err := s.forkAttr(fn)
	if err != nil {
		return []string{err.Error()}
	}
	got := map[string]string{}
	for _, e := range cl.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			got[s.render(kv.Key)] = s.render(kv.Value)
		}
	}
	var p []string
	if sys, ok := got["Sys"]; ok {
		p = append(p, fmt.Sprintf("%s's ForkExec sets Sys %s: the fork must have no Sys, so no Pdeathsig, "+
			"UseCgroupFD, Cloneflags or Unshareflags (A-2, Replanning (spike, WI 1.4))", fn, sys))
		delete(got, "Sys")
	}
	for k, v := range confineForkWant {
		if got[k] != v {
			p = append(p, fmt.Sprintf("%s's ForkExec attributes have %s %q, want %q", fn, k, got[k], v))
		}
	}
	for k := range got {
		if _, ok := confineForkWant[k]; !ok {
			p = append(p, fmt.Sprintf("%s's ForkExec attributes have the extra field %s", fn, k))
		}
	}
	return p
}

// filterRules lists shadowFilter's rules (TC-125 step 2) by expanding its
// instruction list from the source: the initial literal, each append, the
// amd64 block, and each range over a []uint32 literal with its variable
// substituted.
func (s *confineSrc) filterRules() ([]string, error) {
	fn := s.funcs["shadowFilter"]
	if fn == nil {
		return nil, fmt.Errorf("no shadowFilter")
	}
	type ins struct{ op, code, k, jt, jf string }
	local := map[string]string{}
	var arches []string
	var prog []ins
	add := func(e ast.Expr, sub map[string]string) {
		c, ok := e.(*ast.CallExpr)
		if !ok {
			return
		}
		id, ok := c.Fun.(*ast.Ident)
		if !ok {
			return
		}
		a := make([]string, len(c.Args))
		for i, x := range c.Args {
			a[i] = s.render(x)
			if v, ok := sub[a[i]]; ok {
				a[i] = v
			}
		}
		switch {
		case id.Name == "bpfStmt" && len(a) == 2:
			prog = append(prog, ins{op: "stmt", code: a[0], k: a[1]})
		case id.Name == "bpfJump" && len(a) == 4:
			prog = append(prog, ins{op: "jump", code: a[0], k: a[1], jt: a[2], jf: a[3]})
		}
	}
	var walk func([]ast.Stmt, map[string]string)
	walk = func(stmts []ast.Stmt, sub map[string]string) {
		for _, st := range stmts {
			switch st := st.(type) {
			case *ast.DeclStmt:
				if g, ok := st.Decl.(*ast.GenDecl); ok && g.Tok == token.CONST {
					for _, sp := range g.Specs {
						vs := sp.(*ast.ValueSpec)
						for i, n := range vs.Names {
							local[n.Name] = s.render(vs.Values[i])
						}
					}
				}
			case *ast.SwitchStmt:
				ast.Inspect(st, func(n ast.Node) bool {
					if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == 1 && s.render(as.Lhs[0]) == "arch" {
						arches = append(arches, s.render(as.Rhs[0]))
					}
					return true
				})
			case *ast.AssignStmt:
				if len(st.Rhs) != 1 {
					continue
				}
				switch r := st.Rhs[0].(type) {
				case *ast.CompositeLit:
					for _, e := range r.Elts {
						add(e, sub)
					}
				case *ast.CallExpr:
					if id, ok := r.Fun.(*ast.Ident); ok && id.Name == "append" {
						for _, e := range r.Args[1:] {
							add(e, sub)
						}
					}
				}
			case *ast.IfStmt:
				walk(st.Body.List, sub)
			case *ast.RangeStmt:
				cl, ok := st.X.(*ast.CompositeLit)
				if !ok || st.Value == nil {
					continue
				}
				v := s.render(st.Value)
				for _, e := range cl.Elts {
					inner := maps.Clone(sub)
					inner[v] = s.render(e)
					walk(st.Body.List, inner)
				}
			}
		}
	}
	walk(fn.Body.List, map[string]string{})

	action := func(name string) string {
		v := local[name]
		switch {
		case strings.Contains(v, "SECCOMP_RET_KILL_PROCESS"):
			return "KILL_PROCESS"
		case strings.Contains(v, "SECCOMP_RET_ALLOW"):
			return "ALLOW"
		case strings.Contains(v, "SECCOMP_RET_ERRNO"):
			for _, e := range []string{"EPERM", "ENOSYS"} {
				if strings.Contains(v, "("+e+")") {
					return "ERRNO(" + e + ")"
				}
			}
		}
		return "unknown action " + name + " = " + v
	}
	isRet := func(i int) bool { return i < len(prog) && prog[i].op == "stmt" && prog[i].code == "ret" }
	resolve := func(k string) string {
		if v, ok := s.consts[k]; ok {
			return v
		}
		return k
	}
	var rules []string
	if len(prog) >= 3 && prog[0] == (ins{op: "stmt", code: "ld", k: "offArch"}) &&
		prog[1] == (ins{op: "jump", code: "jeq", k: "arch", jt: "1", jf: "0"}) && isRet(2) {
		rules = append(rules, "arch "+strings.Join(arches, "|")+", else "+action(prog[2].k))
	}
	for i := 0; i < len(prog); i++ {
		in := prog[i]
		if in.op == "jump" && in.code == "jge" && in.jt == "0" && in.jf == "1" && isRet(i+1) {
			rules = append(rules, "nr >= "+resolve(in.k)+": "+action(prog[i+1].k))
		}
		if in.op != "jump" || in.code != "jeq" || !strings.HasPrefix(in.k, "SYS_") || i+1 >= len(prog) {
			continue
		}
		switch next := prog[i+1]; {
		case isRet(i + 1):
			rules = append(rules, in.k+": "+action(next.k))
		case next == ins{op: "stmt", code: "ld", k: "offArg0"} && i+3 < len(prog) && prog[i+2].code == "jset" && isRet(i+3):
			rules = append(rules, in.k+" if args[0]&"+resolve(prog[i+2].k)+": "+action(prog[i+3].k))
		case next == ins{op: "stmt", code: "ld", k: "offArg0"}:
			var vals []string
			j := i + 2
			for ; j < len(prog) && prog[j].op == "jump" && prog[j].code == "jeq"; j++ {
				vals = append(vals, prog[j].k)
			}
			if isRet(j) {
				rules = append(rules, in.k+" unless args[0] in "+strings.Join(vals, ",")+": "+action(prog[j].k))
			}
		}
	}
	if len(prog) > 0 && isRet(len(prog)-1) {
		rules = append(rules, "default: "+action(prog[len(prog)-1].k))
	}
	return rules, nil
}

// confineExpectedProblems compares one source set with the expected
// sequences. probe excludes the probe's negative-control fork, which TC-S11
// checks, from the Pdeathsig scan.
func confineExpectedProblems(s *confineSrc, probe bool) []string {
	var p []string
	for _, name := range confineFuncs {
		fn := s.funcs[name]
		if fn == nil {
			p = append(p, "no function "+name)
			continue
		}
		for _, q := range joinSequenceProblems(confineWant[name], s.calls(fn)) {
			p = append(p, name+": "+q)
		}
	}
	if fn := s.funcs["setupProc"]; fn != nil && !strings.Contains(s.render(fn.Body), "PROC_SUPER_MAGIC") {
		p = append(p, "setupProc: no PROC_SUPER_MAGIC check of /proc")
	}
	if fn := s.funcs["narrowCredentials"]; fn != nil {
		var loop *ast.ForStmt
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if f, ok := n.(*ast.ForStmt); ok {
				loop = f
			}
			return loop == nil
		})
		switch {
		case loop == nil:
			p = append(p, "narrowCredentials: no loop over the capabilities")
		case s.render(loop.Init) != "c := 0" || s.render(loop.Cond) != "c <= capLast":
			p = append(p, fmt.Sprintf("narrowCredentials: the loop runs %s; %s, want c := 0; c <= capLast",
				s.render(loop.Init), s.render(loop.Cond)))
		default:
			cond := ""
			if is, ok := loop.Body.List[0].(*ast.IfStmt); ok {
				cond = s.render(is.Cond)
			}
			if cond != "capBnd&(1<<uint(c)) != 0" {
				p = append(p, fmt.Sprintf("narrowCredentials: the PR_CAPBSET_DROP call keeps the capabilities %q, "+
					"want exactly capBnd&(1<<uint(c)) != 0 (no fixed allowlist, D-13)", cond))
			}
		}
		body := s.render(fn.Body)
		if !strings.Contains(body, "LINUX_CAPABILITY_VERSION_3") || strings.Contains(body, "Inheritable") {
			p = append(p, "narrowCredentials: Capset is not version 3 with inheritable 0")
		}
	}
	rules, err := s.filterRules()
	if err != nil {
		p = append(p, err.Error())
	} else {
		for _, q := range joinSequenceProblems(confineFilterWant, rules) {
			p = append(p, "shadowFilter: "+q)
		}
	}
	if c := s.consts["cloneNSMask"]; c != "0x7E020000" {
		p = append(p, fmt.Sprintf("shadowFilter: the clone mask is %q, want 0x7E020000", c))
	}
	if c := s.consts["x32Bit"]; c != "0x40000000" {
		p = append(p, fmt.Sprintf("shadowFilter: the x32 bit is %q, want 0x40000000", c))
	}
	p = append(p, s.forkProblems("runNginxChild")...)
	for name, fn := range s.funcs {
		if probe && (strings.Contains(name, "Neg") || strings.Contains(name, "neg")) {
			continue
		}
		if len(spikeCalls(fn, "ForkExec")) == 0 {
			continue
		}
		if cl, err := s.forkAttr(name); err == nil && strings.Contains(s.render(cl), "Pdeathsig") {
			p = append(p, fmt.Sprintf("%s's ForkExec has a Pdeathsig in its Sys: %s", name, s.render(cl)))
		}
	}
	return p
}

// confineParityProblems compares the probe's sequences with the shipped
// ones: the calls, the whole bodies, the filter's rules and the fork's
// attributes.
func confineParityProblems(probe, shipped *confineSrc) []string {
	var p []string
	for _, name := range confineFuncs {
		pf, sf := probe.funcs[name], shipped.funcs[name]
		if pf == nil || sf == nil {
			continue // reported by confineExpectedProblems
		}
		for _, q := range joinSequenceProblems(shipped.calls(sf), probe.calls(pf)) {
			p = append(p, fmt.Sprintf("probe/main.go differs from the shipped %s: %s", name, q))
		}
		// WI 5.3's file-reading seam of containerCgroups is os.ReadFile in
		// production; only _test.go files set it.
		if probe.render(pf.Body) != strings.ReplaceAll(shipped.render(sf.Body), "readCgroupFile(", "os.ReadFile(") {
			p = append(p, fmt.Sprintf("probe/main.go's %s is not identical to the shipped one", name))
		}
	}
	pr, perr := probe.filterRules()
	sr, serr := shipped.filterRules()
	if perr == nil && serr == nil {
		for _, q := range joinSequenceProblems(sr, pr) {
			p = append(p, "probe/main.go differs from the shipped shadowFilter: "+q)
		}
	}
	if probe.consts["cloneNSMask"] != shipped.consts["cloneNSMask"] || probe.consts["x32Bit"] != shipped.consts["x32Bit"] {
		p = append(p, "probe/main.go's shadowFilter constants differ from the shipped ones")
	}
	pa, perr := probe.forkAttr("runNginxChild")
	sa, serr := shipped.forkAttr("runNginxChild")
	if perr == nil && serr == nil && probe.render(pa) != shipped.render(sa) {
		p = append(p, fmt.Sprintf("probe/main.go's runNginxChild ForkExec attributes %s differ from the shipped %s "+
			"(Sys present on one side: Pdeathsig?)", probe.render(pa), shipped.render(sa)))
	}
	return p
}
