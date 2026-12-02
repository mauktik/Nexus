// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package dockerengine

import (
	"os"
	"testing"
)

// requireGitBaseEnv is the release path's: it runs in a clone that has the
// base commit, so a check that needs git or that commit fails there instead
// of skipping (nginx-docker-runtime CR-16).
const requireGitBaseEnv = "NEXUS_REQUIRE_GIT_BASE"

// skipUnlessRequired skips the test, or fails it when requireGitBaseEnv is "1".
func skipUnlessRequired(t testing.TB, format string, args ...any) {
	t.Helper()
	if os.Getenv(requireGitBaseEnv) == "1" {
		t.Fatalf(format+" ("+requireGitBaseEnv+"=1: this check must run)", args...)
	}
	t.Skipf(format, args...)
}
