package usageexport

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/monitoring"
)

const (
	// maxModelIDUnits is the receiver's model id limit in UTF-16 code units
	// (JavaScript string length).
	maxModelIDUnits = 200
	// modelIDHashLength is the number of hex characters of the SHA-256 suffix
	// of a shortened model id.
	modelIDHashLength = 16
	// maxRowCostUSD is the highest cost one upload row may carry.
	maxRowCostUSD = 10000.0
	// maxCounter is the largest counter the receiver accepts
	// (JavaScript Number.MAX_SAFE_INTEGER).
	maxCounter = int64(1)<<53 - 1
	// identityMetricsLimitation is the monitoring service's marker for per-key
	// statistics that are partial because the hour's raw events are gone.
	identityMetricsLimitation = "identity_metrics_require_raw_events"
)

var keyHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// uploadModelRow is one (key, model) row of an hour in the upload contract.
type uploadModelRow struct {
	Model               string  `json:"model"`
	Calls               int64   `json:"calls"`
	FailedCalls         int64   `json:"failedCalls"`
	InputTokens         int64   `json:"inputTokens"`
	OutputTokens        int64   `json:"outputTokens"`
	CachedTokens        int64   `json:"cachedTokens"`
	CacheReadTokens     int64   `json:"cacheReadTokens"`
	CacheCreationTokens int64   `json:"cacheCreationTokens"`
	TotalTokens         int64   `json:"totalTokens"`
	CostUSD             float64 `json:"costUsd"`
}

// uploadKeyEntry groups the model rows of one client key.
type uploadKeyEntry struct {
	KeyHash string           `json:"keyHash"`
	Models  []uploadModelRow `json:"models"`
}

// uploadBucket is one hour of the upload contract. The fields tagged `json:"-"`
// are bookkeeping for the run and never reach the receiver.
type uploadBucket struct {
	Bucket      string           `json:"bucket"`
	GeneratedAt string           `json:"generatedAt,omitempty"`
	Incomplete  bool             `json:"incomplete,omitempty"`
	Keys        []uploadKeyEntry `json:"keys"`

	// ReadAt is when the hour's analytics were read; it becomes GeneratedAt.
	ReadAt time.Time `json:"-"`
	// SkippedKeys counts stat rows without a 64-hex key hash.
	SkippedKeys int `json:"-"`
	// InvalidRows counts (key, model) rows dropped for breaking the contract.
	InvalidRows int `json:"-"`
}

// toUploadModelID returns the id a model is uploaded under. An id above the
// receiver's 200 UTF-16 code units is shortened deterministically to a prefix
// plus `~` and the first 16 hex characters of SHA-256 over the whole id, so
// one long id never fails a run and always maps to the same row. The prefix
// never ends on the first half of a surrogate pair.
func toUploadModelID(model string) string {
	units := utf16.Encode([]rune(model))
	if len(units) <= maxModelIDUnits {
		return model
	}
	// Hash the id as JavaScript would see it: invalid UTF-8 already became
	// U+FFFD when it was decoded to runes.
	sum := sha256.Sum256([]byte(string(utf16.Decode(units))))
	suffix := "~" + hex.EncodeToString(sum[:])[:modelIDHashLength]
	prefix := units[:maxModelIDUnits-len(suffix)]
	if last := prefix[len(prefix)-1]; last >= 0xD800 && last <= 0xDBFF {
		prefix = prefix[:len(prefix)-1]
	}
	return string(utf16.Decode(prefix)) + suffix
}

// toUploadRow converts one model stat to an upload row; ok is false when a
// counter or the cost breaks the upload contract.
func toUploadRow(model string, stat monitoring.AccountModelStatRow) (uploadModelRow, bool) {
	row := uploadModelRow{
		Model:               model,
		Calls:               stat.Calls,
		FailedCalls:         stat.FailureCalls,
		InputTokens:         stat.InputTokens,
		OutputTokens:        stat.OutputTokens,
		CachedTokens:        stat.CachedTokens,
		CacheReadTokens:     stat.CacheReadTokens,
		CacheCreationTokens: stat.CacheCreationTokens,
		TotalTokens:         stat.TotalTokens,
		CostUSD:             stat.Cost,
	}
	return row, row.valid()
}

