// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"os"
	"path/filepath"
	"testing"
)

// The checks that read the package's source or the base commit cannot run
// where neither is there (a shallow clone, a harness container). On a
// developer's host they skip; where the environment names them required
// (nginx-docker-runtime CR-16) a skip is a failure, so a gate cannot go
// green on checks that never ran.
const (
	// requireSourcesEnv is the harness's: run.sh copies the sources the
	// source halves read beside the test binary, and sets it.
	requireSourcesEnv = "NEXUS_NGINX_JOIN_REQUIRED"
	// requireSeccompEnv is the harness's too: the seccomp filter test's
	// control needs an environment with no filter of its own (CR-25), a
	// condition of the container, not of the join or the sources.
	requireSeccompEnv = "NEXUS_NGINX_SECCOMP_REQUIRED"
	// requireGitBaseEnv is the release path's: it runs in a clone that has
	// the base commit.
	requireGitBaseEnv = "NEXUS_REQUIRE_GIT_BASE"
)

func required(env string) bool { return os.Getenv(env) == "1" }

// skipUnlessRequired skips the test, or fails it when env is "1".
func skipUnlessRequired(t testing.TB, env, format string, args ...any) {
	t.Helper()
	if required(env) {
		t.Fatalf(format+" (%s=1: this check must run)", append(args, env)...)
	}
	t.Skipf(format, args...)
}

// logUnlessRequired logs the message, or fails the test when env is "1".
func logUnlessRequired(t testing.TB, env, format string, args ...any) {
	t.Helper()
	if required(env) {
		t.Errorf(format+" (%s=1: this check must run)", append(args, env)...)
		return
	}
	t.Logf(format, args...)
}

// absentSocket is a socket path that does not exist, in a short directory
// under /tmp: t.TempDir() under the default macOS TMPDIR is over the 104-byte
// sun_path limit, where connect fails with EINVAL, not ENOENT (CR-18).
func absentSocket(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ng")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "absent.sock")
}

// closeLater closes the Engine client when the test ends.
func closeLater(t testing.TB, eng engineAPI) {
	t.Helper()
	t.Cleanup(func() { _ = eng.Close() })
}
