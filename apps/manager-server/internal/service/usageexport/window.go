// Package usageexport uploads the hourly usage of every client API key to an
// external billing receiver (the gateway-usage contract). It is a
// one-to-one port of the receiver's reference Node exporter.
package usageexport

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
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

var hourBucketPattern = regexp.MustCompile(
	`^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2})(?:\.(\d+))?)?(Z|([+-])(\d{2}):(\d{2}))$`,
)

// parseHourBucket parses an ISO instant with a `Z` or `±hh:mm` designator that
// falls exactly on a UTC hour. Minutes are required; seconds and a fraction are
// optional. Impossible calendar values (February 30, hour 24) are rejected.
func parseHourBucket(value string) (time.Time, bool) {
	m := hourBucketPattern.FindStringSubmatch(value)
	if m == nil {
		return time.Time{}, false
	}
	num := func(s string) int {
		n, _ := strconv.Atoi(s) // the pattern guarantees digits
		return n
	}
	year, month, day := num(m[1]), num(m[2]), num(m[3])
	hour, minute, second := num(m[4]), num(m[5]), 0
	if m[6] != "" {
		second = num(m[6])
	}
	if strings.Trim(m[7], "0") != "" {
		return time.Time{}, false // a non-zero fraction is never hour-aligned
	}
	if month < 1 || month > 12 || day < 1 || hour > 23 || minute > 59 || second > 59 {
		return time.Time{}, false
	}
	zone := time.UTC
	if m[8] != "Z" {
		offHour, offMinute := num(m[10]), num(m[11])
		if offHour > 23 || offMinute > 59 {
			return time.Time{}, false
		}
		offset := offHour*3600 + offMinute*60
		if m[9] == "-" {
			offset = -offset
		}
		zone = time.FixedZone("", offset)
	}
	t := time.Date(year, time.Month(month), day, hour, minute, second, 0, zone)
	if t.Day() != day {
		return time.Time{}, false // time.Date normalised an impossible day
	}
	t = t.UTC()
	if !t.Equal(floorToHour(t)) {
		return time.Time{}, false
	}
	return t, true
}

// bucketPlan is the set of hours one run sends.
type bucketPlan struct {
	// buckets are hour starts in UTC, oldest first, up to the current hour.
	buckets []time.Time
	// firstSkipped is the oldest hour the catch-up cap left out, or nil.
	firstSkipped *time.Time
}

// planBuckets decides which hours a run sends.
//
//   - from (an hour start) overrides the start entirely and is not capped; it
//     must not be after the current hour nor 400 days old or older.
//   - Otherwise start = min(nowHour - lookback, latestBucket - lookback), or
//     nowHour - lookback without a cursor, but never earlier than
//     nowHour - 14 days. When the cap cut the range, firstSkipped names the
//     oldest hour that was not sent so it can be backfilled with from.
//
// latestBucket is the receiver's cursor; nil means the receiver has none.
func planBuckets(now time.Time, latestBucket *string, from *time.Time) (bucketPlan, error) {
	nowHour := floorToHour(now)
	var plan bucketPlan
	var start time.Time

	if from != nil {
		f := from.UTC()
		if f.After(nowHour) {
			return bucketPlan{}, ErrFromInFuture
		}
		if !f.After(nowHour.Add(-receiverMaxAge)) {
			return bucketPlan{}, ErrFromTooOld
		}
		start = floorToHour(f)
	} else {
		wanted := nowHour.Add(-lookback)
		if latestBucket != nil {
			latest, ok := parseHourBucket(*latestBucket)
			if !ok {
				return bucketPlan{}, ErrMalformedLatestBucket
			}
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
