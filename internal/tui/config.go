package tui

import (
	"context"

	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

type Config interface {
	Settings() ([]settings.Entry, error)
	Set(key, value string) (bool, error)
	Unset(key string) (bool, error)
	Chains() ([]configops.Slot, error)
	SetChain(kind, name string, list []string) error
	ResetChain(kind, name string) error
	ResetAllChains() error
	Providers() ([]configops.ProviderStatus, error)
	Catalog(ctx context.Context) ([]configops.Model, error)
	StoredProviders() ([]string, error)
	Login(provider, key string) error
	Logout(provider string) error
	AgyLoginAvailable() bool
	AgyStart() (string, error)
	AgyComplete(ctx context.Context, code string) (string, error)
	AgySaveToken(raw string) error
	AgyConnected() bool
	AgyIdentity() string
	AgyLogout() error
}
