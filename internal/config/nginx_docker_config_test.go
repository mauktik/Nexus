// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// nginx-docker-runtime TC-1, TC-2, TC-3 and TC-ERR1 to TC-ERR6 (WI 1.1):
// the runtime and container keys of the nginx section, their defaults and
// their docker-mode validation.

package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// nginxDocker is an nginx section with the docker-mode keys; an empty
// runtime leaves the key out, and empty container fields too.
type nginxDocker struct {
	runtime    string
	includeDir string
	service    string
	name       string
	cIncDir    string
	cNginx     string
	extra      string // more lines of the nginx section, indented four spaces
	docker     string // lines of the docker section, indented four spaces
}

// validDocker is the TC-2 docker configuration.
func validDocker() nginxDocker {
	return nginxDocker{runtime: "docker", includeDir: "/srv/nginx/conf.d", name: "nginx",
		cIncDir: "/etc/nginx/conf.d", cNginx: "/usr/sbin/nginx"}
}

// yaml spells n as a config file. Values are Go-quoted, which is a YAML
// double-quoted scalar for every value used here, NUL included.
func (n nginxDocker) yaml() string {
	var b strings.Builder
	b.WriteString("providers:\n")
	if n.docker != "" {
		b.WriteString("  docker:\n" + n.docker)
	}
	b.WriteString("  nginx:\n")
	if n.runtime != "" {
		fmt.Fprintf(&b, "    runtime: %q\n", n.runtime)
	}
	if n.includeDir != "" {
		fmt.Fprintf(&b, "    includeDir: %q\n", n.includeDir)
	}
	if n.service != "" {
		fmt.Fprintf(&b, "    service: %q\n", n.service)
	}
	if n.name != "" || n.cIncDir != "" || n.cNginx != "" {
		b.WriteString("    container:\n")
		if n.name != "" {
			fmt.Fprintf(&b, "      name: %q\n", n.name)
		}
		if n.cIncDir != "" {
			fmt.Fprintf(&b, "      includeDir: %q\n", n.cIncDir)
		}
		if n.cNginx != "" {
			fmt.Fprintf(&b, "      nginx: %q\n", n.cNginx)
		}
	}
	b.WriteString(n.extra)
	return b.String()
}

// parseErrors parses y and returns its errors, failing the test on an error
// that is not an ErrorList.
func parseErrors(t *testing.T, y string) ErrorList {
	t.Helper()
	_, err := Parse([]byte(y), "c.yaml")
	if err == nil {
		return nil
	}
	var list ErrorList
	if !errors.As(err, &list) {
		t.Fatalf("Parse error = %v (%T), want an ErrorList", err, err)
	}
	return list
}

// errorAt returns the first error at path, or nil.
func errorAt(list ErrorList, path string) *Error {
	for _, e := range list {
		if e.Path == path {
			return e
		}
	}
	return nil
}

