package llm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

type Credential struct {
	Key     string
	Account string
	BaseURL string
}

type AccountSource interface {
	KeySource
	Accounts(provider string) ([]string, error)
	Credential(ctx context.Context, provider, account string) (Credential, error)
}

type accountPinKey struct{}

type accountChooserKey struct{}

func WithAccount(ctx context.Context, provider, account string) context.Context {
	pins := make(map[string]string)
	if existing, ok := ctx.Value(accountPinKey{}).(map[string]string); ok {
		for name, value := range existing {
			pins[name] = value
		}
	}
	pins[provider] = account
	return context.WithValue(ctx, accountPinKey{}, pins)
}

func WithAccounts(ctx context.Context, choose func(provider string) string) context.Context {
	return context.WithValue(ctx, accountChooserKey{}, choose)
}

func PinnedAccount(ctx context.Context, provider string) (string, bool) {
	if ctx == nil {
		return "", false
	}
	pins, ok := ctx.Value(accountPinKey{}).(map[string]string)
	if !ok {
		return "", false
	}
	account, ok := pins[provider]
	return account, ok
}

func AccountFor(ctx context.Context, provider string) string {
	if account, ok := PinnedAccount(ctx, provider); ok {
		return account
	}
	if ctx == nil {
		return ""
	}
	if choose, ok := ctx.Value(accountChooserKey{}).(func(provider string) string); ok && choose != nil {
		return choose(provider)
	}
	return ""
}

const (
	KeysDirName   = "keys"
	keyFilePerm   = 0o600
	permOtherBits = 0o077
	secretPrefix  = "provider/"
)

type SecretSource interface {
	Secret(name string) (string, bool, error)
}

// Renewer is a SecretSource with keys that end, such as those of a sign-in.
// Renew renews the key of a provider when it is about to.
type Renewer interface {
	Renew(ctx context.Context, provider string) error
}

type KeyResolver struct {
	Providers map[string]spec.Provider
	AgentDir  string
	Env       func(string) string
	Secrets   SecretSource
}

func (r KeyResolver) APIKey(ctx context.Context, provider string) (string, error) {
	if ctx == nil {
		return "", ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	name := strings.TrimSpace(provider)
	if err := spec.CheckProviderName(name); err != nil {
		return "", fmt.Errorf("%w: %w", ErrUnknownProvider, err)
	}
	if r.Secrets != nil {
		if accounts, ok := r.Secrets.(AccountSource); ok {
			cred, err := accounts.Credential(ctx, name, AccountFor(ctx, name))
			if err != nil {
				return "", err
			}
			key := strings.TrimSpace(cred.Key)
			if key == "" {
				return "", fmt.Errorf("%w: %s", ErrNoKey, name)
			}
			return key, nil
		}
		if renewer, ok := r.Secrets.(Renewer); ok {
			if err := renewer.Renew(ctx, name); err != nil {
				return "", fmt.Errorf("llm: the key of %s: %w", name, err)
			}
		}
		return r.secretKey(name)
	}
	env := r.Env
	if env == nil {
		env = os.Getenv
	}
	if configured, ok := spec.LookupProvider(r.Providers, name); ok && configured.APIKeyEnv != "" {
		if key := strings.TrimSpace(env(configured.APIKeyEnv)); key != "" {
			return key, nil
		}
	}
	if key := strings.TrimSpace(env(spec.APIKeyEnvName(name))); key != "" {
		return key, nil
	}
	return r.fileKey(name)
}

func (r KeyResolver) secretKey(provider string) (string, error) {
	key, ok, err := r.Secrets.Secret(secretPrefix + provider)
	if err != nil {
		return "", fmt.Errorf("llm: read the secret for %s: %w", provider, err)
	}
	key = strings.TrimSpace(key)
	if !ok || key == "" {
		return "", fmt.Errorf("%w: %s", ErrNoKey, provider)
	}
	return key, nil
}

func (r KeyResolver) fileKey(provider string) (string, error) {
	if strings.TrimSpace(r.AgentDir) == "" {
		return "", fmt.Errorf("%w: %s", ErrNoKey, provider)
	}
	path := filepath.Join(r.AgentDir, KeysDirName, provider)
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("%w: %s", ErrNoKey, provider)
	case err != nil:
		return "", fmt.Errorf("llm: stat the key file for %s: %w", provider, err)
	case !info.Mode().IsRegular():
		return "", fmt.Errorf("llm: the key file for %s is not a regular file", provider)
	case runtime.GOOS != "windows" && info.Mode().Perm()&permOtherBits != 0:
		return "", fmt.Errorf("%w: %s is %04o, want %04o", ErrKeyFileMode, path, info.Mode().Perm(), keyFilePerm)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("llm: read the key file for %s: %w", provider, err)
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", fmt.Errorf("%w: %s", ErrNoKey, provider)
	}
	return key, nil
}
