package usageexport

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

var (
	bom       = string(rune(0xFEFF))
	ideoSpace = string(rune(0x3000))
	astral    = string(rune(0x1F600)) // two UTF-16 code units
)

// hexHash returns a distinct valid 64-hex hash for index i.
func hexHash(i int) string {
	return keyHashOf(fmt.Sprintf("hash-seed-%d", i))
}

func aliasRow(hash, alias string, updatedAtMs int64) appmodel.APIKeyAlias {
	return appmodel.APIKeyAlias{APIKeyHash: hash, Alias: alias, UpdatedAtMS: updatedAtMs}
}

func TestBuildAliasSnapshotRules(t *testing.T) {
	const rawKey = "key-alpha-123"
	const retiredKey = "retired-key-9"
	retiredHash := keyHashOf(retiredKey)

	tests := []struct {
		name      string
		row       appmodel.APIKeyAlias
		wantSent  bool
		wantAlias string
		wantHash  string
	}{
		{name: "plain alias", row: aliasRow(hexHash(1), "Team A", 1), wantSent: true, wantAlias: "Team A"},
		{name: "equals a raw key", row: aliasRow(hexHash(1), rawKey, 1)},
		{name: "equals a raw key after trim", row: aliasRow(hexHash(1), "  "+rawKey+" ", 1)},
		{name: "contains a raw key", row: aliasRow(hexHash(1), "team "+rawKey+" prod", 1)},
		{name: "hashes to a known alias row hash", row: aliasRow(hexHash(1), retiredKey, 1)},
		{name: "ContainsCredential hit", row: aliasRow(hexHash(1), "api_key=hunter2", 1)},
		{name: "sk- tail of 19", row: aliasRow(hexHash(1), "sk-"+strings.Repeat("a", 19), 1), wantSent: true, wantAlias: "sk-" + strings.Repeat("a", 19)},
		{name: "sk- tail of 20", row: aliasRow(hexHash(1), "sk-"+strings.Repeat("a", 20), 1)},
		{name: "run of 31", row: aliasRow(hexHash(1), "x "+strings.Repeat("ab_-", 7)+"abc", 1), wantSent: true, wantAlias: "x " + strings.Repeat("ab_-", 7) + "abc"},
		{name: "run of 32", row: aliasRow(hexHash(1), "x "+strings.Repeat("ab_-", 8), 1)},
		{name: "64-hex hash as alias", row: aliasRow(hexHash(1), hexHash(2), 1)},
		{name: "empty after JS trim", row: aliasRow(hexHash(1), " \t"+ideoSpace+bom+"\n ", 1)},
		{name: "BOM at the edges is trimmed", row: aliasRow(hexHash(1), bom+"Name"+bom, 1), wantSent: true, wantAlias: "Name"},
		{name: "BOM inside is kept", row: aliasRow(hexHash(1), "Na"+bom+"me", 1), wantSent: true, wantAlias: "Na" + bom + "me"},
		{name: "120 UTF-16 units with an astral character", row: aliasRow(hexHash(1), strings.Repeat("a ", 59)+astral, 1), wantSent: true, wantAlias: strings.Repeat("a ", 59) + astral},
		{name: "121 UTF-16 units with an astral character", row: aliasRow(hexHash(1), strings.Repeat("a ", 59)+"b"+astral, 1)},
		{name: "updatedAtMs 0", row: aliasRow(hexHash(1), "Team A", 0)},
		{name: "updatedAtMs negative", row: aliasRow(hexHash(1), "Team A", -5)},
		{name: "bad hash", row: aliasRow("not-a-hash", "Team A", 1)},
		{name: "63-hex hash", row: aliasRow(hexHash(1)[:63], "Team A", 1)},
		{name: "uppercase hash is sent lowercased", row: aliasRow(strings.ToUpper(hexHash(1)), "Team A", 1), wantSent: true, wantAlias: "Team A"},
		{name: "invalid and credential at once", row: aliasRow("bad", rawKey, 0)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rows := []appmodel.APIKeyAlias{aliasRow(retiredHash, "Retired", 1), tc.row}
			got := buildAliasSnapshot(rows, []string{" " + rawKey + " "})

			var entry *aliasEntry
			for i := range got.Entries {
				if got.Entries[i].KeyHash != retiredHash {
					entry = &got.Entries[i]
				}
			}
			if tc.wantSent {
				if entry == nil {
					t.Fatalf("alias not sent: %+v", got)
				}
				if entry.Alias != tc.wantAlias {
					t.Fatalf("alias = %q, want %q", entry.Alias, tc.wantAlias)
				}
				if entry.KeyHash != strings.ToLower(tc.row.APIKeyHash) {
					t.Fatalf("hash = %q, want lowercase of %q", entry.KeyHash, tc.row.APIKeyHash)
				}
				if entry.UpdatedAtMs != tc.row.UpdatedAtMS {
					t.Fatalf("updatedAtMs = %d", entry.UpdatedAtMs)
				}
				if got.Filtered != 0 {
					t.Fatalf("filtered = %d, want 0", got.Filtered)
				}
				return
			}
			if entry != nil {
				t.Fatalf("alias sent: %+v", *entry)
			}
			if got.Filtered != 1 {
				t.Fatalf("filtered = %d, want 1", got.Filtered)
			}
			if len(got.Entries)+got.Filtered != len(rows) {
				t.Fatalf("entries %d + filtered %d != rows %d", len(got.Entries), got.Filtered, len(rows))
			}
		})
	}
}

