package usageexport

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"slices"
	"strings"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
)

// Alias sync codes decided before or after the request, next to the request
// codes of putAliases.
const (
	aliasCodeAliasesUnavailable    aliasSyncCode = "aliases_unavailable"
	aliasCodeClientKeysUnavailable aliasSyncCode = "client_keys_unavailable"
	aliasCodeAliasesRejected       aliasSyncCode = "aliases_rejected"
)

// aliasSource reads the local alias table and the admin credential the
// credential filter checks aliases against; *store.Store implements it.
type aliasSource interface {
	LoadAPIKeyAliases(ctx context.Context) ([]appmodel.APIKeyAlias, error)
	LoadAdminCredential(ctx context.Context) (appmodel.AdminCredential, bool, error)
}

// syncAliases sends the complete alias snapshot of the source to the
// receiver's alias endpoint and returns the result to record. It returns nil,
// which keeps the previous alias_sync, when the sync did not run: no alias
// sources, a run that is already cancelled, a receiver that is not
// configured, or a cancellation while it ran. It is best effort: nothing it
// does changes the usage run's outcome. No alias, hash, raw key or receiver
// error text reaches its log line or its result.
func (s *Service) syncAliases(ctx context.Context, settings appmodel.UsageExportSettings) *AliasSyncStatus {
	if s.aliases == nil || s.clientKeys == nil || ctx.Err() != nil {
		return nil
	}
	client, err := newReceiverClient(settings.ReceiverBaseURL, settings.ServiceKey, settings.Source, s.httpClient)
	if err != nil {
		return nil
	}
	client.sleep = s.sleep
	client.now = s.now

	status := &AliasSyncStatus{ReceiverBaseURL: client.baseURL, Source: client.source}
	finish := func(outcome string, code aliasSyncCode) *AliasSyncStatus {
		status.Outcome = outcome
		status.Code = string(code)
		status.At = s.now().UTC()
		logAliasSync(status)
		return status
	}
	cancelled := func() *AliasSyncStatus {
		log.Printf("[usage-export] alias sync: the run was cancelled; the previous alias sync status stays")
		return nil
	}
	settingsChanged := func() *AliasSyncStatus {
		if ctx.Err() != nil {
			return cancelled()
		}
		log.Printf("[usage-export] alias sync: the receiver settings changed during the run; nothing was sent and the previous alias sync status stays")
		return nil
	}

	// The run's service key filters the aliases, so it must be the
	// configured one from before the aliases are read until every input is:
	// a key saved meanwhile could be in an alias, and would go to the run's
	// receiver unfiltered. The revision also catches a save that a later
	// one reverted, such as a switch to another receiver and back.
	revision, configured := s.configuredRevision(ctx, settings)
	if !configured {
		return settingsChanged()
	}

	// The read errors are not logged: a CPA answer could carry a raw key.
	rows, err := s.aliases.LoadAPIKeyAliases(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return cancelled()
		}
		return finish(AliasOutcomeSkipped, aliasCodeAliasesUnavailable)
	}
	// generatedAt is the time the alias list was read: the receiver orders
	// snapshots of a source by it.
	generatedAt := formatGeneratedAt(s.now())
	// A custom admin key may look like plain text, so an alias that contains
	// the admin key is filtered; without the credential the filter is
	// incomplete and nothing is sent. No credential yet means no admin key to
	// leak.
	admin, hasAdmin, err := s.aliases.LoadAdminCredential(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return cancelled()
		}
		return finish(AliasOutcomeSkipped, aliasCodeAliasesUnavailable)
	}
	var isAdminKey func(string) bool
	if hasAdmin {
		isAdminKey = func(alias string) bool { return security.VerifyAdminKey(admin, alias) }
	}
	// The admin key fingerprints earlier syncs remembered: without them a
	// retired client key that was the admin key could have its alias row's
	// hash sent.
	state, err := loadState(ctx, s.store)
	if err != nil {
		if ctx.Err() != nil {
			return cancelled()
		}
		return finish(AliasOutcomeSkipped, aliasCodeAliasesUnavailable)
	}
	keys, err := s.clientKeys(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return cancelled()
		}
		// Without the raw keys the credential filter is incomplete, so
		// nothing is sent.
		return finish(AliasOutcomeSkipped, aliasCodeClientKeysUnavailable)
	}
	if current, ok := s.configuredRevision(ctx, settings); !ok || current != revision {
		return settingsChanged()
	}

	// A fingerprint a failed write left pending counts as remembered too.
	remembered, sealed := s.readFingerprints(mergeFingerprints(state.AdminKeyFingerprints, s.pendingAdminKeys))
	// The Management Key, the service key and a configured admin key are
	// secrets the sync holds too: an alias that contains one is filtered, but
	// no hash of theirs is sent.
	snapshot, err := buildAliasSnapshot(ctx, rows, keys.ClientKeys, []string{keys.ManagementKey, settings.ServiceKey, s.adminKey}, remembered, isAdminKey)
	live := liveSecretHashes(keys.ManagementKey, settings.ServiceKey)
	found := s.newFingerprints(snapshot.AdminKeyHashes, live, remembered, sealed)
	if err != nil {
		// A cancelled build still names the admin keys it verified, such as
		// the admin key of a configuration the next start may no longer
		// have: the run's status write stores them (recordRun).
		s.pendingAdminKeys = mergeFingerprints(s.pendingAdminKeys, found)
		return cancelled()
	}
	s.rememberAdminKeys(ctx, state.AdminKeyFingerprints, found, live)
	status.Filtered = snapshot.Filtered
	result, code, err := client.putAliases(ctx, aliasRequest{
		GeneratedAt:    generatedAt,
		Aliases:        snapshot.Entries,
		OtherKeyHashes: snapshot.OtherKeyHashes,
	})
	switch {
	case err != nil:
		return cancelled()
	case code == aliasCodeTooManyAliases || code == aliasCodeBodyTooLarge:
		return finish(AliasOutcomeSkipped, code)
	case code != "":
		return finish(AliasOutcomeWarning, code)
	}

	status.Sent = len(snapshot.Entries)
	status.Stored = result.Stored
	status.Removed = result.Removed
	status.Rejected = result.Rejected
	switch {
	case result.Stale:
		return finish(AliasOutcomeStale, "")
	case result.Rejected > 0:
		return finish(AliasOutcomeWarning, aliasCodeAliasesRejected)
	default:
		return finish(AliasOutcomeOK, "")
	}
}

