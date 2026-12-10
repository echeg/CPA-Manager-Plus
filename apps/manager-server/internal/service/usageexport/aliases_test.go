package usageexport

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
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
			got := mustBuildAliasSnapshot(t, rows, []string{" " + rawKey + " "}, nil, nil, nil)

			var entry *aliasEntry
			for i := range got.Entries {
				if got.Entries[i].KeyHash != retiredHash {
					entry = &got.Entries[i]
				}
			}
			if tc.wantSent {
				switch {
				case entry == nil:
					t.Fatalf("alias not sent: %+v", got)
				case entry.Alias != tc.wantAlias:
					t.Fatalf("alias = %q, want %q", entry.Alias, tc.wantAlias)
				case entry.KeyHash != strings.ToLower(tc.row.APIKeyHash):
					t.Fatalf("hash = %q, want lowercase of %q", entry.KeyHash, tc.row.APIKeyHash)
				case entry.UpdatedAtMs != tc.row.UpdatedAtMS:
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
	got := mustBuildAliasSnapshot(t, rows, []string{keyA, keyB, keyC, " " + keyC, ""}, nil, nil, nil)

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
	got := mustBuildAliasSnapshot(t, rows, nil, nil, nil, nil)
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
	got := mustBuildAliasSnapshot(t, nil, keys, nil, nil, nil)
	slices.Sort(hashes)
	if len(got.OtherKeyHashes) != maxOtherKeyHashes {
		t.Fatalf("otherKeyHashes = %d, want %d", len(got.OtherKeyHashes), maxOtherKeyHashes)
	}
	if !slices.Equal(got.OtherKeyHashes, hashes[:maxOtherKeyHashes]) {
		t.Fatalf("otherKeyHashes are not the first %d hashes in sorted order", maxOtherKeyHashes)
	}
}

func TestBuildAliasSnapshotEmptyAliasTable(t *testing.T) {
	got := mustBuildAliasSnapshot(t, []appmodel.APIKeyAlias{}, []string{"key-b-222", "key-a-111"}, nil, nil, nil)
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

	empty := mustBuildAliasSnapshot(t, nil, nil, nil, nil, nil)
	if empty.Entries == nil || len(empty.Entries) != 0 || len(empty.OtherKeyHashes) != 0 || empty.Filtered != 0 {
		t.Fatalf("empty snapshot = %#v", empty)
	}
}

func TestBuildAliasSnapshotDuplicateHashSentOnce(t *testing.T) {
	hash := hexHash(1)
	rows := []appmodel.APIKeyAlias{aliasRow(hash, "First", 1), aliasRow(strings.ToUpper(hash), "Second", 2)}
	got := mustBuildAliasSnapshot(t, rows, nil, nil, nil, nil)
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

// TestBuildAliasSnapshotFiltersSecrets pastes the Management Key and the
// service key as aliases. Neither is token-like, so without the secrets both
// would be sent; with them both are filtered, and neither secret's hash is
// sent in otherKeyHashes. A blank secret filters nothing.
func TestBuildAliasSnapshotFiltersSecrets(t *testing.T) {
	const managementKey = "mgmt pass 42"
	const serviceKey = "svc_test_key_0123456789abcdef"
	hashA, hashB, hashC := hexHash(1), hexHash(2), hexHash(3)
	rows := []appmodel.APIKeyAlias{
		aliasRow(hashA, managementKey, 1),
		aliasRow(hashB, "billing "+serviceKey, 1),
		aliasRow(hashC, "Team Alpha", 1),
	}

	control := mustBuildAliasSnapshot(t, rows, nil, nil, nil, nil)
	if len(control.Entries) != len(rows) {
		t.Fatalf("without the secrets %d of %d aliases are sent; the fixture must pass the other rules", len(control.Entries), len(rows))
	}

	got := mustBuildAliasSnapshot(t, rows, nil, []string{" " + managementKey + " ", serviceKey, "", "  "}, nil, nil)
	if len(got.Entries) != 1 || got.Entries[0].KeyHash != hashC {
		t.Fatalf("entries = %+v, want only the plain alias", got.Entries)
	}
	if got.Filtered != 2 {
		t.Fatalf("filtered = %d, want 2", got.Filtered)
	}
	want := []string{hashA, hashB}
	slices.Sort(want)
	if !slices.Equal(got.OtherKeyHashes, want) {
		t.Fatalf("otherKeyHashes = %v, want only the filtered rows' hashes %v", got.OtherKeyHashes, want)
	}
	for _, secret := range []string{managementKey, serviceKey} {
		if slices.Contains(got.OtherKeyHashes, keyHashOf(secret)) {
			t.Fatal("a secret's hash is in otherKeyHashes")
		}
	}
}

// TestBuildAliasSnapshotSecretAlsoAClientKey configures the Management Key
// as a client key too, once without and once with an alias row: its hash is
// never sent, neither in otherKeyHashes nor as an alias's keyHash.
func TestBuildAliasSnapshotSecretAlsoAClientKey(t *testing.T) {
	const managementKey = "mgmt pass 42"
	const clientKey = "client-key-77"
	secretHash := keyHashOf(managementKey)

	noRow := mustBuildAliasSnapshot(t, nil, []string{clientKey, managementKey}, []string{managementKey}, nil, nil)
	if want := []string{keyHashOf(clientKey)}; !slices.Equal(noRow.OtherKeyHashes, want) {
		t.Fatalf("otherKeyHashes = %v, want only the plain client key's hash %v", noRow.OtherKeyHashes, want)
	}

	rows := []appmodel.APIKeyAlias{aliasRow(secretHash, "Shared key", 1), aliasRow(hexHash(1), "Team Alpha", 1)}
	withRow := mustBuildAliasSnapshot(t, rows, []string{clientKey, managementKey}, []string{managementKey}, nil, nil)
	if len(withRow.Entries) != 1 || withRow.Entries[0].KeyHash != hexHash(1) || withRow.Filtered != 1 {
		t.Fatalf("snapshot = %+v, want only the plain alias sent and the secret's row filtered", withRow)
	}
	if slices.Contains(withRow.OtherKeyHashes, secretHash) {
		t.Fatal("the secret's hash is in otherKeyHashes")
	}
}

// TestBuildAliasSnapshotAdminKey filters an alias the admin key matcher
// recognizes; its row's hash goes to otherKeyHashes like any filtered row.
// An alias that only contains the key is filtered too, also when its row
// comes first. The admin key's hash is reported for remembering. A nil
// matcher filters nothing.
func TestBuildAliasSnapshotAdminKey(t *testing.T) {
	const adminKey = "open sesame please"
	hashA, hashB, hashC := hexHash(1), hexHash(2), hexHash(3)
	rows := []appmodel.APIKeyAlias{
		aliasRow(hashC, adminKey+"!", 1),
		aliasRow(hashA, adminKey, 1),
		aliasRow(hashB, "Team Alpha", 1),
	}

	if control := mustBuildAliasSnapshot(t, rows, nil, nil, nil, nil); len(control.Entries) != 3 {
		t.Fatalf("without the matcher %d of 3 aliases are sent; the fixture must pass the other rules", len(control.Entries))
	}
	got := mustBuildAliasSnapshot(t, rows, nil, nil, nil, func(alias string) bool { return alias == adminKey })
	if len(got.Entries) != 1 || got.Entries[0].KeyHash != hashB || got.Filtered != 2 {
		t.Fatalf("snapshot = %+v, want the admin key and the alias containing it filtered", got)
	}
	if !slices.Equal(got.OtherKeyHashes, []string{hashA, hashC}) {
		t.Fatalf("otherKeyHashes = %v, want the filtered rows' hashes", got.OtherKeyHashes)
	}
	if !slices.Equal(got.AdminKeyHashes, []string{keyHashOf(adminKey)}) {
		t.Fatalf("adminKeyHashes = %v, want the admin key's hash although no row has it", got.AdminKeyHashes)
	}
}

// TestBuildAliasSnapshotAliasContainingTheAdminKey has no alias that equals
// the admin key, known only to the matcher: every alias that contains it is
// still filtered, wherever the key sits, and the rest is sent.
func TestBuildAliasSnapshotAliasContainingTheAdminKey(t *testing.T) {
	const adminKey = "open sesame please"
	var checks int
	isAdmin := func(value string) bool {
		checks++
		return value == adminKey
	}
	rows := []appmodel.APIKeyAlias{
		aliasRow(hexHash(1), "Team Alpha", 1),
		aliasRow(hexHash(2), "prod "+adminKey+" key", 1),
		aliasRow(hexHash(3), "\u00e9"+adminKey, 1),
		aliasRow(hexHash(4), adminKey+"\u00e9", 1),
		aliasRow(hexHash(5), "open sesame", 1),
	}
	if control := mustBuildAliasSnapshot(t, rows, nil, nil, nil, nil); len(control.Entries) != 5 {
		t.Fatalf("without the matcher %d of 5 aliases are sent; the fixture must pass the other rules", len(control.Entries))
	}
	got := mustBuildAliasSnapshot(t, rows, nil, nil, nil, isAdmin)
	var sent []string
	for _, entry := range got.Entries {
		sent = append(sent, entry.KeyHash)
	}
	if want := []string{hexHash(1), hexHash(5)}; !slices.Equal(sent, want) || got.Filtered != 3 {
		t.Fatalf("sent %v with %d filtered, want %v with 3 filtered", sent, got.Filtered, want)
	}
	if !slices.Equal(got.AdminKeyHashes, []string{keyHashOf(adminKey)}) {
		t.Fatalf("adminKeyHashes = %v, want the admin key's hash", got.AdminKeyHashes)
	}

	// No alias holds the key: each one is searched part by part, never
	// with a part that starts or ends with a space.
	checks = 0
	plain := []appmodel.APIKeyAlias{aliasRow(hexHash(1), "ab c", 1)}
	if got := mustBuildAliasSnapshot(t, plain, nil, nil, nil, isAdmin); len(got.Entries) != 1 || len(got.AdminKeyHashes) != 0 {
		t.Fatalf("snapshot = %+v, want the alias sent and no admin key hash", got)
	}
	// a, ab, ab c, b, b c, c
	if checks != 6 {
		t.Fatalf("matcher checks = %d, want 6", checks)
	}
}

// TestBuildAliasSnapshotAdminKeyAliasMarksItsHash names a row whose hash is
// the admin key's while an alias gives the key away: that row is filtered,
// its hash is never sent and is reported for the caller to remember.
func TestBuildAliasSnapshotAdminKeyAliasMarksItsHash(t *testing.T) {
	const adminKey = "open sesame please"
	adminHash := keyHashOf(adminKey)
	rows := []appmodel.APIKeyAlias{aliasRow(adminHash, "Shared key", 1), aliasRow(hexHash(1), adminKey, 1)}

	got := mustBuildAliasSnapshot(t, rows, nil, nil, nil, func(alias string) bool { return alias == adminKey })
	if len(got.Entries) != 0 || got.Filtered != 2 {
		t.Fatalf("snapshot = %+v, want both rows filtered", got)
	}
	if slices.Contains(got.OtherKeyHashes, adminHash) {
		t.Fatal("the admin key's hash is in otherKeyHashes")
	}
	if !slices.Equal(got.AdminKeyHashes, []string{adminHash}) {
		t.Fatalf("adminKeyHashes = %v, want the admin key's row hash", got.AdminKeyHashes)
	}
}

// TestBuildAliasSnapshotChecksTheStoredTextOfAnAlias names the row of a
// retired client key that starts with U+FEFF after the key itself. The local
// table, the key hash and the admin credential keep U+FEFF, while the text
// sent drops it: the checks still find the key in the stored text, so neither
// the alias nor, when the key is the admin key, the row's hash is sent.
func TestBuildAliasSnapshotChecksTheStoredTextOfAnAlias(t *testing.T) {
	key := bom + "open sesame please"
	keyHash := keyHashOf(key)
	rows := []appmodel.APIKeyAlias{aliasRow(keyHash, key, 1), aliasRow(hexHash(1), "Team Alpha", 1)}
	credential, err := security.NewAdminCredential(key, "cli")
	if err != nil {
		t.Fatalf("NewAdminCredential: %v", err)
	}
	isAdmin := func(value string) bool { return security.VerifyAdminKey(credential, value) }
	if isAdmin(trimJSSpace(key)) || keyHashOf(trimJSSpace(key)) == keyHash {
		t.Fatal("the fixture must match the key only with its U+FEFF")
	}

	t.Run("a known key hash", func(t *testing.T) {
		got := mustBuildAliasSnapshot(t, rows, nil, nil, nil, nil)
		if len(got.Entries) != 1 || got.Entries[0].KeyHash != hexHash(1) || got.Filtered != 1 {
			t.Fatalf("snapshot = %+v, want only the plain alias sent", got)
		}
	})
	t.Run("the admin key", func(t *testing.T) {
		got := mustBuildAliasSnapshot(t, rows, nil, nil, nil, isAdmin)
		if len(got.Entries) != 1 || got.Entries[0].KeyHash != hexHash(1) || got.Filtered != 1 {
			t.Fatalf("snapshot = %+v, want only the plain alias sent", got)
		}
		if slices.Contains(got.OtherKeyHashes, keyHash) {
			t.Fatal("the admin key's hash is in otherKeyHashes")
		}
		if !slices.Equal(got.AdminKeyHashes, []string{keyHash}) {
			t.Fatalf("adminKeyHashes = %v, want the admin key's hash", got.AdminKeyHashes)
		}
	})
	t.Run("a remembered admin key", func(t *testing.T) {
		other := []appmodel.APIKeyAlias{aliasRow(hexHash(2), key, 1), aliasRow(hexHash(1), "Team Alpha", 1)}
		got := mustBuildAliasSnapshot(t, other, nil, nil, rememberedHashes(keyHash), nil)
		if len(got.Entries) != 1 || got.Entries[0].KeyHash != hexHash(1) || got.Filtered != 1 {
			t.Fatalf("snapshot = %+v, want the alias holding the former admin key filtered", got)
		}
	})
}

// TestBuildAliasSnapshotSearchesAnAliasTooLongForTheReceiver gives the row of
// a retired client key that is the admin key an alias that holds the key and
// is within the local table's 120 runes but over the receiver's 120 UTF-16
// units: the alias is not sent, and the key it holds is still found, so the
// row's hash is not sent in otherKeyHashes and is reported for remembering.
func TestBuildAliasSnapshotSearchesAnAliasTooLongForTheReceiver(t *testing.T) {
	const adminKey = "open sesame please"
	adminHash := keyHashOf(adminKey)
	alias := strings.Repeat("🔑", 60) + " " + adminKey
	if validAliasText(alias) || utf8.RuneCountInString(alias) > maxStoredAliasRunes {
		t.Fatalf("alias of %d runes must fit the local table but not the receiver", utf8.RuneCountInString(alias))
	}
	rows := []appmodel.APIKeyAlias{aliasRow(adminHash, alias, 1), aliasRow(hexHash(1), "Team Alpha", 1)}

	got := mustBuildAliasSnapshot(t, rows, nil, nil, nil, func(value string) bool { return value == adminKey })
	if len(got.Entries) != 1 || got.Entries[0].KeyHash != hexHash(1) || got.Filtered != 1 {
		t.Fatalf("snapshot = %+v, want only the plain alias sent", got)
	}
	if slices.Contains(got.OtherKeyHashes, adminHash) {
		t.Fatal("the admin key's hash is in otherKeyHashes")
	}
	if !slices.Equal(got.AdminKeyHashes, []string{adminHash}) {
		t.Fatalf("adminKeyHashes = %v, want the admin key's hash", got.AdminKeyHashes)
	}
}

// TestBuildAliasSnapshotSearchesOnlyRememberedKeysNoPlaintextGives remembers
// a former admin key that is still configured in plaintext: an alias that
// contains it is filtered as one that contains a secret, and the aliases are
// not searched for it, so a cancelled build does not stop. A second
// remembered key no plaintext gives is searched for.
func TestBuildAliasSnapshotSearchesOnlyRememberedKeysNoPlaintextGives(t *testing.T) {
	const formerKey = "hunter22"
	const olderKey = "letmein99"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rows := []appmodel.APIKeyAlias{aliasRow(hexHash(1), "Team Alpha", 1), aliasRow(hexHash(2), "prod "+formerKey+" key", 1)}

	for name, keys := range map[string][2][]string{"secret": {nil, {formerKey}}, "client key": {{formerKey}, nil}} {
		got, err := buildAliasSnapshot(ctx, rows, keys[0], keys[1], rememberedHashes(keyHashOf(formerKey)), nil)
		if err != nil {
			t.Fatalf("%s: err = %v, want no alias searched", name, err)
		}
		if len(got.Entries) != 1 || got.Entries[0].KeyHash != hexHash(1) || got.Filtered != 1 {
			t.Fatalf("%s: snapshot = %+v, want the alias that contains the key filtered", name, got)
		}
	}
	_, err := buildAliasSnapshot(ctx, rows, nil, []string{formerKey}, rememberedHashes(keyHashOf(formerKey), keyHashOf(olderKey)), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the aliases searched for the other remembered key", err)
	}
}

// TestRememberedKeysWithout drops the fingerprints made for the given hashes
// and keeps the others, also when a hash matches none.
func TestRememberedKeysWithout(t *testing.T) {
	a, b := keyHashOf("key a"), keyHashOf("key b")
	remembered := rememberedHashes(a, b)
	rest := remembered.without(a, keyHashOf("key c"))
	if len(rest) != 1 || rest.matches(a) || !rest.matches(b) {
		t.Fatalf("without(a) = %d fingerprints, matches a %v, b %v; want only b's", len(rest), rest.matches(a), rest.matches(b))
	}
	if len(remembered.without(a, b)) != 0 || len(rememberedKeys(nil).without(a)) != 0 || len(remembered.without()) != 2 {
		t.Fatal("without must drop every matched fingerprint and keep the unmatched ones")
	}
}

// TestBuildAliasSnapshotRememberedAdminKeyHashes passes a hash an earlier
// build found to be the admin key's, for a key no longer configured: its
// plain alias row is filtered and the hash is never sent. The check gets the
// lowercased hash.
func TestBuildAliasSnapshotRememberedAdminKeyHashes(t *testing.T) {
	adminHash := keyHashOf("open sesame please")
	rows := []appmodel.APIKeyAlias{aliasRow(strings.ToUpper(adminHash), "Shared key", 1), aliasRow(hexHash(1), "Team Alpha", 1)}

	if control := mustBuildAliasSnapshot(t, rows, nil, nil, nil, nil); len(control.Entries) != 2 {
		t.Fatalf("without the remembered hash %d of 2 aliases are sent; the fixture must pass the other rules", len(control.Entries))
	}
	got := mustBuildAliasSnapshot(t, rows, nil, nil, rememberedHashes(adminHash), nil)
	if len(got.Entries) != 1 || got.Entries[0].KeyHash != hexHash(1) || got.Filtered != 1 {
		t.Fatalf("snapshot = %+v, want the remembered hash's row filtered", got)
	}
	if len(got.OtherKeyHashes) != 0 {
		t.Fatalf("otherKeyHashes = %v, want none", got.OtherKeyHashes)
	}
}

// TestBuildAliasSnapshotAdminKeyAlsoAClientKey configures the admin key, known
// only to the matcher, as a client key too: its unsalted hash is never sent,
// its alias row is filtered, and an alias that contains it is filtered like
// one that contains any client key.
func TestBuildAliasSnapshotAdminKeyAlsoAClientKey(t *testing.T) {
	const adminKey = "open sesame please"
	const clientKey = "client-key-77"
	adminHash := keyHashOf(adminKey)
	isAdmin := func(value string) bool { return value == adminKey }

	noRow := mustBuildAliasSnapshot(t, nil, []string{clientKey, " " + adminKey + " "}, nil, nil, isAdmin)
	if want := []string{keyHashOf(clientKey)}; !slices.Equal(noRow.OtherKeyHashes, want) {
		t.Fatalf("otherKeyHashes = %v, want only the plain client key's hash %v", noRow.OtherKeyHashes, want)
	}

	rows := []appmodel.APIKeyAlias{
		aliasRow(adminHash, "Shared key", 1),
		aliasRow(hexHash(1), "Team Alpha", 1),
		aliasRow(hexHash(2), adminKey+"!", 1),
	}
	if control := mustBuildAliasSnapshot(t, rows, []string{clientKey}, nil, nil, nil); len(control.Entries) != 3 {
		t.Fatalf("without the reused key and the matcher %d of 3 aliases are sent; the fixture must pass the other rules", len(control.Entries))
	}
	withRow := mustBuildAliasSnapshot(t, rows, []string{clientKey, adminKey}, nil, nil, isAdmin)
	if len(withRow.Entries) != 1 || withRow.Entries[0].KeyHash != hexHash(1) || withRow.Filtered != 2 {
		t.Fatalf("snapshot = %+v, want only the plain alias sent, the admin key's row and the containing alias filtered", withRow)
	}
	if slices.Contains(withRow.OtherKeyHashes, adminHash) {
		t.Fatal("the admin key's hash is in otherKeyHashes")
	}
	// The hash is reported for remembering with or without an alias row: a
	// row created later must not send it either.
	if !slices.Equal(noRow.AdminKeyHashes, []string{adminHash}) || !slices.Equal(withRow.AdminKeyHashes, []string{adminHash}) {
		t.Fatalf("adminKeyHashes = %v without a row and %v with one, want the admin key's hash in both", noRow.AdminKeyHashes, withRow.AdminKeyHashes)
	}
}

// mustBuildAliasSnapshot builds a snapshot on a live context.
func mustBuildAliasSnapshot(t *testing.T, aliases []appmodel.APIKeyAlias, rawKeys, secrets []string, remembered rememberedKeys, isAdminKey func(string) bool) aliasSnapshot {
	t.Helper()
	snapshot, err := buildAliasSnapshot(context.Background(), aliases, rawKeys, secrets, remembered, isAdminKey)
	if err != nil {
		t.Fatalf("buildAliasSnapshot: %v", err)
	}
	return snapshot
}

// rememberedHashes returns key hashes as remembered by fingerprints stored
// by an earlier sync.
func rememberedHashes(hashes ...string) rememberedKeys {
	fingerprints := make([]string, 0, len(hashes))
	for _, hash := range hashes {
		fingerprints = append(fingerprints, newAdminKeyFingerprint(hash))
	}
	return parseFingerprints(fingerprints)
}

// TestBuildAliasSnapshotSecretThatIsTheAdminKey passes the admin key as a
// secret, as the configuration gives it, with a plain alias row of its hash:
// the row is filtered and the hash is reported for remembering, so it stays
// unsent once the configuration no longer names the key. Another secret is
// not reported.
func TestBuildAliasSnapshotSecretThatIsTheAdminKey(t *testing.T) {
	const adminKey = "open sesame please"
	const managementKey = "management-key-9"
	adminHash := keyHashOf(adminKey)
	rows := []appmodel.APIKeyAlias{aliasRow(adminHash, "Shared key", 1), aliasRow(hexHash(1), "Team Alpha", 1)}

	got := mustBuildAliasSnapshot(t, rows, nil, []string{managementKey, " " + adminKey + " "}, nil, func(value string) bool { return value == adminKey })
	if len(got.Entries) != 1 || got.Entries[0].KeyHash != hexHash(1) || got.Filtered != 1 {
		t.Fatalf("snapshot = %+v, want the admin key's row filtered", got)
	}
	if !slices.Equal(got.AdminKeyHashes, []string{adminHash}) {
		t.Fatalf("adminKeyHashes = %v, want only the admin key's hash", got.AdminKeyHashes)
	}
}

// TestBuildAliasSnapshotStopsWhenCancelled cancels the context during the
// admin key search: the search stops before the next alias and the build
// returns the cancellation.
func TestBuildAliasSnapshotStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rows := make([]appmodel.APIKeyAlias, 0, 5)
	for i := range 5 {
		rows = append(rows, aliasRow(hexHash(i), strings.Repeat("abc ", 30), 1))
	}
	checks := 0
	isAdmin := func(string) bool {
		checks++
		cancel()
		return false
	}
	_, err := buildAliasSnapshot(ctx, rows, nil, nil, nil, isAdmin)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the cancellation", err)
	}
	// One alias of 120 characters has at most 7260 parts.
	if checks == 0 || checks > 7260 {
		t.Fatalf("admin key checks = %d, want only the first alias searched", checks)
	}
}

