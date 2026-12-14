package llm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

const (
	KeysDirName   = "keys"
	keyFilePerm   = 0o600
	permOtherBits = 0o077
	secretPrefix  = "provider/"
)

type SecretSource interface {
	Secret(name string) (string, bool, error)
}

type KeyResolver struct {
	Providers map[string]modelconfig.Provider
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
	if err := modelconfig.CheckProviderName(name); err != nil {
		return "", fmt.Errorf("%w: %w", ErrUnknownProvider, err)
	}
	if r.Secrets != nil {
		return r.secretKey(name)
	}
	env := r.Env
	if env == nil {
		env = os.Getenv
	}
	if configured, ok := modelconfig.LookupProvider(r.Providers, name); ok && configured.APIKeyEnv != "" {
		if key := strings.TrimSpace(env(configured.APIKeyEnv)); key != "" {
			return key, nil
		}
	}
	if key := strings.TrimSpace(env(modelconfig.APIKeyEnvName(name))); key != "" {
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
