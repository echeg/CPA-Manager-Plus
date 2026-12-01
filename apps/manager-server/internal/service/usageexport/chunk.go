package usageexport

import "time"

// maxRowsPerUpload is the receiver's limit of model rows per request. It also
// bounds the bucket and key entries, since every entry carries at least one row
// or, for an idle hour, is not sent at all.
const maxRowsPerUpload = 200

// generatedAtLayout renders an instant as JavaScript's toISOString does.
const generatedAtLayout = "2006-01-02T15:04:05.000Z"

// uploadRequest is one POST body of the upload contract. Source and
// GeneratedAt are filled by the run; the fields tagged `json:"-"` are
// bookkeeping and never reach the receiver.
type uploadRequest struct {
	Source      string         `json:"source"`
	GeneratedAt string         `json:"generatedAt"`
	Checkpoint  string         `json:"checkpoint,omitempty"`
	Buckets     []uploadBucket `json:"buckets"`

	// RowCount is the number of model rows in Buckets.
	RowCount int `json:"-"`
	// checkpointReadAt is the read time of the Checkpoint hour; it dates a
	// request that carries no bucket entries.
	checkpointReadAt time.Time
}

// formatGeneratedAt renders t in UTC with milliseconds, the receiver's
// generatedAt form.
func formatGeneratedAt(t time.Time) string {
	return t.UTC().Format(generatedAtLayout)
}

// chunkUploads splits buckets (oldest first, idle ones included) into upload
// requests of at most 200 rows and hands them to emit in order, one at a
// time, so a long backfill is never held in memory a second time as
// requests. It stops at the first error emit returns and returns it.
//
//   - An hour with more rows than fit is split across requests; consecutive
//     rows of one key inside one request entry share a key entry.
//   - A request carries Checkpoint only when it completes at least one bucket,
//     and then names the latest bucket it completed. Every earlier bucket was
//     completed by it or by an earlier request, since requests are sent in
//     order and a failed one stops the run.
//   - An idle hour completes immediately, so a run over idle hours only sends
//     one request without buckets that moves the checkpoint.
//   - GeneratedAt, Incomplete and ReadAt of an hour are copied onto every
//     request entry of that hour.
func chunkUploads(buckets []uploadBucket, emit func(uploadRequest) error) error {
	current := uploadRequest{Buckets: []uploadBucket{}}

	flush := func() error {
		request := current
		current = uploadRequest{Buckets: []uploadBucket{}}
		return emit(request)
	}

	type flatRow struct {
		keyHash string
		row     uploadModelRow
	}

	for _, bucket := range buckets {
		var rows []flatRow
		for _, key := range bucket.Keys {
			for _, row := range key.Models {
				rows = append(rows, flatRow{key.KeyHash, row})
			}
		}

		for index := 0; index < len(rows); {
			if current.RowCount == maxRowsPerUpload {
				if err := flush(); err != nil {
					return err
				}
			}
			take := min(maxRowsPerUpload-current.RowCount, len(rows)-index)
			entry := bucket
			entry.Keys = []uploadKeyEntry{}
			for _, r := range rows[index : index+take] {
				if n := len(entry.Keys); n > 0 && entry.Keys[n-1].KeyHash == r.keyHash {
					entry.Keys[n-1].Models = append(entry.Keys[n-1].Models, r.row)
				} else {
					entry.Keys = append(entry.Keys, uploadKeyEntry{KeyHash: r.keyHash, Models: []uploadModelRow{r.row}})
				}
			}
			current.Buckets = append(current.Buckets, entry)
			current.RowCount += take
			index += take
		}

		current.Checkpoint = bucket.Bucket
		current.checkpointReadAt = bucket.ReadAt
	}

	// A request with rows or a checkpoint is still unsent.
	if current.RowCount > 0 || current.Checkpoint != "" {
		return flush()
	}
	return nil
}

// requestGeneratedAt is the top-level generatedAt of a request: the earliest
// read time among its bucket entries; for a request without dated entries
// (one that only moves the checkpoint over idle hours), the read time of its
// checkpoint hour; else fallback.
//
// It is never one stamp for the whole run: the receiver skips an hour older
// than the snapshot it holds, so a stamp earlier than an hour's real read
// would let an older concurrent read win, and a later one would claim a
// freshness the hour lacks. Each entry also carries its own generatedAt, so
// this only dates an entry without one.
func requestGeneratedAt(request uploadRequest, fallback time.Time) string {
	var earliest time.Time
	for _, entry := range request.Buckets {
		if entry.ReadAt.IsZero() {
			continue
		}
		if earliest.IsZero() || entry.ReadAt.Before(earliest) {
			earliest = entry.ReadAt
		}
	}
	if earliest.IsZero() && request.Checkpoint != "" {
		earliest = request.checkpointReadAt
	}
	if earliest.IsZero() {
		earliest = fallback
	}
	return formatGeneratedAt(earliest)
}