func (r *uploadModelRow) counters() []*int64 {
	return []*int64{
		&r.Calls, &r.FailedCalls, &r.InputTokens, &r.OutputTokens,
		&r.CachedTokens, &r.CacheReadTokens, &r.CacheCreationTokens, &r.TotalTokens,
	}
}

// valid reports whether every counter is in 0..2^53-1 and the cost is finite
// and in 0..10000.
func (r *uploadModelRow) valid() bool {
	for _, c := range r.counters() {
		if *c < 0 || *c > maxCounter {
			return false
		}
	}
	// The comparison is false for NaN, and +Inf is above the cap.
	return r.CostUSD >= 0 && r.CostUSD <= maxRowCostUSD
}

// add sums another report of the same model into r. Both rows are valid, so
// the int64 sums cannot overflow; the caller re-checks validity.
func (r *uploadModelRow) add(other uploadModelRow) {
	dst, src := r.counters(), other.counters()
	for i := range dst {
		*dst[i] += *src[i]
	}
	r.CostUSD += other.CostUSD
}

// toUploadBucket maps one hour of per-key analytics to an upload bucket.
//
//   - A row whose key hash (trimmed, lowercased) is not 64 hex characters is
//     traffic without a client key: it is skipped and counted.
//   - Rows of one key hash are merged into one key entry; a model reported by
//     several of them is summed.
//   - A (key, model) row with a counter outside 0..2^53-1 or a cost that is not
//     finite or outside 0..10000, also after summing, is dropped and counted;
//     a later report of the same key and model does not bring it back.
//   - A key left without rows is omitted.
//   - incomplete is set when the limitations mark the per-key stats partial;
//     the rows are still returned as lower bounds.
//
// Keys are sorted by key hash and models by upload model id, so equal inputs
// give equal request bodies.
func toUploadBucket(bucket string, stats []monitoring.APIKeyStatRow, limitations []string) uploadBucket {
	out := uploadBucket{
		Bucket:     bucket,
		Incomplete: slices.Contains(limitations, identityMetricsLimitation),
		Keys:       []uploadKeyEntry{},
	}

	type rowKey struct{ keyHash, model string }
	byKey := map[string]map[string]*uploadModelRow{}
	dropped := map[rowKey]bool{}

	for _, stat := range stats {
		keyHash := strings.ToLower(strings.TrimSpace(stat.APIKeyHash))
		if !keyHashPattern.MatchString(keyHash) {
			out.SkippedKeys++
			continue
		}
		rows := byKey[keyHash]
		if rows == nil {
			rows = map[string]*uploadModelRow{}
			byKey[keyHash] = rows
		}
		for _, modelStat := range stat.Models {
			model := toUploadModelID(modelStat.Model)
			id := rowKey{keyHash, model}
			if dropped[id] {
				continue
			}
			row, ok := toUploadRow(model, modelStat)
			if existing := rows[model]; ok && existing != nil {
				existing.add(row)
				ok = existing.valid()
			} else if ok {
				rows[model] = &row
			}
			if !ok {
				delete(rows, model)
				dropped[id] = true
				out.InvalidRows++
			}
		}
	}

	for keyHash, rows := range byKey {
		if len(rows) == 0 {
			continue
		}
		entry := uploadKeyEntry{KeyHash: keyHash, Models: make([]uploadModelRow, 0, len(rows))}
		for _, row := range rows {
			entry.Models = append(entry.Models, *row)
		}
		slices.SortFunc(entry.Models, func(a, b uploadModelRow) int { return strings.Compare(a.Model, b.Model) })
		out.Keys = append(out.Keys, entry)
	}
	slices.SortFunc(out.Keys, func(a, b uploadKeyEntry) int { return strings.Compare(a.KeyHash, b.KeyHash) })
	return out
}