func TestBuildAliasSnapshotRulePreconditions(t *testing.T) {
	// The ContainsCredential case must be caught by that detector alone.
	alias := "api_key=hunter2"
	if !usage.ContainsCredential(alias) || skKeyPattern.MatchString(alias) || longTokenPattern.MatchString(alias) {
		t.Fatalf("ContainsCredential case is not isolated")
	}
	// The kept boundary cases must not be caught by ContainsCredential.
	for _, kept := range []string{"sk-" + strings.Repeat("a", 19), "x " + strings.Repeat("ab_-", 7) + "abc"} {
		if usage.ContainsCredential(kept) {
			t.Fatalf("%q is a ContainsCredential hit", kept)
		}
	}
	if n := len([]rune(strings.Repeat("a ", 59) + "b" + astral)); n > maxAliasUnits {
		t.Fatalf("121-unit case has %d runes; it must fit 120 runes to test UTF-16 counting", n)
	}
}

func TestBuildAliasSnapshotOtherKeyHashes(t *testing.T) {
	keyA, keyB, keyC := "key-a-111", "key-b-222", "key-c-333"
	hashA, hashB, hashC := keyHashOf(keyA), keyHashOf(keyB), keyHashOf(keyC)
	retired := hexHash(7)
	filteredRetired := hexHash(8)

	rows := []appmodel.APIKeyAlias{
		aliasRow(hashA, "Alice", 10),              // configured, sent
		aliasRow(strings.ToUpper(hashB), keyB, 5), // configured, filtered (equals its key)
		aliasRow(retired, "Old", 3),               // not configured, sent
		aliasRow(filteredRetired, "", 3),          // not configured, filtered
		aliasRow("bad-hash", "Bad", 3),            // filtered, hash not sendable
	}
	got := buildAliasSnapshot(rows, []string{keyA, keyB, keyC, " " + keyC, ""})

	wantEntries := []string{hashA, retired}
	slices.Sort(wantEntries)
	var gotEntries []string
	for _, entry := range got.Entries {
		gotEntries = append(gotEntries, entry.KeyHash)
	}
	if !slices.Equal(gotEntries, wantEntries) {
		t.Fatalf("entries = %v, want %v", gotEntries, wantEntries)
	}

	wantOther := []string{hashB, hashC, filteredRetired}
	slices.Sort(wantOther)
	if !slices.Equal(got.OtherKeyHashes, wantOther) {
		t.Fatalf("otherKeyHashes = %v, want %v", got.OtherKeyHashes, wantOther)
	}
	if got.Filtered != 3 {
		t.Fatalf("filtered = %d, want 3", got.Filtered)
	}
	if len(got.Entries)+got.Filtered != len(rows) {
		t.Fatalf("entries %d + filtered %d != rows %d", len(got.Entries), got.Filtered, len(rows))
	}
}

