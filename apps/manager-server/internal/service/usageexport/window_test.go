package usageexport

import (
	"errors"
	"testing"
	"time"
)

var (
	testNow     = mustTime("2026-11-29T12:34:56Z")
	testNowHour = mustTime("2026-11-29T12:00:00Z")
)

func mustTime(value string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		panic(err)
	}
	return t.UTC()
}

func strPtr(s string) *string { return &s }

func timePtr(t time.Time) *time.Time { return &t }

func TestFloorToHour(t *testing.T) {
	cases := []struct {
		in   time.Time
		want string
	}{
		{testNow, "2026-11-29T12:00:00Z"},
		{testNowHour, "2026-11-29T12:00:00Z"},
		{testNowHour.Add(time.Hour - time.Millisecond), "2026-11-29T12:00:00Z"},
		{testNow.In(time.FixedZone("", 5*3600+30*60)), "2026-11-29T12:00:00Z"},
		{mustTime("2026-11-29T23:59:59.999Z"), "2026-11-29T23:00:00Z"},
	}
	for _, tc := range cases {
		got := floorToHour(tc.in)
		if got.Format(time.RFC3339) != tc.want || got.Location() != time.UTC {
			t.Errorf("floorToHour(%s) = %s (%s), want %s UTC", tc.in, got, got.Location(), tc.want)
		}
	}
}

