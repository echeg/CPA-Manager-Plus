package testutil

import (
	"bytes"
	"log"
	"strings"
	"sync"
	"testing"
)

// LogCapture collects everything the standard logger writes during a test.
type LogCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *LogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

// String returns the captured log output.
func (c *LogCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

var (
	activeLogCaptureMu sync.Mutex
	activeLogCapture   *LogCapture
)

// CaptureLogs redirects the standard logger into a buffer until the test ends.
// AssertNoSecrets scans the active capture in addition to its haystacks. Tests
// that use it must not run in parallel, since the logger is global.
func CaptureLogs(t testing.TB) *LogCapture {
	t.Helper()
	capture := &LogCapture{}
	previousWriter := log.Writer()
	log.SetOutput(capture)
	activeLogCaptureMu.Lock()
	previousCapture := activeLogCapture
	activeLogCapture = capture
	activeLogCaptureMu.Unlock()
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		activeLogCaptureMu.Lock()
		activeLogCapture = previousCapture
		activeLogCaptureMu.Unlock()
	})
	return capture
}

// AssertNoSecrets fails the test when any secret appears in a haystack or in
// the log output captured by CaptureLogs. Empty secrets are ignored.
func AssertNoSecrets(t testing.TB, haystacks []string, secrets ...string) {
	t.Helper()
	all := append([]string(nil), haystacks...)
	activeLogCaptureMu.Lock()
	capture := activeLogCapture
	activeLogCaptureMu.Unlock()
	if capture != nil {
		all = append(all, capture.String())
	}
	for _, secret := range secrets {
		if strings.TrimSpace(secret) == "" {
			continue
		}
		for i, haystack := range all {
			if strings.Contains(haystack, secret) {
				source := "haystack"
				if capture != nil && i == len(all)-1 {
					source = "captured log"
				}
				t.Errorf("secret %q leaked into %s %d: %q", redactForReport(secret), source, i, haystack)
			}
		}
	}
}

func redactForReport(secret string) string {
	if len(secret) <= 4 {
		return "****"
	}
	return secret[:2] + "…" + secret[len(secret)-2:]
}
