package usageexport

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/monitoring"
)

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

func TestToUploadModelIDGolden(t *testing.T) {
	cases := []struct {
		name        string
		in          string
		unitsIn     int
		prefixUnits int // 0 means unchanged
		suffix      string
		unitsOut    int
	}{
		{"ascii at limit", strings.Repeat("a", 200), 200, 0, "", 200},
		{"ascii one above", strings.Repeat("a", 201), 201, 183, "~a92efd82109373e5", 200},
		{"ascii long", "m" + strings.Repeat("a", 250), 251, 183, "~390cf2d51678c148", 200},
		{"cjk", strings.Repeat("模", 210), 210, 183, "~c6c45459da0ed01b", 200},
		{"astral drops high surrogate", strings.Repeat("😀", 105), 210, 182, "~c6d6e09ac8f42789", 199},
		{"astral aligned", "a" + strings.Repeat("😀", 105), 211, 183, "~05cefc315241fe78", 200},
		{"mixed", "claude-" + strings.Repeat("é", 100) + strings.Repeat("😀", 60), 227, 183, "~89c26e0558438902", 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := utf16Len(tc.in); got != tc.unitsIn {
				t.Fatalf("input has %d units, want %d", got, tc.unitsIn)
			}
			got := toUploadModelID(tc.in)
			if got2 := toUploadModelID(tc.in); got2 != got {
				t.Fatalf("not deterministic: %q vs %q", got, got2)
			}
			if utf16Len(got) != tc.unitsOut {
				t.Fatalf("output has %d units, want %d", utf16Len(got), tc.unitsOut)
			}
			if tc.prefixUnits == 0 {
				if got != tc.in {
					t.Fatalf("id at the limit changed: %q", got)
				}
				return
			}
			if !strings.HasSuffix(got, tc.suffix) {
				t.Fatalf("suffix of %q, want %q", got, tc.suffix)
			}
			wantPrefix := string(utf16.Decode(utf16.Encode([]rune(tc.in))[:tc.prefixUnits]))
			if prefix := strings.TrimSuffix(got, tc.suffix); prefix != wantPrefix {
				t.Fatalf("prefix %q, want the first %d units %q", prefix, tc.prefixUnits, wantPrefix)
			}
		})
	}
}

func TestToUploadModelIDShortAndSpecial(t *testing.T) {
	for _, in := range []string{"", "-", "claude-fable-5-2", "模型", "😀"} {
		if got := toUploadModelID(in); got != in {
			t.Errorf("toUploadModelID(%q) = %q, want unchanged", in, got)
		}
	}
}

func hashOf(c byte) string { return strings.Repeat(string(c), 64) }

func model(name string, calls int64, cost float64) monitoring.AccountModelStatRow {
	return monitoring.AccountModelStatRow{
		Model: name, Calls: calls, FailureCalls: 1, InputTokens: 100 * calls, OutputTokens: 10 * calls,
		CachedTokens: 2, CacheReadTokens: 3, CacheCreationTokens: 4, TotalTokens: 110 * calls, Cost: cost,
	}
}

func row(name string, calls int64, cost float64) uploadModelRow {
	return uploadModelRow{
		Model: name, Calls: calls, FailedCalls: 1, InputTokens: 100 * calls, OutputTokens: 10 * calls,
		CachedTokens: 2, CacheReadTokens: 3, CacheCreationTokens: 4, TotalTokens: 110 * calls, CostUSD: cost,
	}
}

func keyStat(hash string, models ...monitoring.AccountModelStatRow) monitoring.APIKeyStatRow {
	return monitoring.APIKeyStatRow{APIKeyHash: hash, Models: models}
}

