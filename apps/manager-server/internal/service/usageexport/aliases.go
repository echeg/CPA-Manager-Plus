package usageexport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

const (
	// maxAliasUnits is the receiver's alias limit in UTF-16 code units
	// (JavaScript string length).
	maxAliasUnits = 120
	// maxStoredAliasRunes is the local alias table's limit in runes
	// (apikeyalias.normalizeAPIKeyAlias). An alias of up to that many runes
	// can still exceed maxAliasUnits: it is not sent, yet its row is a key
	// hash like any other.
	maxStoredAliasRunes = 120
	// maxOtherKeyHashes is the receiver's limit for otherKeyHashes.
	maxOtherKeyHashes = 2000
)

var (
	// skKeyPattern catches an OpenAI-style secret key with a 20+ character tail.
	skKeyPattern = regexp.MustCompile(`sk-[A-Za-z0-9_-]{20,}`)
	// longTokenPattern catches any token-like run long enough to be a secret
	// or a hash (a 64-hex hash included).
	longTokenPattern = regexp.MustCompile(`[A-Za-z0-9_-]{32,}`)
)

// aliasEntry is one alias in the receiver's alias contract.
type aliasEntry struct {
	KeyHash     string `json:"keyHash"`
	Alias       string `json:"alias"`
	UpdatedAtMs int64  `json:"updatedAtMs"`
}

// aliasSnapshot is the sendable alias picture of this source, plus the admin
// key hashes the caller must remember. Only Filtered carries no alias text or
// hash, so only it may be logged or stored in the status.
type aliasSnapshot struct {
	// Entries are the aliases to send, sorted by key hash; never nil.
	Entries []aliasEntry
	// OtherKeyHashes are hashes the sender knows but sends no alias for:
	// filtered rows and configured keys without an alias row, never a
	// secret's hash; sorted, deduplicated, at most maxOtherKeyHashes.
	OtherKeyHashes []string
	// AdminKeyHashes are the hashes of the values this build verified as the
	// admin key: a configured client key, a secret or a part of an alias.
	// They are never sent; the caller remembers them so they stay unsent
	// after the key leaves CPA's client list or the configuration, also for
	// an alias row created later; the hash of the Management Key or the
	// service key only by a fingerprint sealed with the data key
	// (newFingerprints). Sorted.
	AdminKeyHashes []string
	// Filtered counts alias rows dropped as invalid or credential-like; each
	// row counts once.
	Filtered int
}