// TestBuildAliasSnapshotAliasContainingARememberedAdminKey passes a hash an
// earlier build found to be the admin key's, as after a reset to another
// admin key: an alias that contains that key is filtered, wherever it sits,
// and nothing is reported for remembering again.
func TestBuildAliasSnapshotAliasContainingARememberedAdminKey(t *testing.T) {
	const formerKey = "hunter22"
	remembered := rememberedHashes(keyHashOf(formerKey))
	rows := []appmodel.APIKeyAlias{
		aliasRow(hexHash(1), "Team Alpha", 1),
		aliasRow(hexHash(2), "prod "+formerKey+" key", 1),
		aliasRow(hexHash(3), formerKey+"!", 1),
		aliasRow(hexHash(4), "hunter2", 1),
	}
	if control := mustBuildAliasSnapshot(t, rows, nil, nil, nil, nil); len(control.Entries) != 4 {
		t.Fatalf("without the remembered hash %d of 4 aliases are sent; the fixture must pass the other rules", len(control.Entries))
	}
	got := mustBuildAliasSnapshot(t, rows, nil, nil, remembered, func(value string) bool { return value == "the current admin key" })
	var sent []string
	for _, entry := range got.Entries {
		sent = append(sent, entry.KeyHash)
	}
	want := []string{hexHash(1), hexHash(4)}
	slices.Sort(want)
	if !slices.Equal(sent, want) || got.Filtered != 2 {
		t.Fatalf("sent %v with %d filtered, want %v with 2 filtered", sent, got.Filtered, want)
	}
	if slices.Contains(got.OtherKeyHashes, keyHashOf(formerKey)) || len(got.AdminKeyHashes) != 0 {
		t.Fatalf("otherKeyHashes = %v, adminKeyHashes = %v; want neither to hold the former key's hash", got.OtherKeyHashes, got.AdminKeyHashes)
	}
}

