package tui

import (
	"context"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

type Config interface {
	Settings() ([]settings.Entry, error)
	Set(key, value string) (bool, error)
	Unset(key string) (bool, error)
	Chains() ([]settings.ConfigSlot, error)
	SetChain(name string, list []string) error
	ResetChain(name string) error
	ResetAllChains() error
	Providers() ([]settings.ProviderStatus, error)
	Catalog(ctx context.Context) ([]settings.ConfigModel, error)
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