func TestToUploadBucket(t *testing.T) {
	const bucket = "2026-11-29T11:00:00Z"
	bad := func(mut func(*monitoring.AccountModelStatRow)) monitoring.AccountModelStatRow {
		m := model("bad", 1, 0.5)
		mut(&m)
		return m
	}
	cases := []struct {
		name        string
		stats       []monitoring.APIKeyStatRow
		limitations []string
		wantKeys    []uploadKeyEntry
		skipped     int
		invalid     int
		incomplete  bool
	}{
		{
			name:     "several models of one key",
			stats:    []monitoring.APIKeyStatRow{keyStat(hashOf('a'), model("m2", 2, 0.2), model("m1", 1, 0.1))},
			wantKeys: []uploadKeyEntry{{KeyHash: hashOf('a'), Models: []uploadModelRow{row("m1", 1, 0.1), row("m2", 2, 0.2)}}},
		},
		{
			name: "two rows of one key hash sharing a model are summed",
			stats: []monitoring.APIKeyStatRow{
				keyStat(hashOf('a'), model("m1", 1, 0.25)),
				keyStat(" "+strings.ToUpper(hashOf('a'))+" ", model("m1", 2, 0.5), model("m2", 1, 0.1)),
			},
			wantKeys: []uploadKeyEntry{{KeyHash: hashOf('a'), Models: []uploadModelRow{
				{Model: "m1", Calls: 3, FailedCalls: 2, InputTokens: 300, OutputTokens: 30, CachedTokens: 4,
					CacheReadTokens: 6, CacheCreationTokens: 8, TotalTokens: 330, CostUSD: 0.75},
				row("m2", 1, 0.1),
			}}},
		},
		{
			name:     "the dash model is sent as is",
			stats:    []monitoring.APIKeyStatRow{keyStat(hashOf('b'), model("-", 1, 0))},
			wantKeys: []uploadKeyEntry{{KeyHash: hashOf('b'), Models: []uploadModelRow{row("-", 1, 0)}}},
		},
		{
			name:  "long model id is shortened",
			stats: []monitoring.APIKeyStatRow{keyStat(hashOf('b'), model(strings.Repeat("a", 201), 1, 0))},
			wantKeys: []uploadKeyEntry{{KeyHash: hashOf('b'), Models: []uploadModelRow{
				row(strings.Repeat("a", 183)+"~a92efd82109373e5", 1, 0),
			}}},
		},
		{
			name: "invalid hash skipped",
			stats: []monitoring.APIKeyStatRow{
				keyStat("", model("m1", 1, 0.1)),
				keyStat("not-a-hash", model("m1", 1, 0.1)),
				keyStat(strings.Repeat("g", 64), model("m1", 1, 0.1)),
				keyStat(hashOf('a')[:63], model("m1", 1, 0.1)),
				keyStat(hashOf('c'), model("m1", 1, 0.1)),
			},
			wantKeys: []uploadKeyEntry{{KeyHash: hashOf('c'), Models: []uploadModelRow{row("m1", 1, 0.1)}}},
			skipped:  4,
		},
		{name: "no stats is an idle hour", wantKeys: []uploadKeyEntry{}},
		{
			name:        "incomplete flag kept with rows",
			stats:       []monitoring.APIKeyStatRow{keyStat(hashOf('a'), model("m1", 1, 0.1))},
			limitations: []string{"other", identityMetricsLimitation},
			wantKeys:    []uploadKeyEntry{{KeyHash: hashOf('a'), Models: []uploadModelRow{row("m1", 1, 0.1)}}},
			incomplete:  true,
		},
		{
			name:        "unrelated limitation is not incomplete",
			limitations: []string{"something_else"},
			wantKeys:    []uploadKeyEntry{},
		},
		{
			name: "invalid cost and counter variants dropped, rest kept",
			stats: []monitoring.APIKeyStatRow{
				keyStat(hashOf('a'), model("ok", 1, 0.1)),
				keyStat(hashOf('b'), bad(func(m *monitoring.AccountModelStatRow) { m.Cost = math.NaN() })),
				keyStat(hashOf('c'), bad(func(m *monitoring.AccountModelStatRow) { m.Cost = math.Inf(1) })),
				keyStat(hashOf('d'), bad(func(m *monitoring.AccountModelStatRow) { m.Cost = -0.01 })),
				keyStat(hashOf('e'), bad(func(m *monitoring.AccountModelStatRow) { m.Cost = 10000.01 })),
				keyStat(hashOf('f'), bad(func(m *monitoring.AccountModelStatRow) { m.InputTokens = -1 })),
				keyStat(hashOf('1'), bad(func(m *monitoring.AccountModelStatRow) { m.TotalTokens = maxCounter + 1 })),
				keyStat(hashOf('2'), bad(func(m *monitoring.AccountModelStatRow) { m.Cost = math.Inf(-1) })),
			},
			wantKeys: []uploadKeyEntry{{KeyHash: hashOf('a'), Models: []uploadModelRow{row("ok", 1, 0.1)}}},
			invalid:  7,
		},
		{
			name: "boundary values are valid",
			stats: []monitoring.APIKeyStatRow{keyStat(hashOf('a'),
				bad(func(m *monitoring.AccountModelStatRow) { m.Model = "max"; m.Cost = 10000; m.Calls = maxCounter }),
				bad(func(m *monitoring.AccountModelStatRow) { m.Model = "zero"; m.Cost = 0 }),
			)},
			wantKeys: []uploadKeyEntry{{KeyHash: hashOf('a'), Models: []uploadModelRow{
				{Model: "max", Calls: maxCounter, FailedCalls: 1, InputTokens: 100, OutputTokens: 10, CachedTokens: 2,
					CacheReadTokens: 3, CacheCreationTokens: 4, TotalTokens: 110, CostUSD: 10000},
				{Model: "zero", Calls: 1, FailedCalls: 1, InputTokens: 100, OutputTokens: 10, CachedTokens: 2,
					CacheReadTokens: 3, CacheCreationTokens: 4, TotalTokens: 110, CostUSD: 0},
			}}},
		},
		{
			name: "a sum that breaks the contract is dropped and not brought back",
			stats: []monitoring.APIKeyStatRow{
				keyStat(hashOf('a'), model("m1", 1, 6000), model("m2", 1, 0.1)),
				keyStat(hashOf('a'), model("m1", 1, 6000)),
				keyStat(hashOf('a'), model("m1", 1, 1)),
			},
			wantKeys: []uploadKeyEntry{{KeyHash: hashOf('a'), Models: []uploadModelRow{row("m2", 1, 0.1)}}},
			invalid:  1,
		},
		{
			name: "a counter sum above 2^53-1 is dropped",
			stats: []monitoring.APIKeyStatRow{
				keyStat(hashOf('a'), bad(func(m *monitoring.AccountModelStatRow) { m.Model = "m"; m.TotalTokens = maxCounter })),
				keyStat(hashOf('a'), bad(func(m *monitoring.AccountModelStatRow) { m.Model = "m"; m.TotalTokens = 1 })),
			},
			wantKeys: []uploadKeyEntry{},
			invalid:  1,
		},
		{
			name: "an invalid first report keeps a later valid one out",
			stats: []monitoring.APIKeyStatRow{
				keyStat(hashOf('a'), bad(func(m *monitoring.AccountModelStatRow) { m.Model = "m"; m.Cost = -1 })),
				keyStat(hashOf('a'), model("m", 1, 0.1)),
			},
			wantKeys: []uploadKeyEntry{},
			invalid:  1,
		},
		{
			name: "a key left without rows is omitted",
			stats: []monitoring.APIKeyStatRow{
				keyStat(hashOf('a'), model("m", 1, 0.1)),
				keyStat(hashOf('a'), bad(func(m *monitoring.AccountModelStatRow) { m.Model = "m"; m.Calls = -1 })),
				keyStat(hashOf('b'), model("m", 1, 0.1)),
				keyStat(hashOf('c')),
			},
			wantKeys: []uploadKeyEntry{{KeyHash: hashOf('b'), Models: []uploadModelRow{row("m", 1, 0.1)}}},
			invalid:  1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := toUploadBucket(bucket, tc.stats, tc.limitations)
			if got.Bucket != bucket || got.Incomplete != tc.incomplete {
				t.Errorf("bucket %q incomplete %v, want %q %v", got.Bucket, got.Incomplete, bucket, tc.incomplete)
			}
			if got.SkippedKeys != tc.skipped || got.InvalidRows != tc.invalid {
				t.Errorf("skipped %d invalid %d, want %d %d", got.SkippedKeys, got.InvalidRows, tc.skipped, tc.invalid)
			}
			if !reflect.DeepEqual(got.Keys, tc.wantKeys) {
				t.Errorf("keys:\n got %+v\nwant %+v", got.Keys, tc.wantKeys)
			}
		})
	}
}