func TestBuildAliasSnapshotEntriesSortedByHash(t *testing.T) {
	var rows []appmodel.APIKeyAlias
	for i := 0; i < 50; i++ {
		rows = append(rows, aliasRow(hexHash(i), fmt.Sprintf("Key %d", i), int64(i+1)))
	}
	got := buildAliasSnapshot(rows, nil)
	if len(got.Entries) != 50 {
		t.Fatalf("entries = %d, want 50", len(got.Entries))
	}
	if !slices.IsSortedFunc(got.Entries, func(a, b aliasEntry) int { return strings.Compare(a.KeyHash, b.KeyHash) }) {
		t.Fatalf("entries are not sorted by hash")
	}
	if len(got.OtherKeyHashes) != 0 {
		t.Fatalf("otherKeyHashes = %v, want none", got.OtherKeyHashes)
	}
}

func TestBuildAliasSnapshotOtherKeyHashesCap(t *testing.T) {
	var keys []string
	var hashes []string
	for i := 0; i < maxOtherKeyHashes+25; i++ {
		key := fmt.Sprintf("configured-key-%d", i)
		keys = append(keys, key, key) // duplicates are deduplicated
		hashes = append(hashes, keyHashOf(key))
	}
	got := buildAliasSnapshot(nil, keys)
	slices.Sort(hashes)
	if len(got.OtherKeyHashes) != maxOtherKeyHashes {
		t.Fatalf("otherKeyHashes = %d, want %d", len(got.OtherKeyHashes), maxOtherKeyHashes)
	}
	if !slices.Equal(got.OtherKeyHashes, hashes[:maxOtherKeyHashes]) {
		t.Fatalf("otherKeyHashes are not the first %d hashes in sorted order", maxOtherKeyHashes)
	}
}

func TestBuildAliasSnapshotEmptyAliasTable(t *testing.T) {
	got := buildAliasSnapshot([]appmodel.APIKeyAlias{}, []string{"key-b-222", "key-a-111"})
	if got.Entries == nil || len(got.Entries) != 0 {
		t.Fatalf("entries = %#v, want an empty non-nil slice", got.Entries)
	}
	want := []string{keyHashOf("key-a-111"), keyHashOf("key-b-222")}
	slices.Sort(want)
	if !slices.Equal(got.OtherKeyHashes, want) {
		t.Fatalf("otherKeyHashes = %v, want %v", got.OtherKeyHashes, want)
	}
	if got.Filtered != 0 {
		t.Fatalf("filtered = %d, want 0", got.Filtered)
	}

	empty := buildAliasSnapshot(nil, nil)
	if empty.Entries == nil || len(empty.Entries) != 0 || len(empty.OtherKeyHashes) != 0 || empty.Filtered != 0 {
		t.Fatalf("empty snapshot = %#v", empty)
	}
}

func TestBuildAliasSnapshotDuplicateHashSentOnce(t *testing.T) {
	hash := hexHash(1)
	rows := []appmodel.APIKeyAlias{aliasRow(hash, "First", 1), aliasRow(strings.ToUpper(hash), "Second", 2)}
	got := buildAliasSnapshot(rows, nil)
	if len(got.Entries) != 1 || got.Filtered != 1 {
		t.Fatalf("entries = %d, filtered = %d, want 1 and 1", len(got.Entries), got.Filtered)
	}
	if len(got.OtherKeyHashes) != 0 {
		t.Fatalf("a sent hash must not be in otherKeyHashes: %v", got.OtherKeyHashes)
	}
}

func TestTrimJSSpace(t *testing.T) {
	nel := string(rune(0x85))
	if got := trimJSSpace(nel + "a" + nel); got != nel+"a"+nel {
		t.Fatalf("U+0085 must be kept like JavaScript does, got %q", got)
	}
	enSpace, lineSep, nbsp := string(rune(0x2002)), string(rune(0x2028)), string(rune(0xA0))
	if got := trimJSSpace(enSpace + nbsp + lineSep + bom + "a b" + ideoSpace + "\r\n"); got != "a b" {
		t.Fatalf("trimJSSpace = %q, want %q", got, "a b")
	}
}
