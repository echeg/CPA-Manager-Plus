package accounthealth

import (
	"context"
	"testing"
	"time"
)

type fakeSource struct {
	since, until int64
}

func (f *fakeSource) LoadEvents(_ context.Context, sinceMS, untilMS int64) ([]Event, error) {
	f.since, f.until = sinceMS, untilMS
	return nil, nil
}

func TestServiceAccountHealthUsesOneHourWindow(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	src := &fakeSource{}
	svc := New(src, func() time.Time { return now })

	resp, err := svc.AccountHealth(context.Background())
	if err != nil {
		t.Fatalf("AccountHealth: %v", err)
	}
	if src.until-src.since != 3600000 {
		t.Fatalf("window = %d", src.until-src.since)
	}
	if src.until != now.UnixMilli() || resp.GeneratedAtMS != now.UnixMilli() {
		t.Fatalf("until = %d generated = %d", src.until, resp.GeneratedAtMS)
	}
	if resp.WindowMS != 3600000 {
		t.Fatalf("WindowMS = %d", resp.WindowMS)
	}
	if resp.Accounts == nil {
		t.Fatalf("Accounts is nil")
	}
}
