// Package usageexport uploads the hourly usage of every client API key to an
// external billing receiver (the gateway-usage contract). It is a
// one-to-one port of the receiver's reference Node exporter.
package usageexport

import (
	"errors"
	"regexp"
	"time"
)

const (
	// lookback is how many hours before the current hour (and before the
	// receiver's cursor) every run sends again, so late events are picked up.
	lookback = 6 * time.Hour
	// catchUpCap bounds an automatic catch-up after a long pause; older hours
	// need a manual run with an explicit start hour.
	catchUpCap = 14 * 24 * time.Hour
	// receiverMaxAge is the age past which the receiver refuses a bucket.
	receiverMaxAge = 400 * 24 * time.Hour
)

var (
	// ErrFromInFuture rejects a manual start hour after the current hour.
	ErrFromInFuture = errors.New("the start hour is in the future")
	// ErrFromTooOld rejects a manual start hour the receiver would refuse.
	ErrFromTooOld = errors.New("the start hour is 400 days old or older; the receiver refuses such hours")
	// ErrMalformedLatestBucket reports a receiver cursor that is not an hour.
	ErrMalformedLatestBucket = errors.New("the receiver returned a malformed latest bucket")
)

// floorToHour returns the start of the UTC hour containing t.
func floorToHour(t time.Time) time.Time {
	return t.UTC().Truncate(time.Hour)
}

// formatBucket renders the start of t's UTC hour as `2026-11-29T11:00:00Z`,
// the bucket form the receiver stores.
func formatBucket(t time.Time) string {
	return floorToHour(t).Format("2006-01-02T15:00:00Z")
}

// hourBucketPattern is the accepted spelling of an hour instant: two-digit
// fields, minutes required, seconds optional with a fraction of zeros only
// (an hour start has no other), and `Z` or a `±hh:mm` offset below 24:00.
// It is checked before time.Parse, which is laxer: it takes a one-digit hour
// and a comma before the fraction, drops fraction digits past the ninth (so
// 12:00:00.0000000001 would read as 12:00) and adds offset hour 24 or minute
// 60 up (so +00:60 would read as +01:00).
var hourBucketPattern = regexp.MustCompile(
	`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2}(?:\.0+)?)?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$`)

// hourBucketLayouts parse the forms hourBucketPattern admits: with seconds
// (and a fraction) or with minutes only.
var hourBucketLayouts = []string{time.RFC3339, "2006-01-02T15:04Z07:00"}

// parseHourBucket parses an ISO instant spelled as hourBucketPattern allows
// that falls exactly on a UTC hour. Impossible calendar values (February 30,
// hour 24) are rejected.
func parseHourBucket(value string) (time.Time, bool) {
	if !hourBucketPattern.MatchString(value) {
		return time.Time{}, false
	}
	for _, layout := range hourBucketLayouts {
		if t, err := time.Parse(layout, value); err == nil {
			t = t.UTC()
			return t, t.Equal(floorToHour(t))
		}
	}
	return time.Time{}, false
}

// earliestAcceptedHour is the oldest hour the receiver still accepts at now:
// it refuses an hour 400 days old or older.
func earliestAcceptedHour(now time.Time) time.Time {
	return floorToHour(now).Add(-receiverMaxAge + time.Hour)
}

// bucketPlan is the set of hours one run sends.
type bucketPlan struct {
	// buckets are hour starts in UTC, oldest first, up to the current hour.
	buckets []time.Time
	// firstSkipped is the oldest hour the catch-up cap left out, or nil.
	firstSkipped *time.Time
	// keepCursor is set when a manual start hour lies after the first hour a
	// scheduled run would send again, lookback hours before the receiver's
	// cursor (or the oldest hour the receiver accepts, when that is later).
	// Those hours, the cursor's own included, may still miss usage
	// that arrived after they were read, so the run must send no checkpoint:
	// a checkpoint would move the cursor, and with it every later run's
	// lookback, past them.
	keepCursor bool
}

// planBuckets decides which hours a run sends.
//
//   - from (an hour start) overrides the start entirely and is not capped; it
//     must not be after the current hour nor 400 days old or older. When it
//     starts after latestBucket - lookback, or after the oldest accepted hour
//     when that is later, (or the cursor is malformed, so where the receiver
//     stands is unknown), keepCursor is set so the run leaves the cursor in
//     place, and scheduled runs still send the hours from
//     latestBucket - lookback on.
//   - Otherwise start = min(nowHour - lookback, latestBucket - lookback), or
//     nowHour - lookback without a cursor, but never earlier than
//     nowHour - 14 days. When the cap cut the range, firstSkipped names the
//     oldest hour that was not sent so it can be backfilled with from. A
//     malformed cursor is an error.
//
// latestBucket is the receiver's cursor; nil means the receiver has none.
func planBuckets(now time.Time, latestBucket *string, from *time.Time) (bucketPlan, error) {
	nowHour := floorToHour(now)
	var plan bucketPlan
	var start time.Time

	var latest time.Time
	latestOK := false
	if latestBucket != nil {
		latest, latestOK = parseHourBucket(*latestBucket)
	}

	if from != nil {
		f := from.UTC()
		if f.After(nowHour) {
			return bucketPlan{}, ErrFromInFuture
		}
		if !f.After(nowHour.Add(-receiverMaxAge)) {
			return bucketPlan{}, ErrFromTooOld
		}
		start = floorToHour(f)
		if latestBucket != nil {
			// Hours the receiver no longer accepts cannot be sent again by any
			// run, so a start at the oldest accepted hour covers a cursor whose
			// lookback reaches past it.
			resend := latest.Add(-lookback)
			if earliest := earliestAcceptedHour(now); resend.Before(earliest) {
				resend = earliest
			}
			plan.keepCursor = !latestOK || start.After(resend)
		}
	} else {
		if latestBucket != nil && !latestOK {
			return bucketPlan{}, ErrMalformedLatestBucket
		}
		wanted := nowHour.Add(-lookback)
		if latestOK {
			if byCursor := latest.Add(-lookback); byCursor.Before(wanted) {
				wanted = byCursor
			}
		}
		limit := nowHour.Add(-catchUpCap)
		if wanted.Before(limit) {
			start = limit
			skipped := wanted
			plan.firstSkipped = &skipped
		} else {
			start = wanted
		}
	}

	for t := start; !t.After(nowHour); t = t.Add(time.Hour) {
		plan.buckets = append(plan.buckets, t)
	}
	return plan, nil
}