// buildAliasSnapshot turns the local alias table into the snapshot sent to
// the receiver. Invalid rows are dropped first, then every alias that could
// be a credential: one that equals or contains a configured raw client key or
// another secret, contains the admin key, hashes to a known key hash, or looks
// like a token. rawKeys is the full list of configured client keys; the
// caller must not build a snapshot without it. secrets are other credentials
// the sender holds in plaintext (the CPA Management Key, the receiver service
// key, the admin key from the configuration): they only filter, and no hash
// of theirs is sent, even when one is also configured as a client key (its
// alias row is then filtered too). remembered are the key hashes earlier
// builds found to be the admin key's (AdminKeyHashes): an alias row with one
// is filtered and the hash is never sent, whether or not the key is still
// configured, and a part of an alias with one is a secret like the Management
// Key, also after a reset to another admin key; nil remembers nothing.
// isAdminKey reports whether a value is the Manager admin key, which is
// stored only as a salted hash; nil matches nothing. A client key or a secret
// it verifies becomes a secret like the Management Key and is remembered
// (AdminKeyHashes); until one does, every part of an alias is checked with
// it, so an alias that contains the admin key is found, and the key it holds
// is treated and remembered the same way. Those searches check every alias
// row, so they stop when ctx is done and return ctx's error with a snapshot
// that holds only the AdminKeyHashes verified until then.
func buildAliasSnapshot(ctx context.Context, aliases []appmodel.APIKeyAlias, rawKeys, secrets []string, remembered rememberedKeys, isAdminKey func(string) bool) (aliasSnapshot, error) {
	// adminHashes are the hashes of the values isAdminKey verified. The
	// unsalted hash of the admin key would let the receiver test guesses of
	// it offline, so it is never sent.
	adminHashes := make(map[string]struct{})
	isAdmin := func(value string) bool {
		if isAdminKey == nil || !isAdminKey(value) {
			return false
		}
		adminHashes[keyHashOf(value)] = struct{}{}
		return true
	}
	trimmedKeys := make([]string, 0, len(rawKeys)+len(secrets))
	secretHashes := make(map[string]struct{}, len(secrets))
	addSecret := func(secret string) {
		trimmedKeys = append(trimmedKeys, secret)
		secretHashes[keyHashOf(secret)] = struct{}{}
	}
	for _, raw := range secrets {
		if secret := strings.TrimSpace(raw); secret != "" {
			addSecret(secret)
			// The admin key of the configuration is remembered too, so its
			// hash stays unsent once the configuration no longer names it.
			isAdmin(secret)
		}
	}
	configuredHashes := make(map[string]struct{}, len(rawKeys))
	for _, raw := range rawKeys {
		key := strings.TrimSpace(raw)
		if key == "" {
			continue
		}
		trimmedKeys = append(trimmedKeys, key)
		hash := keyHashOf(key)
		configuredHashes[hash] = struct{}{}
		// A reused admin key is a secret like the Management Key.
		if isAdmin(key) {
			secretHashes[hash] = struct{}{}
		}
	}
	// An alias that contains the admin key, or a key an earlier build found
	// to be the admin key's (also before a reset of the admin key), gives it
	// away in plaintext: the key then filters like the Management Key, so
	// every alias that contains it is dropped, whatever the row order. A key
	// a secret, a client key or an alias gave in plaintext is among
	// trimmedKeys, so an alias that contains it is filtered already
	// (isCredentialAlias) and it is no longer searched for: there is one
	// admin key, and only the remembered keys no plaintext gave are left.
	plainHashes := slices.Concat(slices.Collect(maps.Keys(secretHashes)), slices.Collect(maps.Keys(configuredHashes)))
	unresolved := remembered.without(plainHashes...)
	reveal := func(key string) {
		addSecret(key)
		unresolved = unresolved.without(keyHashOf(key))
	}
	for _, row := range aliases {
		searchAdmin := isAdminKey != nil && len(adminHashes) == 0
		if !searchAdmin && len(unresolved) == 0 {
			break
		}
		// Each alias costs up to a few milliseconds: a large table must not
		// hold up a cancelled run's status write. The admin keys verified
		// so far are still returned, for the caller to remember.
		if err := ctx.Err(); err != nil {
			return aliasSnapshot{AdminKeyHashes: slices.Sorted(maps.Keys(adminHashes))}, err
		}
		for _, alias := range aliasForms(row.Alias) {
			if isAdminKey != nil && len(adminHashes) == 0 {
				if adminKey, found := containedAdminKey(alias, isAdmin); found {
					reveal(adminKey)
				}
			}
			if len(unresolved) > 0 {
				formerAdmin := func(part string) bool { return unresolved.matches(keyHashOf(part)) }
				if adminKey, found := containedAdminKey(alias, formerAdmin); found {
					reveal(adminKey)
				}
			}
		}
	}

	knownHashes := make(map[string]struct{}, len(configuredHashes)+len(aliases))
	for hash := range configuredHashes {
		knownHashes[hash] = struct{}{}
	}
	rowHashes := make(map[string]struct{}, len(aliases))
	for _, row := range aliases {
		hash := strings.ToLower(row.APIKeyHash)
		knownHashes[hash] = struct{}{}
		rowHashes[hash] = struct{}{}
	}
	// A hash an earlier build found to be the admin key's stays unsent.
	if len(remembered) > 0 {
		for hash := range knownHashes {
			if remembered.matches(hash) {
				secretHashes[hash] = struct{}{}
			}
		}
	}

	snapshot := aliasSnapshot{Entries: []aliasEntry{}}
	sent := make(map[string]struct{}, len(aliases))
	other := make(map[string]struct{})
	for _, row := range aliases {
		hash := strings.ToLower(row.APIKeyHash)
		alias := trimJSSpace(row.Alias)
		_, duplicate := sent[hash]
		_, secretKey := secretHashes[hash]
		credential := func(form string) bool { return isCredentialAlias(form, trimmedKeys, knownHashes) }
		if !keyHashPattern.MatchString(hash) || duplicate || !validAliasText(alias) || row.UpdatedAtMS <= 0 ||
			secretKey || slices.ContainsFunc(aliasForms(row.Alias), credential) {
			snapshot.Filtered++
			if keyHashPattern.MatchString(hash) {
				other[hash] = struct{}{}
			}
			continue
		}
		sent[hash] = struct{}{}
		snapshot.Entries = append(snapshot.Entries, aliasEntry{KeyHash: hash, Alias: alias, UpdatedAtMs: row.UpdatedAtMS})
	}
	for hash := range configuredHashes {
		if _, hasRow := rowHashes[hash]; !hasRow {
			other[hash] = struct{}{}
		}
	}
	for hash := range sent {
		delete(other, hash)
	}
	for hash := range secretHashes {
		delete(other, hash)
	}

	slices.SortFunc(snapshot.Entries, func(a, b aliasEntry) int { return strings.Compare(a.KeyHash, b.KeyHash) })
	snapshot.OtherKeyHashes = make([]string, 0, len(other))
	for hash := range other {
		snapshot.OtherKeyHashes = append(snapshot.OtherKeyHashes, hash)
	}
	slices.Sort(snapshot.OtherKeyHashes)
	if len(snapshot.OtherKeyHashes) > maxOtherKeyHashes {
		snapshot.OtherKeyHashes = snapshot.OtherKeyHashes[:maxOtherKeyHashes]
	}
	// Every one is remembered, also without an alias row: a row created
	// after the key left CPA's client list must not send it either.
	snapshot.AdminKeyHashes = slices.Sorted(maps.Keys(adminHashes))
	return snapshot, nil
}

