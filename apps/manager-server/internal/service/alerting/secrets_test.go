package alerting

import (
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/testutil"
)

// captureLogs redirects the standard logger for the test; assertNoSecrets then
// scans the captured output too.
func captureLogs(t *testing.T) *testutil.LogCapture {
	t.Helper()
	return testutil.CaptureLogs(t)
}

// assertNoSecrets fails when a secret appears in any haystack or in the
// captured log output.
func assertNoSecrets(t *testing.T, haystacks []string, secrets ...string) {
	t.Helper()
	testutil.AssertNoSecrets(t, haystacks, secrets...)
}
