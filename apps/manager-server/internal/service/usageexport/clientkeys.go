package usageexport

import (
	"context"
	"errors"
	"fmt"
	"strings"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/cpa"
)

// setupResolver resolves the CPA connection (managerconfig.Service satisfies
// it; store.Setup is an alias of appmodel.Setup).
type setupResolver interface {
	ResolveSetup(ctx context.Context) (appmodel.Setup, bool, error)
}

// ClientKeysFromSetup returns a reader of the configured raw client keys that
// resolves the CPA connection on every call and reads the key list strictly
// (cpa.FetchClientKeys). A missing or incomplete setup is an error, so the
// alias sync never sends a snapshot without the "contains a raw key" filter.
func ClientKeysFromSetup(resolver setupResolver) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		if resolver == nil {
			return nil, errors.New("CPA setup resolver is not configured")
		}
		setup, ok, err := resolver.ResolveSetup(ctx)
		if err != nil {
			return nil, fmt.Errorf("resolve CPA setup: %w", err)
		}
		if !ok {
			return nil, errors.New("CPA setup is not configured")
		}
		if strings.TrimSpace(setup.CPAUpstreamURL) == "" {
			return nil, errors.New("CPA base URL is not configured")
		}
		if strings.TrimSpace(setup.ManagementKey) == "" {
			return nil, errors.New("CPA management key is not configured")
		}
		keys, err := cpa.FetchClientKeys(ctx, setup.CPAUpstreamURL, setup.ManagementKey)
		if err != nil {
			return nil, fmt.Errorf("read CPA client keys: %w", err)
		}
		return keys, nil
	}
}
