package usageexport

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

const (
	// maxAliasUnits is the receiver's alias limit in UTF-16 code units
	// (JavaScript string length).
	maxAliasUnits = 120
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

// aliasSnapshot is the sendable alias picture of this source. It carries no
// alias text or hash outside Entries and OtherKeyHashes, so its counts are
// safe to log and store.
type aliasSnapshot struct {
	// Entries are the aliases to send, sorted by key hash; never nil.
	Entries []aliasEntry
	// OtherKeyHashes are hashes the sender knows but sends no alias for:
	// filtered rows and configured keys without an alias row; sorted,
	// deduplicated, at most maxOtherKeyHashes.
	OtherKeyHashes []string
	// Filtered counts alias rows dropped as invalid or credential-like; each
	// row counts once.
	Filtered int
}

// buildAliasSnapshot turns the local alias table into the snapshot sent to
// the receiver. Invalid rows are dropped first, then every alias that could
// be a credential: one that equals or contains a configured raw client key,
// hashes to a known key hash, or looks like a token. rawKeys is the full list
// of configured client keys; the caller must not build a snapshot without it.
func buildAliasSnapshot(aliases []appmodel.APIKeyAlias, rawKeys []string) aliasSnapshot {
	trimmedKeys := make([]string, 0, len(rawKeys))
	configuredHashes := make(map[string]struct{}, len(rawKeys))
	for _, raw := range rawKeys {
		key := strings.TrimSpace(raw)
		if key == "" {
			continue
		}
		trimmedKeys = append(trimmedKeys, key)
		configuredHashes[keyHashOf(key)] = struct{}{}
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

	snapshot := aliasSnapshot{Entries: []aliasEntry{}}
	sent := make(map[string]struct{}, len(aliases))
	other := make(map[string]struct{})
	for _, row := range aliases {
		hash := strings.ToLower(row.APIKeyHash)
		alias := trimJSSpace(row.Alias)
		_, duplicate := sent[hash]
		if !keyHashPattern.MatchString(hash) || duplicate || !validAliasText(alias) || row.UpdatedAtMS <= 0 ||
			isCredentialAlias(alias, trimmedKeys, knownHashes) {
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

	slices.SortFunc(snapshot.Entries, func(a, b aliasEntry) int { return strings.Compare(a.KeyHash, b.KeyHash) })
	snapshot.OtherKeyHashes = make([]string, 0, len(other))
	for hash := range other {
		snapshot.OtherKeyHashes = append(snapshot.OtherKeyHashes, hash)
	}
	slices.Sort(snapshot.OtherKeyHashes)
	if len(snapshot.OtherKeyHashes) > maxOtherKeyHashes {
		snapshot.OtherKeyHashes = snapshot.OtherKeyHashes[:maxOtherKeyHashes]
	}
	return snapshot
}

// validAliasText reports whether a trimmed alias fits the receiver: not empty
// and at most maxAliasUnits UTF-16 code units.
func validAliasText(alias string) bool {
	return alias != "" && len(utf16.Encode([]rune(alias))) <= maxAliasUnits
}

// isCredentialAlias reports whether a trimmed alias could be a credential.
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
