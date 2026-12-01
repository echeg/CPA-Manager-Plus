package usageexport

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

var chunkBase = time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)

// testKeyHash returns a distinct valid 64-hex key hash for i.
func testKeyHash(i int) string {
	return fmt.Sprintf("%064x", i+1)
}

// testBucket builds the mapped hour `hour` hours after chunkBase, read one
// minute after the hour ends, with rowsPerKey[i] model rows under key i.
func testBucket(hour int, rowsPerKey ...int) uploadBucket {
	start := chunkBase.Add(time.Duration(hour) * time.Hour)
	readAt := start.Add(61 * time.Minute)
	b := uploadBucket{
		Bucket:      formatBucket(start),
		GeneratedAt: formatGeneratedAt(readAt),
		ReadAt:      readAt,
		Keys:        []uploadKeyEntry{},
	}
	for k, n := range rowsPerKey {
		entry := uploadKeyEntry{KeyHash: testKeyHash(k)}
		for m := range n {
			entry.Models = append(entry.Models, uploadModelRow{Model: fmt.Sprintf("model-%03d", m), Calls: 1, TotalTokens: 10, CostUSD: 0.01})
		}
		b.Keys = append(b.Keys, entry)
	}
	return b
}

func rowsOf(b uploadBucket) int {
	n := 0
	for _, k := range b.Keys {
		n += len(k.Models)
	}
	return n
}

type requestShape struct {
	checkpoint string
	rows       int
	buckets    []string
}

func shapeOf(requests []uploadRequest) []requestShape {
	out := make([]requestShape, 0, len(requests))
	for _, r := range requests {
		s := requestShape{checkpoint: r.Checkpoint, rows: r.RowCount, buckets: []string{}}
		total := 0
		for _, b := range r.Buckets {
			s.buckets = append(s.buckets, b.Bucket)
			total += rowsOf(b)
		}
		if total != r.RowCount {
			panic(fmt.Sprintf("RowCount %d does not match %d rows", r.RowCount, total))
		}
		out = append(out, s)
	}
	return out
}

func assertShapes(t *testing.T, got []uploadRequest, want []requestShape) {
	t.Helper()
	shapes := shapeOf(got)
	if len(shapes) != len(want) {
		t.Fatalf("got %d requests %+v, want %d %+v", len(shapes), shapes, len(want), want)
	}
	for i := range want {
		g, w := shapes[i], want[i]
		if g.checkpoint != w.checkpoint || g.rows != w.rows || strings.Join(g.buckets, ",") != strings.Join(w.buckets, ",") {
			t.Fatalf("request %d = %+v, want %+v", i, g, w)
		}
	}
}

func hourName(hour int) string {
	return formatBucket(chunkBase.Add(time.Duration(hour) * time.Hour))
}

func TestChunkUploadsSplitsAnOversizedHour(t *testing.T) {
	// 450 rows: key 0 with 300 models, key 1 with 150 models.
	b := testBucket(0, 300, 150)
	b.Incomplete = true
	got := collectUploads([]uploadBucket{b})
	h := hourName(0)
	assertShapes(t, got, []requestShape{
		{checkpoint: "", rows: 200, buckets: []string{h}},
		{checkpoint: "", rows: 200, buckets: []string{h}},
		{checkpoint: h, rows: 50, buckets: []string{h}},
	})
	for i, r := range got {
		entry := r.Buckets[0]
		if entry.GeneratedAt != b.GeneratedAt || !entry.Incomplete || !entry.ReadAt.Equal(b.ReadAt) {
			t.Fatalf("request %d entry lost the hour's generatedAt/incomplete/readAt: %+v", i, entry)
		}
	}
	// The second request holds key 0's last 100 rows and key 1's first 100.
	keys := got[1].Buckets[0].Keys
	if len(keys) != 2 || keys[0].KeyHash != testKeyHash(0) || len(keys[0].Models) != 100 ||
		keys[1].KeyHash != testKeyHash(1) || len(keys[1].Models) != 100 {
		t.Fatalf("unexpected split keys: %d entries", len(keys))
	}
	if keys[0].Models[0].Model != "model-200" || keys[1].Models[0].Model != "model-000" {
		t.Fatalf("rows out of order: %q, %q", keys[0].Models[0].Model, keys[1].Models[0].Model)
	}
}

func TestChunkUploadsPacksSmallHours(t *testing.T) {
	// Ten hours of 45 rows each = 450 rows. Request 1: hours 0..3 (180) and 20
	// rows of hour 4, checkpoint hour 3. Request 2: the last 25 rows of hour 4,
	// hours 5..7 (135) and 40 rows of hour 8, checkpoint hour 7. Request 3: the
	// last 5 rows of hour 8 and hour 9, checkpoint hour 9.
	var buckets []uploadBucket
	for h := range 10 {
		buckets = append(buckets, testBucket(h, 45))
	}
	got := collectUploads(buckets)
	assertShapes(t, got, []requestShape{
		{checkpoint: hourName(3), rows: 200, buckets: []string{hourName(0), hourName(1), hourName(2), hourName(3), hourName(4)}},
		{checkpoint: hourName(7), rows: 200, buckets: []string{hourName(4), hourName(5), hourName(6), hourName(7), hourName(8)}},
		{checkpoint: hourName(9), rows: 50, buckets: []string{hourName(8), hourName(9)}},
	})
}