func TestFormatBucket(t *testing.T) {
	cases := []struct {
		in   time.Time
		want string
	}{
		{testNowHour, "2026-11-29T12:00:00Z"},
		{testNow, "2026-11-29T12:00:00Z"},
		{mustTime("2026-01-02T03:00:00Z"), "2026-01-02T03:00:00Z"},
		{mustTime("2026-11-29T13:00:00+01:00"), "2026-11-29T12:00:00Z"},
	}
	for _, tc := range cases {
		if got := formatBucket(tc.in); got != tc.want {
			t.Errorf("formatBucket(%s) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseHourBucket(t *testing.T) {
	valid := []struct {
		in   string
		want time.Time
	}{
		{"2026-11-29T12:00:00Z", testNowHour},
		{"2026-11-29T12:00Z", testNowHour},
		{"2026-11-29T12:00:00.000Z", testNowHour},
		{"2026-11-29T12:00:00.000000000Z", testNowHour},
		{"2026-11-29T12:00:00.0000000000Z", testNowHour}, // a zero fraction of any length
		{"2026-11-29T21:00:00+09:00", testNowHour},
		{"2026-11-29T13:00:00+01:00", testNowHour},
		{"2026-11-29T07:00:00-05:00", testNowHour},
		{"2026-11-29T12:30:00+00:30", testNowHour},
		{"2026-11-29T12:00:00+00:00", testNowHour},
		{"2024-02-29T00:00:00Z", mustTime("2024-02-29T00:00:00Z")},
	}
	for _, tc := range valid {
		got, ok := parseHourBucket(tc.in)
		if !ok || !got.Equal(tc.want) || got.Location() != time.UTC {
			t.Errorf("parseHourBucket(%q) = %s, %v; want %s UTC, true", tc.in, got, ok, tc.want)
		}
	}

	invalid := []string{
		"",
		"2026-11-29T12:30:00Z",     // not on an hour
		"2026-11-29T12:00:01Z",     // not on an hour
		"2026-11-29T12:00:00.001Z", // not on an hour
		"2026-11-29T12:00:00+00:15",
		"2026-11-29",
		"2026-11-29T12Z",
		"2026-11-29T12:00:00",  // no designator
		"2026-11-29 12:00:00Z", // no T
		"2026-11-29T12:00:00z", // lowercase designator
		"2026-11-29T12:00:00+0100",
		"2026-02-30T12:00:00Z", // impossible day
		"2025-02-29T00:00:00Z", // not a leap year
		"2026-13-01T00:00:00Z", // month 13
		"2026-00-01T00:00:00Z", // month 0
		"2026-11-00T00:00:00Z", // day 0
		"2026-11-29T24:00:00Z", // hour 24
		"2026-11-29T12:60:00Z", // minute 60
		"2026-11-29T12:00:60Z", // second 60
		"2026-11-29T12:00:00+24:00",
		"2026-11-29T13:00:00+00:60", // minute 60, read by time.Parse as +01:00
		"2026-11-29T13:00+00:60",
		"2026-11-29T11:00:00-00:60",
		"2026-11-29T12:00:00+23:60",
		// time.Parse drops fraction digits past the ninth: this instant is
		// a tenth of a nanosecond after the hour.
		"2026-11-29T12:00:00.0000000001Z",
		"2026-11-29T12:00:00.Z",
		"2026-11-29T12:00:00,0Z", // comma before the fraction
		"2026-11-29T9:00:00Z",    // one-digit hour
		"2026-11-29T9:00Z",
		"2026-11-29T09:00:00.000+1:00",
		"+2026-11-29T12:00:00Z",
		"२०२६-11-29T12:00:00Z", // non-ASCII digits
		" 2026-11-29T12:00:00Z",
		"2026-11-29T12:00:00Z ",
		"not a date",
		"42",
	}
	for _, in := range invalid {
		if got, ok := parseHourBucket(in); ok {
			t.Errorf("parseHourBucket(%q) = %s, true; want rejection", in, got)
		}
	}
}

func TestPlanBuckets(t *testing.T) {
	cases := []struct {
		name        string
		latest      *string
		from        *time.Time
		wantFirst   string
		wantLen     int
		wantSkipped string
		wantKeep    bool
		wantErr     error
	}{
		{
			name:      "no cursor sends the lookback window up to the current hour",
			wantFirst: "2026-11-29T06:00:00Z",
			wantLen:   7,
		},
		{
			name:      "a recent cursor keeps the lookback window",
			latest:    strPtr("2026-11-29T12:00:00Z"),
			wantFirst: "2026-11-29T06:00:00Z",
			wantLen:   7,
		},
		{
			name:      "a cursor in the future keeps the lookback window",
			latest:    strPtr("2026-11-29T13:00:00Z"),
			wantFirst: "2026-11-29T06:00:00Z",
			wantLen:   7,
		},
		{
			name:      "an older cursor resumes lookback hours before it",
			latest:    strPtr("2026-11-28T00:00:00Z"),
			wantFirst: "2026-11-27T18:00:00Z",
			wantLen:   43,
		},
		{
			name:      "a cursor with an offset is read as its UTC hour",
			latest:    strPtr("2026-11-28T01:00:00+01:00"),
			wantFirst: "2026-11-27T18:00:00Z",
			wantLen:   43,
		},
		{
			name:      "a cursor right at the cap is not capped",
			latest:    strPtr("2026-11-15T18:00:00Z"),
			wantFirst: "2026-11-15T12:00:00Z",
			wantLen:   14*24 + 1,
		},
		{
			name:        "a stale cursor is capped and reports the first skipped hour",
			latest:      strPtr("2026-10-01T00:00:00Z"),
			wantFirst:   "2026-11-15T12:00:00Z",
			wantLen:     14*24 + 1,
			wantSkipped: "2026-09-30T18:00:00Z",
		},
		{
			name:        "a cursor one hour past the cap is capped",
			latest:      strPtr("2026-11-15T17:00:00Z"),
			wantFirst:   "2026-11-15T12:00:00Z",
			wantLen:     14*24 + 1,
			wantSkipped: "2026-11-15T11:00:00Z",
		},
		{
			name:      "from overrides the start and is not capped",
			latest:    strPtr("2026-11-29T12:00:00Z"),
			from:      timePtr(mustTime("2026-10-01T00:00:00Z")),
			wantFirst: "2026-10-01T00:00:00Z",
			wantLen:   int(testNowHour.Sub(mustTime("2026-10-01T00:00:00Z"))/time.Hour) + 1,
		},
		{
			name:      "from at the start of the cursor's lookback moves it",
			latest:    strPtr("2026-11-29T09:00:00Z"),
			from:      timePtr(mustTime("2026-11-29T03:00:00Z")),
			wantFirst: "2026-11-29T03:00:00Z",
			wantLen:   10,
		},
		{
			name:      "from before the cursor's lookback moves it",
			latest:    strPtr("2026-11-29T09:00:00Z"),
			from:      timePtr(mustTime("2026-11-28T09:00:00Z")),
			wantFirst: "2026-11-28T09:00:00Z",
			wantLen:   28,
		},
		{
			name:      "from inside the cursor's lookback keeps it",
			latest:    strPtr("2026-11-29T09:00:00Z"),
			from:      timePtr(mustTime("2026-11-29T04:00:00Z")),
			wantFirst: "2026-11-29T04:00:00Z",
			wantLen:   9,
			wantKeep:  true,
		},
		{
			// The cursor's own hour was read before it ended; moving the
			// cursor now would never read its final totals.
			name:      "from right after the cursor keeps it",
			latest:    strPtr("2026-11-29T09:00:00Z"),
			from:      timePtr(mustTime("2026-11-29T10:00:00Z")),
			wantFirst: "2026-11-29T10:00:00Z",
			wantLen:   3,
			wantKeep:  true,
		},
		{
			name:      "from past the hour after the cursor keeps it",
			latest:    strPtr("2026-11-29T08:00:00Z"),
			from:      timePtr(mustTime("2026-11-29T10:00:00Z")),
			wantFirst: "2026-11-29T10:00:00Z",
			wantLen:   3,
			wantKeep:  true,
		},
		{
			name:      "from without a cursor moves it",
			from:      timePtr(mustTime("2026-11-29T10:00:00Z")),
			wantFirst: "2026-11-29T10:00:00Z",
			wantLen:   3,
		},
		{
			name:      "from does not fail on a malformed cursor but keeps it",
			latest:    strPtr("yesterday"),
			from:      timePtr(mustTime("2026-11-29T10:00:00Z")),
			wantFirst: "2026-11-29T10:00:00Z",
			wantLen:   3,
			wantKeep:  true,
		},
		{
			name:      "from at the current hour sends one hour",
			from:      timePtr(testNowHour),
			wantFirst: "2026-11-29T12:00:00Z",
			wantLen:   1,
		},
		{
			name:      "from one hour inside the receiver limit is accepted",
			from:      timePtr(testNowHour.Add(-receiverMaxAge + time.Hour)),
			wantFirst: formatBucket(testNowHour.Add(-receiverMaxAge + time.Hour)),
			wantLen:   400 * 24,
		},
		{
			// The hours from the cursor's lookback up to the oldest accepted
			// one can no longer be sent, so the run covers every hour a
			// scheduled run could still resend and may move the cursor.
			name:      "from the oldest accepted hour moves a cursor older than the receiver accepts",
			latest:    strPtr(formatBucket(testNowHour.Add(-receiverMaxAge - 24*time.Hour))),
			from:      timePtr(testNowHour.Add(-receiverMaxAge + time.Hour)),
			wantFirst: formatBucket(testNowHour.Add(-receiverMaxAge + time.Hour)),
			wantLen:   400 * 24,
		},
		{
			name:      "from after the oldest accepted hour keeps a cursor older than the receiver accepts",
			latest:    strPtr(formatBucket(testNowHour.Add(-receiverMaxAge - 24*time.Hour))),
			from:      timePtr(testNowHour.Add(-receiverMaxAge + 2*time.Hour)),
			wantFirst: formatBucket(testNowHour.Add(-receiverMaxAge + 2*time.Hour)),
			wantLen:   400*24 - 1,
			wantKeep:  true,
		},
		{
			name:    "from in the future is refused",
			from:    timePtr(testNowHour.Add(time.Hour)),
			wantErr: ErrFromInFuture,
		},
		{
			name:    "from exactly 400 days back is refused",
			from:    timePtr(testNowHour.Add(-receiverMaxAge)),
			wantErr: ErrFromTooOld,
		},
		{
			name:    "from beyond 400 days is refused",
			from:    timePtr(testNowHour.Add(-receiverMaxAge - time.Hour)),
			wantErr: ErrFromTooOld,
		},
		{
			name:    "a malformed cursor is refused",
			latest:  strPtr("yesterday"),
			wantErr: ErrMalformedLatestBucket,
		},
		{
			name:    "a cursor that is not an hour is refused",
			latest:  strPtr("2026-11-29T11:30:00Z"),
			wantErr: ErrMalformedLatestBucket,
		},
		{
			name:    "an empty cursor string is refused",
			latest:  strPtr(""),
			wantErr: ErrMalformedLatestBucket,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := planBuckets(testNow, tc.latest, tc.from)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if plan.buckets != nil || plan.firstSkipped != nil {
					t.Fatalf("plan = %+v, want empty on error", plan)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(plan.buckets) != tc.wantLen {
				t.Fatalf("len(buckets) = %d, want %d", len(plan.buckets), tc.wantLen)
			}
			if got := formatBucket(plan.buckets[0]); got != tc.wantFirst {
				t.Errorf("first bucket = %s, want %s", got, tc.wantFirst)
			}
			if last := plan.buckets[len(plan.buckets)-1]; !last.Equal(testNowHour) {
				t.Errorf("last bucket = %s, want the current hour %s", last, testNowHour)
			}
			for i, b := range plan.buckets {
				if b.Location() != time.UTC || !b.Equal(floorToHour(b)) {
					t.Fatalf("bucket %d = %s is not a UTC hour start", i, b)
				}
				if i > 0 && b.Sub(plan.buckets[i-1]) != time.Hour {
					t.Fatalf("bucket %d = %s does not follow %s by one hour", i, b, plan.buckets[i-1])
				}
			}
			if plan.keepCursor != tc.wantKeep {
				t.Errorf("keepCursor = %v, want %v", plan.keepCursor, tc.wantKeep)
			}
			switch {
			case tc.wantSkipped == "" && plan.firstSkipped != nil:
				t.Errorf("firstSkipped = %s, want none", *plan.firstSkipped)
			case tc.wantSkipped != "" && plan.firstSkipped == nil:
				t.Errorf("firstSkipped = none, want %s", tc.wantSkipped)
			case tc.wantSkipped != "" && formatBucket(*plan.firstSkipped) != tc.wantSkipped:
				t.Errorf("firstSkipped = %s, want %s", formatBucket(*plan.firstSkipped), tc.wantSkipped)
			}
		})
	}
}

func TestPlanBucketsUsesTheUTCHourOfAZonedClock(t *testing.T) {
	zoned := testNow.In(time.FixedZone("", -7*3600))
	plan, err := planBuckets(zoned, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := formatBucket(plan.buckets[len(plan.buckets)-1]); got != "2026-11-29T12:00:00Z" {
		t.Fatalf("last bucket = %s, want 2026-11-29T12:00:00Z", got)
	}
}