func TestToUploadBucketOrderIndependent(t *testing.T) {
	stats := []monitoring.APIKeyStatRow{
		keyStat(hashOf('c'), model("z", 1, 0.1), model("a", 2, 0.2)),
		keyStat(hashOf('a'), model("m", 1, 0.3)),
		keyStat(hashOf('b'), model("m", 3, 0.4), model("b", 1, 0.5)),
		keyStat(hashOf('a'), model("k", 1, 0.6), model("m", 2, 0.7)),
	}
	want, err := json.Marshal(toUploadBucket("b", stats, nil))
	if err != nil {
		t.Fatal(err)
	}
	perms := [][]int{{3, 2, 1, 0}, {1, 0, 3, 2}, {2, 3, 0, 1}, {0, 2, 1, 3}}
	for _, perm := range perms {
		shuffled := make([]monitoring.APIKeyStatRow, len(stats))
		for i, j := range perm {
			s := stats[j]
			s.Models = append([]monitoring.AccountModelStatRow(nil), s.Models...)
			for l, r := 0, len(s.Models)-1; l < r; l, r = l+1, r-1 {
				s.Models[l], s.Models[r] = s.Models[r], s.Models[l]
			}
			shuffled[i] = s
		}
		got, err := json.Marshal(toUploadBucket("b", shuffled, nil))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("order %v changed the output:\n got %s\nwant %s", perm, got, want)
		}
	}
}

func TestUploadBucketJSONFieldNames(t *testing.T) {
	b := toUploadBucket("2026-11-29T11:00:00Z", []monitoring.APIKeyStatRow{keyStat(hashOf('a'), model("m", 1, 0.5))}, nil)
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"bucket":"2026-11-29T11:00:00Z","keys":[{"keyHash":"` + hashOf('a') + `","models":[{"model":"m","calls":1,` +
		`"failedCalls":1,"inputTokens":100,"outputTokens":10,"cachedTokens":2,"cacheReadTokens":3,` +
		`"cacheCreationTokens":4,"totalTokens":110,"costUsd":0.5}]}]}`
	if string(raw) != want {
		t.Errorf("json:\n got %s\nwant %s", raw, want)
	}
	idle, _ := json.Marshal(toUploadBucket("2026-11-29T11:00:00Z", nil, []string{identityMetricsLimitation}))
	if string(idle) != `{"bucket":"2026-11-29T11:00:00Z","incomplete":true,"keys":[]}` {
		t.Errorf("idle json: %s", idle)
	}
}