// configuredRevision returns the revision of the stored settings when they
// still send to the receiver and source of the run with its service key;
// every save raises it. A failed read counts as changed.
func (s *Service) configuredRevision(ctx context.Context, used appmodel.UsageExportSettings) (int64, bool) {
	current, _, err := s.store.LoadUsageExportSettings(ctx)
	if err != nil || !sameReceiver(current, used) || current.ServiceKey != used.ServiceKey {
		return 0, false
	}
	return current.Revision, true
}

// liveSecretHashes returns the hashes of the Management Key and the service
// key. Both keys are stored encrypted with the data key and stay valid across
// an admin key reset and after the configuration moves to another CPA or
// receiver, so a plain fingerprint of one would let a copy of the database
// test guesses of a key that may still work. The admin key fingerprint of one
// is therefore sealed with the data key (newFingerprints), and a plain one is
// dropped.
func liveSecretHashes(secrets ...string) []string {
	var hashes []string
	for _, raw := range secrets {
		if secret := strings.TrimSpace(raw); secret != "" {
			hashes = append(hashes, keyHashOf(secret))
		}
	}
	return hashes
}

// newFingerprints returns the fingerprints to store for the admin key hashes
// of a snapshot that no fingerprint remembers yet. The hash of a live secret
// (liveSecretHashes) gets a sealed one instead, also when only a plain one
// remembers it, which rememberAdminKeys then drops: the key stays remembered
// after an admin key reset and after it is no longer configured, also when
// no alias row holds its hash, while a copy of the database without the data
// key cannot test guesses of it. Without a data key protector it gets none.
func (s *Service) newFingerprints(adminHashes, live []string, remembered, sealed rememberedKeys) []string {
	var found []string
	for _, hash := range adminHashes {
		if !slices.Contains(live, hash) && !remembered.matches(hash) {
			found = append(found, newAdminKeyFingerprint(hash))
		}
	}
	for _, hash := range live {
		if sealed.matches(hash) || (!slices.Contains(adminHashes, hash) && !remembered.matches(hash)) {
			continue
		}
		if fingerprint, ok := s.sealFingerprint(newAdminKeyFingerprint(hash)); ok {
			found = append(found, fingerprint)
		}
	}
	return found
}

// sealFingerprint encrypts a fingerprint with the data key, as the
// Management Key and the service key are stored. It reports false without a
// protector or when the encryption fails.
func (s *Service) sealFingerprint(fingerprint string) (string, bool) {
	if s.protector == nil {
		return "", false
	}
	sealed, err := s.protector.ProtectString(fingerprint)
	if err != nil || !security.IsProtected(sealed) {
		return "", false
	}
	return sealed, true
}

// readFingerprints reads stored fingerprints: a plain one as it is, a sealed
// one (sealFingerprint) opened with the data key. all holds both, sealed only
// the opened ones. A sealed one that cannot be opened, as after the data key
// was replaced, matches nothing but stays stored.
func (s *Service) readFingerprints(entries []string) (all, sealed rememberedKeys) {
	for _, entry := range entries {
		if !security.IsProtected(entry) {
			all = append(all, parseFingerprints([]string{entry})...)
			continue
		}
		if s.protector == nil {
			continue
		}
		opened, err := s.protector.UnprotectString(entry)
		if err != nil {
			continue
		}
		keys := parseFingerprints([]string{opened})
		all = append(all, keys...)
		sealed = append(sealed, keys...)
	}
	return all, sealed
}