// containedAdminKey returns the first part of a trimmed alias that isAdmin
// verifies as an admin key, if any. The key is known only by a salted hash or
// fingerprint, so every part that neither starts nor ends with a space (the
// admin key is trimmed) is checked: at most 7260 checks for an alias of 120
// characters, a few milliseconds. Every alias the local table accepts is
// searched, also one too long for the receiver: that alias is not sent, but
// its row's hash would be unless the key it holds is found. A longer one
// cannot be stored and is not searched.
func containedAdminKey(alias string, isAdmin func(string) bool) (string, bool) {
	if alias == "" || utf8.RuneCountInString(alias) > maxStoredAliasRunes {
		return "", false
	}
	runes := []rune(alias)
	// starts[i] is the byte offset of runes[i]; the last entry ends the alias.
	starts := make([]int, 0, len(runes)+1)
	for offset := range alias {
		starts = append(starts, offset)
	}
	starts = append(starts, len(alias))
	for first := range runes {
		if unicode.IsSpace(runes[first]) {
			continue
		}
		for last := first; last < len(runes); last++ {
			if unicode.IsSpace(runes[last]) {
				continue
			}
			if part := alias[starts[first]:starts[last+1]]; isAdmin(part) {
				return part, true
			}
		}
	}
	return "", false
}

// validAliasText reports whether a trimmed alias fits the receiver: not empty
// and at most maxAliasUnits UTF-16 code units.
func validAliasText(alias string) bool {
	return alias != "" && len(utf16.Encode([]rune(alias))) <= maxAliasUnits
}

// isCredentialAlias reports whether a trimmed alias could be a credential. An
// admin key an alias holds is among trimmedKeys, so that alias contains one.
func isCredentialAlias(alias string, trimmedKeys []string, knownHashes map[string]struct{}) bool {
	for _, key := range trimmedKeys {
		if strings.Contains(alias, key) {
			return true
		}
	}
	if _, known := knownHashes[keyHashOf(alias)]; known {
		return true
	}
	return usage.ContainsCredential(alias) ||
		skKeyPattern.MatchString(alias) ||
		longTokenPattern.MatchString(alias)
}

// aliasForms returns the texts of a stored alias the credential checks look
// at, once when they are equal: the stored text trimmed with strings.TrimSpace,
// as keys, the admin key and key hashes are, and the text sent, trimmed like
// the receiver trims (trimJSSpace). They differ when the alias starts or ends
// with a character only one of them trims, such as U+FEFF: a key that starts
// with it is found only in the stored text, while only the sent text is
// checked against the receiver's limits.
func aliasForms(stored string) []string {
	kept, sent := strings.TrimSpace(stored), trimJSSpace(stored)
	if kept == sent {
		return []string{sent}
	}
	return []string{kept, sent}
}

// trimJSSpace trims like JavaScript's String.prototype.trim: WhiteSpace
// (including U+FEFF and every Zs character) and LineTerminator. It differs
// from strings.TrimSpace, which keeps U+FEFF and trims U+0085.
func trimJSSpace(value string) string {
	return strings.TrimFunc(value, isJSSpace)
}

func isJSSpace(r rune) bool {
	switch r {
	case 0x09, 0x0A, 0x0B, 0x0C, 0x0D, 0x20, 0xA0, 0x1680, 0x2028, 0x2029,
		0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

func keyHashOf(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