func TestChunkUploadsIdleHoursOnly(t *testing.T) {
	var buckets []uploadBucket
	for h := range 7 {
		buckets = append(buckets, testBucket(h))
	}
	got := collectUploads(buckets)
	assertShapes(t, got, []requestShape{{checkpoint: hourName(6), rows: 0, buckets: []string{}}})
	if got[0].Buckets == nil {
		t.Fatal("buckets must be an empty slice, not nil, so it marshals as []")
	}
	if !got[0].checkpointReadAt.Equal(buckets[6].ReadAt) {
		t.Fatalf("checkpoint read time = %v, want %v", got[0].checkpointReadAt, buckets[6].ReadAt)
	}
}

func TestChunkUploadsIdleHoursAfterRows(t *testing.T) {
	// Idle hours complete at once in the request that is still open.
	got := collectUploads([]uploadBucket{testBucket(0, 200), testBucket(1), testBucket(2)})
	assertShapes(t, got, []requestShape{{checkpoint: hourName(2), rows: 200, buckets: []string{hourName(0)}}})
}

// collectUploads gathers every request chunkUploads emits.
func collectUploads(buckets []uploadBucket) []uploadRequest {
	var requests []uploadRequest
	_ = chunkUploads(buckets, func(request uploadRequest) error {
		requests = append(requests, request)
		return nil
	})
	return requests
}

func TestChunkUploadsStopsAtTheFirstEmitError(t *testing.T) {
	boom := errors.New("upload failed")
	calls := 0
	err := chunkUploads([]uploadBucket{testBucket(0, 450), testBucket(1, 10)}, func(uploadRequest) error {
		calls++
		return boom
	})
	if !errors.Is(err, boom) || calls != 1 {
		t.Fatalf("err = %v after %d emits, want the emit error after 1", err, calls)
	}
}

func TestChunkUploadsNoBuckets(t *testing.T) {
	if got := collectUploads(nil); len(got) != 0 {
		t.Fatalf("got %d requests for no buckets", len(got))
	}
}

func TestChunkUploadsKeepsConsecutiveRowsOfOneKeyTogether(t *testing.T) {
	got := collectUploads([]uploadBucket{testBucket(0, 3, 2, 4)})
	if len(got) != 1 || len(got[0].Buckets) != 1 {
		t.Fatalf("unexpected requests: %+v", shapeOf(got))
	}
	keys := got[0].Buckets[0].Keys
	if len(keys) != 3 {
		t.Fatalf("got %d key entries, want 3", len(keys))
	}
	for i, want := range []int{3, 2, 4} {
		if keys[i].KeyHash != testKeyHash(i) || len(keys[i].Models) != want {
			t.Fatalf("key %d = %s with %d rows, want %s with %d", i, keys[i].KeyHash, len(keys[i].Models), testKeyHash(i), want)
		}
	}
}

func TestChunkUploadsDoesNotAliasInput(t *testing.T) {
	in := testBucket(0, 2)
	got := collectUploads([]uploadBucket{in})
	got[0].Buckets[0].Keys[0].Models[0].Calls = 99
	if in.Keys[0].Models[0].Calls != 1 {
		t.Fatal("chunked entries share rows with the input")
	}
}

