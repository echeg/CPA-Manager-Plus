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
	lastSuccess time.Time
	// outageStart is what the current outage is timed from; zero while the
	// latest poll succeeded.
	outageStart time.Time
	// paused is set while polling is paused (alerts off or no connection).
	paused    bool
	lastError string
}

// RecordPoll records the outcome of one poll at now. A nil error is a
// success and ends any outage. A failure starts the outage at the last
// successful poll, or at itself when none preceded it since the start or
// since polling resumed after a pause: time without polls is no outage.
func (r *CPAReachability) RecordPoll(now time.Time, err error) {
	if err == nil {
		r.lastSuccess = now
		r.outageStart = time.Time{}
		r.paused = false
		r.lastError = ""
		return
	}
	switch {
	case r.paused:
		r.outageStart = now
	case r.outageStart.IsZero():
		r.outageStart = now
		if !r.lastSuccess.IsZero() && r.lastSuccess.Before(now) {
			r.outageStart = r.lastSuccess
		}
	}
	r.paused = false
	r.lastError = safePollError(err)
}

// Pause records that polling stopped. The next failed poll times the outage
// from itself, so the paused time does not count towards cpa_unreachable.
func (r *CPAReachability) Pause() {
	r.paused = true
}

// Failing reports whether the latest poll failed.
func (r *CPAReachability) Failing() bool {
	return !r.outageStart.IsZero()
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
// been failing for at least five minutes, timed as RecordPoll describes.
func (r *CPAReachability) Conditions(now time.Time) []Condition {
	if !r.Failing() {
		return nil
	}
	if now.Sub(r.outageStart) < cpaUnreachableAfter {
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
