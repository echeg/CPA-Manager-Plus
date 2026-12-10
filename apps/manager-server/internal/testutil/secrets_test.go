package testutil

import (
	"fmt"
	"log"
	"testing"
)

type recordingTB struct {
	testing.TB
	errors []string
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func TestAssertNoSecretsDetectsHaystackLeak(t *testing.T) {
	recorder := &recordingTB{TB: t}
	AssertNoSecrets(recorder, []string{"clean", "has token-123 inside"}, "token-123", "")
	if len(recorder.errors) != 1 {
		t.Fatalf("got %d errors, want 1: %v", len(recorder.errors), recorder.errors)
	}
}

func TestAssertNoSecretsScansCapturedLogs(t *testing.T) {
	capture := CaptureLogs(t)
	log.Printf("[alerts] leaked key-abc-999")
	if capture.String() == "" {
		t.Fatal("log output was not captured")
	}

	recorder := &recordingTB{TB: t}
	AssertNoSecrets(recorder, nil, "key-abc-999")
	if len(recorder.errors) != 1 {
		t.Fatalf("got %d errors, want 1 for the captured log: %v", len(recorder.errors), recorder.errors)
	}

	clean := &recordingTB{TB: t}
	AssertNoSecrets(clean, []string{"nothing here"}, "other-secret")
	if len(clean.errors) != 0 {
		t.Fatalf("unexpected errors: %v", clean.errors)
	}
}
