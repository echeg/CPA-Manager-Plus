package alerting

import (
	"errors"
	"time"
)

const (
	// cpaUnreachableAfter is how long polls must keep failing before
	// cpa_unreachable fires.
	cpaUnreachableAfter = 5 * time.Minute
	// cpaPollFailedError is the error text used for a failure that is not a
	// CPAError, whose text is not known to be free of secrets.
	cpaPollFailedError = "CPA poll failed"
)

// CPAReachability tracks the outcome of CPA polls. While polls fail, the
// service must not apply the poll-based kinds (capacity, forecast) or the
// down detector's removal-based resolution, because their data is stale.
// It is not persisted: after a restart, the outage is timed from the first
// failed poll of the new process.
type CPAReachability struct {
	lastSuccess  time.Time
	firstFailure time.Time
	lastError    string
}

// RecordPoll records the outcome of one poll at now. A nil error is a
// success and ends any outage.
func (r *CPAReachability) RecordPoll(now time.Time, err error) {
	if err == nil {
		r.lastSuccess = now
		r.firstFailure = time.Time{}
		r.lastError = ""
		return
	}
	if r.firstFailure.IsZero() {
		r.firstFailure = now
	}
	r.lastError = safePollError(err)
}

// Failing reports whether the latest poll failed.
func (r *CPAReachability) Failing() bool {
	return !r.firstFailure.IsZero()
}

// LastSuccess is the time of the latest successful poll, zero when none.
func (r *CPAReachability) LastSuccess() time.Time {
	return r.lastSuccess
}

// LastError is the safe text of the latest poll error, empty after a success.
func (r *CPAReachability) LastError() string {
	return r.lastError
}

// Conditions returns a critical cpa_unreachable condition when polls have
// been failing for at least five minutes, counted from the last successful
// poll, or from the first failed poll when none succeeded since the start.
func (r *CPAReachability) Conditions(now time.Time) []Condition {
	if !r.Failing() {
		return nil
	}
	since := r.firstFailure
	if !r.lastSuccess.IsZero() && r.lastSuccess.Before(since) {
		since = r.lastSuccess
	}
	if now.Sub(since) < cpaUnreachableAfter {
		return nil
	}
	data := AlertData{LastError: r.lastError}
	if !r.lastSuccess.IsZero() {
		data.LastPollAtMS = r.lastSuccess.UnixMilli()
	}
	return []Condition{{
		Key:      KindCPAUnreachable,
		Kind:     KindCPAUnreachable,
		Severity: SeverityCritical,
		Data:     data,
	}}
}

// safePollError keeps only the allowlisted text of a CPAError (method, path,
// status or a fixed reason); any other error is reduced to a fixed text.
func safePollError(err error) string {
	var cpaErr *CPAError
	if errors.As(err, &cpaErr) {
		return cpaErr.Error()
	}
	return cpaPollFailedError
}
