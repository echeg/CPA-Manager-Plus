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

// CPAKeys is what the alias sync's credential filter reads from CPA.
type CPAKeys struct {
	// ClientKeys are the configured raw client keys.
	ClientKeys []string
	// ManagementKey is the CPA Management Key the client keys were read
	// with. An alias that contains it is filtered too, but unlike a client
	// key its hash is never sent.
	ManagementKey string
}

// ClientKeysFromSetup returns a reader of the configured raw client keys that
// resolves the CPA connection on every call and reads the key list strictly
// (cpa.FetchClientKeys). A missing or incomplete setup is an error, so the
// alias sync never sends a snapshot without the "contains a raw key" filter.
func ClientKeysFromSetup(resolver setupResolver) func(context.Context) (CPAKeys, error) {
	return func(ctx context.Context) (CPAKeys, error) {
		setup, ok, err := resolver.ResolveSetup(ctx)
		if err != nil {
			return CPAKeys{}, fmt.Errorf("resolve CPA setup: %w", err)
		}
		if !ok {
			return CPAKeys{}, errors.New("CPA setup is not configured")
		}
		if strings.TrimSpace(setup.CPAUpstreamURL) == "" {
			return CPAKeys{}, errors.New("CPA base URL is not configured")
		}
		managementKey := strings.TrimSpace(setup.ManagementKey)
		if managementKey == "" {
			return CPAKeys{}, errors.New("CPA management key is not configured")
		}
		keys, err := cpa.FetchClientKeys(ctx, setup.CPAUpstreamURL, setup.ManagementKey)
		if err != nil {
			return CPAKeys{}, fmt.Errorf("read CPA client keys: %w", err)
		}
		return CPAKeys{ClientKeys: keys, ManagementKey: managementKey}, nil
	}
}
