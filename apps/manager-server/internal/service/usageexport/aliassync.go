package usageexport

import (
	"context"
	"log"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

// Alias sync codes decided before or after the request, next to the request
// codes of putAliases.
const (
	aliasCodeAliasesUnavailable    aliasSyncCode = "aliases_unavailable"
	aliasCodeClientKeysUnavailable aliasSyncCode = "client_keys_unavailable"
	aliasCodeAliasesRejected       aliasSyncCode = "aliases_rejected"
)

// aliasSource reads the local alias table; *store.Store implements it.
type aliasSource interface {
	LoadAPIKeyAliases(ctx context.Context) ([]appmodel.APIKeyAlias, error)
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
	rawKeys, err := s.clientKeys(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return cancelled()
		}
		// Without the raw keys the credential filter is incomplete, so
		// nothing is sent.
		return finish(AliasOutcomeSkipped, aliasCodeClientKeysUnavailable)
	}

	snapshot := buildAliasSnapshot(rows, rawKeys)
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