// rememberAdminKeys stores the admin key fingerprints a snapshot found, and
// those an earlier failed write left pending, next to the stored ones, so the
// hashes stay unsent once the key leaves CPA's client list. It drops the
// plain fingerprints made for one of forget, stored or pending; a sealed one
// stays. It writes only when one is new or dropped. A fingerprint whose write
// fails stays pending in memory: later syncs treat it as remembered and write
// it again, and the run's status write stores it too (recordRun).
func (s *Service) rememberAdminKeys(ctx context.Context, stored, found, forget []string) {
	forgotten := func(fingerprint string) bool {
		return !security.IsProtected(fingerprint) && slices.ContainsFunc(forget, parseFingerprints([]string{fingerprint}).matches)
	}
	pending := slices.DeleteFunc(mergeFingerprints(s.pendingAdminKeys, found), func(fingerprint string) bool {
		return slices.Contains(stored, fingerprint) || forgotten(fingerprint)
	})
	s.pendingAdminKeys = pending
	if len(pending) == 0 && !slices.ContainsFunc(stored, forgotten) {
		return
	}
	// Read again: the state is written as a whole.
	state, err := loadState(ctx, s.store)
	if err == nil {
		state.AdminKeyFingerprints = slices.DeleteFunc(mergeFingerprints(state.AdminKeyFingerprints, pending), forgotten)
		var data []byte
		if data, err = json.Marshal(state); err == nil {
			err = s.store.SaveUsageExportState(ctx, data)
		}
	}
	if err != nil {
		log.Printf("[usage-export] alias sync: storing the admin key fingerprints failed; a new one keeps its hash unsent and the run's status write stores it, a dropped one is dropped by a later sync")
		return
	}
	s.pendingAdminKeys = nil
}

// newAdminKeyFingerprint returns the fingerprint a key hash found to be the
// admin key's is remembered by in the stored state: "<salt>.<mac>" in hex, a
// random salt and an HMAC of the hash keyed by it. The state therefore holds
// no unsalted digest of the admin key, and testing a guess against a
// fingerprint costs what testing it against the admin credential does. It
// does not depend on the admin credential, so a reset of the admin key, also
// to the same key, keeps it: a key that was the admin key once stays unsent.
func newAdminKeyFingerprint(hash string) string {
	salt := make([]byte, 16)
	// crypto/rand never fails.
	_, _ = rand.Read(salt)
	return hex.EncodeToString(salt) + "." + fingerprintMAC(salt, hash)
}

// rememberedKeys are admin key fingerprints (newAdminKeyFingerprint) with their
// salts decoded once: the alias sync checks the hash of every part of an
// alias against them. Nil remembers nothing.
type rememberedKeys []rememberedKey

type rememberedKey struct {
	salt []byte
	mac  string
}

// parseFingerprints reads plain fingerprints. An entry of another form, a
// sealed one included, is skipped, so it matches nothing.
func parseFingerprints(fingerprints []string) rememberedKeys {
	var keys rememberedKeys
	for _, entry := range fingerprints {
		saltHex, mac, ok := strings.Cut(entry, ".")
		if !ok {
			continue
		}
		if salt, err := hex.DecodeString(saltHex); err == nil && len(salt) > 0 {
			keys = append(keys, rememberedKey{salt: salt, mac: mac})
		}
	}
	return keys
}

// matches reports whether one of the fingerprints was made for hash.
func (r rememberedKeys) matches(hash string) bool {
	for _, key := range r {
		if key.matches(hash) {
			return true
		}
	}
	return false
}

// without returns the fingerprints made for none of hashes.
func (r rememberedKeys) without(hashes ...string) rememberedKeys {
	var rest rememberedKeys
	for _, key := range r {
		if !slices.ContainsFunc(hashes, key.matches) {
			rest = append(rest, key)
		}
	}
	return rest
}

func (k rememberedKey) matches(hash string) bool {
	return hmac.Equal([]byte(k.mac), []byte(fingerprintMAC(k.salt, hash)))
}

func fingerprintMAC(salt []byte, hash string) string {
	mac := hmac.New(sha256.New, salt)
	_, _ = mac.Write([]byte("cpa-manager-plus usage-export admin key\x00" + strings.ToLower(hash)))
	return hex.EncodeToString(mac.Sum(nil))
}

// mergeFingerprints returns the sorted union of two fingerprint lists.
func mergeFingerprints(a, b []string) []string {
	merged := slices.Concat(a, b)
	slices.Sort(merged)
	return slices.Compact(merged)
}

// logAliasSync writes the one log line of a finished alias sync. A stale
// snapshot is a normal outcome (a newer one already reached the receiver).
func logAliasSync(status *AliasSyncStatus) {
	code := status.Code
	if code == "" {
		code = "none"
	}
	log.Printf("[usage-export] alias sync: outcome=%s code=%s sent=%d filtered=%d stored=%d removed=%d rejected=%d",
		status.Outcome, code, status.Sent, status.Filtered, status.Stored, status.Removed, status.Rejected)
}