// nginx-docker-runtime TC-1: Defaults are runtime host with an empty container section and the
// default nginx path
// Owner WI 1.1. Type: unit. Requirements: FR-1, FR-2, FR-16.
func TestNginxDockerDefaults(t *testing.T) {
	def := Default().Providers.Nginx.Settings
	if def.Runtime != "host" {
		t.Errorf("default Runtime = %q, want host", def.Runtime)
	}
	if want := (NginxContainerConfig{Name: "", IncludeDir: "", Nginx: "/usr/sbin/nginx"}); def.Container != want {
		t.Errorf("default Container = %+v, want %+v", def.Container, want)
	}

	// A file with neither key loads at the defaults.
	cfg, err := Parse([]byte("providers:\n  nginx:\n    enabled: false\n"), "c.yaml")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := cfg.Providers.Nginx.Settings; got != def {
		t.Errorf("loaded nginx section = %+v, want the defaults %+v", got, def)
	}

	// The shipped file spells the four keys at those values.
	shipped, err := Load(defaultConfigPath)
	if err != nil {
		t.Fatalf("Load(%s): %v", defaultConfigPath, err)
	}
	if got := shipped.Providers.Nginx.Settings; got.Runtime != def.Runtime || got.Container != def.Container {
		t.Errorf("default YAML runtime %q container %+v, want %q %+v", got.Runtime, got.Container, def.Runtime,
			def.Container)
	}
	data, err := os.ReadFile(defaultConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, re := range []string{
		`(?m)^    runtime: host +# `,
		`(?m)^    container:`,
		`(?m)^      name: "" +# `,
		`(?m)^      includeDir: "" +# `,
		`(?m)^      nginx: /usr/sbin/nginx +# `,
	} {
		if !regexp.MustCompile(re).Match(data) {
			t.Errorf("deploy/nexusd.default.yaml has no line matching %s", re)
		}
	}

	// The new fields are the last two; every earlier field keeps its index.
	typ := reflect.TypeOf(NginxConfig{})
	want := []string{"Enabled", "IncludeDir", "IncludeSuffix", "DisabledSuffix", "Service", "TestTimeout",
		"StateTimeout", "ReloadVerifyTimeout", "MaxConfigBytes", "Runtime", "Container"}
	if typ.NumField() != len(want) {
		t.Fatalf("NginxConfig has %d fields, want %d", typ.NumField(), len(want))
	}
	for i, name := range want {
		if f := typ.Field(i); f.Name != name {
			t.Errorf("NginxConfig field %d is %s, want %s", i, f.Name, name)
		}
	}
	if f := typ.Field(9); f.Tag.Get("yaml") != "runtime" {
		t.Errorf("Runtime yaml tag %q, want runtime", f.Tag.Get("yaml"))
	}
	if f := typ.Field(10); f.Tag.Get("yaml") != "container" {
		t.Errorf("Container yaml tag %q, want container", f.Tag.Get("yaml"))
	}
}

// nginx-docker-runtime TC-2: A complete docker configuration validates, and the service rule is
// skipped in docker mode
// Owner WI 1.1. Type: unit. Requirements: FR-1, FR-2.
func TestNginxDockerConfigValidates(t *testing.T) {
	n := validDocker()
	n.service = "not a valid unit!"
	if list := parseErrors(t, n.yaml()); list != nil {
		t.Errorf("docker config refused:\n%v", list)
	}

	host := n
	host.runtime = "host"
	host.includeDir = "/etc/nginx/conf.d"
	if e := errorAt(parseErrors(t, host.yaml()), "providers.nginx.service"); e == nil {
		t.Error("runtime host with an invalid service validated, want providers.nginx.service refused")
	}

	for _, name := range []string{"/nginx", "ab", "nginx_1.a-b", strings.Repeat("0123456789ab", 1),
		strings.Repeat("0123456789abcdef", 4)} {
		t.Run(name, func(t *testing.T) {
			c := validDocker()
			c.name = name
			if list := parseErrors(t, c.yaml()); list != nil {
				t.Errorf("container.name %q refused:\n%v", name, list)
			}
		})
	}
}

// nginx-docker-runtime TC-3: A container section under runtime host is ignored, but the strict
// decoder still applies
// Owner WI 1.1. Type: unit. Requirements: FR-1 (OQ-6), FR-2.
func TestNginxContainerIgnoredUnderHost(t *testing.T) {
	for _, runtime := range []string{"host", ""} {
		t.Run("runtime="+runtime, func(t *testing.T) {
			n := nginxDocker{runtime: runtime, name: "-bad", cIncDir: "relative/dir", cNginx: "nginx"}
			if list := parseErrors(t, n.yaml()); list != nil {
				t.Errorf("container section under host refused:\n%v", list)
			}
		})
	}
	for _, runtime := range []string{"host", "docker"} {
		t.Run("unknown key under "+runtime, func(t *testing.T) {
			n := validDocker()
			n.runtime = runtime
			n.cIncDir, n.cNginx = "", ""
			y := strings.Replace(n.yaml(), "      name: \"nginx\"\n", "      name: \"nginx\"\n      image: nginx\n", 1)
			e := errorAt(parseErrors(t, y), "providers.nginx.container.image")
			if e == nil || !strings.Contains(e.Msg, "unknown key") {
				t.Errorf("container.image under %s: error %v, want an unknown key error", runtime, e)
			}
		})
	}
}

// nginx-docker-runtime TC-ERR1: An unknown runtime value fails validation, naming both allowed
// values
// Owner WI 1.1. Type: unit. Requirements: FR-1.
func TestNginxRuntimeRejected(t *testing.T) {
	for _, runtime := range []string{"Docker", "podman", "", " docker", "containerd"} {
		t.Run(runtime, func(t *testing.T) {
			y := strings.Replace(validDocker().yaml(), `runtime: "docker"`, fmt.Sprintf("runtime: %q", runtime), 1)
			e := errorAt(parseErrors(t, y), "providers.nginx.runtime")
			if e == nil {
				t.Fatalf("runtime %q validated, want it refused", runtime)
			}
			if !strings.Contains(e.Msg, "host") || !strings.Contains(e.Msg, "docker") {
				t.Errorf("message %q does not name both host and docker", e.Msg)
			}
			if !strings.Contains(e.Error(), "providers.nginx.runtime") {
				t.Errorf("error %q does not name providers.nginx.runtime", e.Error())
			}
		})
	}
}

// nginx-docker-runtime TC-ERR2: container.name must match Docker's grammar in docker mode
// Owner WI 1.1. Type: unit. Requirements: FR-2.
func TestNginxContainerNameRejected(t *testing.T) {
	for _, name := range []string{"", "a", "-nginx", "_nginx", "//nginx", "ngi nx", "nginx/", "ngi\x00nx",
		"nginx:latest"} {
		t.Run(fmt.Sprintf("%q", name), func(t *testing.T) {
			n := validDocker()
			n.name = name
			e := errorAt(parseErrors(t, n.yaml()), "providers.nginx.container.name")
			if e == nil {
				t.Fatalf("container.name %q validated, want it refused", name)
			}
			if name == "" && (!strings.Contains(e.Msg, "required") || !strings.Contains(e.Msg, "runtime: docker")) {
				t.Errorf("empty name message %q, want it required with runtime: docker", e.Msg)
			}
		})
	}
}

// nginx-docker-runtime TC-ERR3: container.includeDir must be absolute and clean in docker mode
// Owner WI 1.1. Type: unit. Requirements: FR-2.
func TestNginxContainerIncludeDirRejected(t *testing.T) {
	for _, dir := range []string{"", "etc/nginx/conf.d", "/etc/nginx/../conf.d", "/etc/nginx/conf.d/",
		"/etc//nginx/conf.d", "/etc/nginx/./conf.d", "/etc/ngi\x00nx"} {
		t.Run(fmt.Sprintf("%q", dir), func(t *testing.T) {
			n := validDocker()
			n.cIncDir = dir
			if e := errorAt(parseErrors(t, n.yaml()), "providers.nginx.container.includeDir"); e == nil {
				t.Errorf("container.includeDir %q validated, want it refused", dir)
			}
		})
	}
}

// nginx-docker-runtime TC-ERR4: container.nginx must be absolute and clean in docker mode
// Owner WI 1.1. Type: unit. Requirements: FR-2, CON-4.
func TestNginxContainerNginxRejected(t *testing.T) {
	for _, p := range []string{"nginx", "./nginx", "/usr/sbin/../sbin/nginx", "/usr/sbin/nginx/", "",
		"/usr/sbin/ngi\x00nx"} {
		t.Run(fmt.Sprintf("%q", p), func(t *testing.T) {
			// An empty value must be written out, or the default applies.
			y := strings.Replace(validDocker().yaml(), `nginx: "/usr/sbin/nginx"`, fmt.Sprintf("nginx: %q", p), 1)
			if e := errorAt(parseErrors(t, y), "providers.nginx.container.nginx"); e == nil {
				t.Errorf("container.nginx %q validated, want it refused", p)
			}
		})
	}
}

// nginx-docker-runtime TC-ERR5: providers.nginx.includeDir is required in docker mode
// Owner WI 1.1. Type: unit. Requirements: FR-2.
func TestNginxDockerRequiresIncludeDir(t *testing.T) {
	n := validDocker()
	n.includeDir = ""
	e := errorAt(parseErrors(t, n.yaml()), "providers.nginx.includeDir")
	if e == nil {
		t.Fatal("runtime docker with no includeDir validated, want providers.nginx.includeDir refused")
	}
	if !strings.Contains(e.Msg, "runtime: docker") {
		t.Errorf("message %q does not name runtime: docker", e.Msg)
	}

	n.runtime = "host"
	if list := parseErrors(t, n.yaml()); list != nil {
		t.Errorf("runtime host with no includeDir refused:\n%v", list)
	}
}

// nginx-docker-runtime TC-ERR6: A bad Docker socket fails validation in docker mode, with the
// docker provider disabled
// Owner WI 1.1. Type: unit. Requirements: FR-3, OQ-2, A-25.
func TestNginxDockerSocketRejected(t *testing.T) {
	sockets := []string{"", "run/docker.sock", "unix:///run/docker.sock"}
	dir := t.TempDir()
	files := make([]string, len(sockets))
	for i, s := range sockets {
		n := validDocker()
		n.docker = fmt.Sprintf("    enabled: false\n    socket: %q\n", s)
		files[i] = filepath.Join(dir, fmt.Sprintf("socket-%d.yaml", i))
		if err := os.WriteFile(files[i], []byte(n.yaml()), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(files[i])
		var list ErrorList
		if !errors.As(err, &list) || errorAt(list, "providers.docker.socket") == nil {
			t.Errorf("socket %q: Load error %v, want providers.docker.socket refused", s, err)
		}
	}

	// One socket check in the tree: the docker provider's checkSocket, or the
	// shared CheckSocket it moves to (D-11), never a second copy.
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	// The docker provider's one-line delegation to the shared CheckSocket is
	// not a copy (TC-104 requires it), so only a definition with a body of
	// its own counts.
	def := regexp.MustCompile(`(?m)^func [cC]heckSocket\(`)
	delegation := regexp.MustCompile(`(?m)^func checkSocket\(socket string\) error \{ return dockerengine\.CheckSocket\(socket\) \}$`)
	var defs []string
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "planning" || d.Name() == "testdata") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if len(def.FindAll(src, -1)) > len(delegation.FindAll(src, -1)) {
			defs = append(defs, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 1 {
		t.Errorf("socket check defined in %d files %v, want exactly 1", len(defs), defs)
	}

	// validate-config, which also runs each provider's Configure.
	if testing.Short() {
		t.Skip("-short: not building nexusd for validate-config")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go is unavailable, so nexusd cannot be built: %v", err)
	}
	bin := filepath.Join(dir, "nexusd")
	build := exec.Command(goBin, "build", "-o", bin, "./cmd/nexusd")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/nexusd: %v\n%s", err, out)
	}
	for i, s := range sockets {
		out, err := exec.Command(bin, "validate-config", "--config", files[i]).CombinedOutput()
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Errorf("socket %q: validate-config error %v, want a non-zero exit:\n%s", s, err, out)
			continue
		}
		if !strings.Contains(string(out), "providers.docker.socket") {
			t.Errorf("socket %q: validate-config output does not name providers.docker.socket:\n%s", s, out)
		}
	}
}