// TestBuildAliasSnapshotSearchesNoAliasOnceTheAdminKeyIsKnown passes the
// admin key as a secret: the aliases are not searched for it, and an alias
// that contains it is still filtered as one that contains a secret.
func TestBuildAliasSnapshotSearchesNoAliasOnceTheAdminKeyIsKnown(t *testing.T) {
	const adminKey = "open sesame please"
	var checks int
	isAdmin := func(value string) bool {
		checks++
		return value == adminKey
	}
	rows := []appmodel.APIKeyAlias{aliasRow(hexHash(1), "Team Alpha", 1), aliasRow(hexHash(2), "prod "+adminKey+" key", 1)}

	got := mustBuildAliasSnapshot(t, rows, nil, []string{adminKey}, nil, isAdmin)
	if len(got.Entries) != 1 || got.Entries[0].KeyHash != hexHash(1) || got.Filtered != 1 {
		t.Fatalf("snapshot = %+v, want the alias that contains the admin key filtered", got)
	}
	if checks != 1 {
		t.Fatalf("admin key checks = %d, want only the secret checked", checks)
	}
}

// TestBuildAliasSnapshotCancelledKeepsTheVerifiedAdminKeys cancels the build
// before the alias search: the admin key a secret and a client key verified
// is still reported for remembering.
func TestBuildAliasSnapshotCancelledKeepsTheVerifiedAdminKeys(t *testing.T) {
	const adminKey = "open sesame please"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rows := []appmodel.APIKeyAlias{aliasRow(hexHash(1), "Team Alpha", 1)}
	remembered := rememberedHashes(keyHashOf("an older admin key"))
	isAdmin := func(value string) bool { return value == adminKey }

	for name, keys := range map[string][2][]string{"secret": {nil, {adminKey}}, "client key": {{adminKey}, nil}} {
		got, err := buildAliasSnapshot(ctx, rows, keys[0], keys[1], remembered, isAdmin)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%s: err = %v, want the cancellation", name, err)
		}
		if !slices.Equal(got.AdminKeyHashes, []string{keyHashOf(adminKey)}) || len(got.Entries) != 0 {
			t.Fatalf("%s: snapshot = %+v, want only the admin key's hash", name, got)
		}
	}
}