func TestRequestGeneratedAt(t *testing.T) {
	fallback := time.Date(2026, 11, 30, 9, 30, 0, 123_456_789, time.UTC)
	early := chunkBase.Add(90*time.Minute + 250*time.Millisecond)
	late := chunkBase.Add(5 * time.Hour)
	local := time.FixedZone("UTC+3", 3*3600)

	cases := []struct {
		name    string
		request uploadRequest
		want    string
	}{
		{
			name: "earliest of several buckets",
			request: uploadRequest{Buckets: []uploadBucket{
				{Bucket: hourName(4), ReadAt: late},
				{Bucket: hourName(0), ReadAt: early.In(local)},
				{Bucket: hourName(1)},
			}},
			want: "2026-11-29T01:30:00.250Z",
		},
		{
			name:    "checkpoint only",
			request: uploadRequest{Buckets: []uploadBucket{}, Checkpoint: hourName(6), checkpointReadAt: late},
			want:    "2026-11-29T05:00:00.000Z",
		},
		{
			name:    "fallback without buckets or checkpoint",
			request: uploadRequest{Buckets: []uploadBucket{}},
			want:    "2026-11-30T09:30:00.123Z",
		},
		{
			name:    "fallback when nothing is dated",
			request: uploadRequest{Buckets: []uploadBucket{{Bucket: hourName(0)}}},
			want:    "2026-11-30T09:30:00.123Z",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := requestGeneratedAt(tc.request, fallback); got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

// Test-only mirror of the receiver's strict upload schema, written from the
// contract rather than the production types.
type contractModel struct {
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

type contractKey struct {
	KeyHash string          `json:"keyHash"`
	Models  []contractModel `json:"models"`
}

type contractBucket struct {
	Bucket      string        `json:"bucket"`
	GeneratedAt *string       `json:"generatedAt"`
	Incomplete  *bool         `json:"incomplete"`
	Keys        []contractKey `json:"keys"`
}

type contractRequest struct {
	Source      string           `json:"source"`
	GeneratedAt string           `json:"generatedAt"`
	Checkpoint  *string          `json:"checkpoint"`
	Buckets     []contractBucket `json:"buckets"`
}

var generatedAtPattern = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`)

func TestChunkUploadsContract(t *testing.T) {
	// A mix: idle hours, an oversized incomplete hour, many keys with one row
	// each (more than 200 key entries in total), and small hours.
	buckets := []uploadBucket{testBucket(0), testBucket(1, 7, 3)}
	big := testBucket(2, 250, 180, 5)
	big.Incomplete = true
	buckets = append(buckets, big)
	manyKeys := make([]int, 230)
	for i := range manyKeys {
		manyKeys[i] = 1
	}
	buckets = append(buckets, testBucket(3, manyKeys...), testBucket(4), testBucket(5, 1), testBucket(6))
	fallback := chunkBase.Add(10 * time.Hour)

	requests := collectUploads(buckets)
	if len(requests) < 3 {
		t.Fatalf("expected several requests, got %d", len(requests))
	}
	totalRows := 0
	for i := range requests {
		requests[i].Source = "cpa-main"
		requests[i].GeneratedAt = requestGeneratedAt(requests[i], fallback)
		raw, err := json.Marshal(requests[i])
		if err != nil {
			t.Fatalf("marshal request %d: %v", i, err)
		}

		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		var body contractRequest
		if err := dec.Decode(&body); err != nil {
			t.Fatalf("request %d breaks the contract: %v\n%s", i, err, raw)
		}

		if body.Source != "cpa-main" || !generatedAtPattern.MatchString(body.GeneratedAt) {
			t.Fatalf("request %d: bad source or generatedAt %q", i, body.GeneratedAt)
		}
		if body.Buckets == nil {
			t.Fatalf("request %d: buckets is null", i)
		}
		if requests[i].Checkpoint == "" {
			if body.Checkpoint != nil || bytes.Contains(raw, []byte(`"checkpoint"`)) {
				t.Fatalf("request %d: checkpoint present while unset", i)
			}
		} else if body.Checkpoint == nil || *body.Checkpoint != requests[i].Checkpoint {
			t.Fatalf("request %d: checkpoint %v, want %s", i, body.Checkpoint, requests[i].Checkpoint)
		}

		rows, keyEntries := 0, 0
		seen := map[string]bool{}
		hasIncomplete := false
		for _, b := range body.Buckets {
			if b.GeneratedAt == nil || !generatedAtPattern.MatchString(*b.GeneratedAt) {
				t.Fatalf("request %d bucket %s: bad generatedAt %v", i, b.Bucket, b.GeneratedAt)
			}
			if b.Incomplete != nil {
				if !*b.Incomplete {
					t.Fatalf("request %d bucket %s: incomplete sent as false", i, b.Bucket)
				}
				hasIncomplete = true
			}
			if b.Keys == nil {
				t.Fatalf("request %d bucket %s: keys is null", i, b.Bucket)
			}
			keyEntries += len(b.Keys)
			for _, k := range b.Keys {
				for _, m := range k.Models {
					id := b.Bucket + "|" + k.KeyHash + "|" + m.Model
					if seen[id] {
						t.Fatalf("request %d: duplicate row %s", i, id)
					}
					seen[id] = true
					rows++
				}
			}
		}
		if !hasIncomplete && bytes.Contains(raw, []byte(`"incomplete"`)) {
			t.Fatalf("request %d: incomplete present while unset", i)
		}
		if rows > 200 || len(body.Buckets) > 200 || keyEntries > 200 {
			t.Fatalf("request %d: %d rows, %d buckets, %d key entries", i, rows, len(body.Buckets), keyEntries)
		}
		if rows != requests[i].RowCount {
			t.Fatalf("request %d: decoded %d rows, RowCount %d", i, rows, requests[i].RowCount)
		}
		totalRows += rows
	}

	want := 0
	for _, b := range buckets {
		want += rowsOf(b)
	}
	if totalRows != want {
		t.Fatalf("sent %d rows, want %d", totalRows, want)
	}
	if last := requests[len(requests)-1]; last.Checkpoint != hourName(6) {
		t.Fatalf("last checkpoint = %q, want %s", last.Checkpoint, hourName(6))
	}
}
