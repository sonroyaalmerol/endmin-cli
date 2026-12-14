package llm_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

func writeKey(t *testing.T, dir, provider, key string, perm os.FileMode) {
	t.Helper()
	keysDir := filepath.Join(dir, llm.KeysDirName)
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keysDir, provider), []byte(key), perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(keysDir, provider), perm); err != nil {
		t.Fatal(err)
	}
}

func TestKeyResolutionOrder(t *testing.T) {
	dir := t.TempDir()
	writeKey(t, dir, "zai", "  file-key\n", 0o600)
	env := map[string]string{
		"ZAI_API_KEY": "generic-key",
		"CUSTOM_ZAI":  "configured-key",
	}
	resolver := llm.KeyResolver{
		Providers: map[string]modelconfig.Provider{"zai": {APIKeyEnv: "CUSTOM_ZAI"}},
		AgentDir:  dir,
		Env: func(name string) string {
			return env[name]
		},
	}
	key, err := resolver.APIKey(context.Background(), "zai")
	if err != nil {
		t.Fatal(err)
	}
	if key != "configured-key" {
		t.Fatalf("key = %q, want the configured env var", key)
	}
	delete(env, "CUSTOM_ZAI")
	key, err = resolver.APIKey(context.Background(), "zai")
	if err != nil {
		t.Fatal(err)
	}
	if key != "generic-key" {
		t.Fatalf("key = %q, want <PROVIDER>_API_KEY", key)
	}
	delete(env, "ZAI_API_KEY")
	key, err = resolver.APIKey(context.Background(), "zai")
	if err != nil {
		t.Fatal(err)
	}
	if key != "file-key" {
		t.Fatalf("key = %q, want the trimmed file key", key)
	}
}

func TestKeyFileMustBePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits do not exist on Windows")
	}
	dir := t.TempDir()
	writeKey(t, dir, "zai", "file-key", 0o644)
	resolver := llm.KeyResolver{AgentDir: dir, Env: func(string) string { return "" }}
	_, err := resolver.APIKey(context.Background(), "zai")
	if !errors.Is(err, llm.ErrKeyFileMode) {
		t.Fatalf("err = %v, want ErrKeyFileMode", err)
	}
}

func TestKeyFileMissing(t *testing.T) {
	resolver := llm.KeyResolver{AgentDir: t.TempDir(), Env: func(string) string { return "" }}
	_, err := resolver.APIKey(context.Background(), "zai")
	if !errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("err = %v, want ErrNoKey", err)
	}
	if _, err := (llm.KeyResolver{Env: func(string) string { return "" }}).APIKey(context.Background(), "zai"); !errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("no agent dir err = %v, want ErrNoKey", err)
	}
}

func TestKeyResolutionRejectsPathLikeProviders(t *testing.T) {
	resolver := llm.KeyResolver{AgentDir: t.TempDir(), Env: func(string) string { return "" }}
	for _, provider := range []string{"", "..", "../zai", `a\b`} {
		if _, err := resolver.APIKey(context.Background(), provider); !errors.Is(err, llm.ErrUnknownProvider) {
			t.Fatalf("provider %q err = %v, want ErrUnknownProvider", provider, err)
		}
	}
}

func TestKeyResolutionNeedsAContext(t *testing.T) {
	resolver := llm.KeyResolver{Env: func(string) string { return "" }}
	var nilCtx context.Context
	if _, err := resolver.APIKey(nilCtx, "zai"); !errors.Is(err, llm.ErrNilContext) {
		t.Fatalf("err = %v, want ErrNilContext", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := resolver.APIKey(ctx, "zai"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

type secretSource map[string]string

func (s secretSource) Secret(name string) (string, bool, error) {
	value, ok := s[name]
	return value, ok, nil
}

type failingSource struct{}

func (failingSource) Secret(string) (string, bool, error) {
	return "", false, errors.New("secret lookup failed")
}

func TestKeyResolutionPrefersTheSecret(t *testing.T) {
	dir := t.TempDir()
	writeKey(t, dir, "zai", "file-key", 0o600)
	resolver := llm.KeyResolver{
		Providers: map[string]modelconfig.Provider{"zai": {APIKeyEnv: "CUSTOM_ZAI"}},
		AgentDir:  dir,
		Env:       func(string) string { return "env-key" },
		Secrets:   secretSource{"provider/zai": "  secret-key\n"},
	}
	key, err := resolver.APIKey(context.Background(), "zai")
	if err != nil {
		t.Fatal(err)
	}
	if key != "secret-key" {
		t.Fatalf("key = %q, want the trimmed secret", key)
	}
}

func TestKeyResolutionWithoutASecretNeverFallsBack(t *testing.T) {
	dir := t.TempDir()
	writeKey(t, dir, "zai", "file-key", 0o600)
	resolver := llm.KeyResolver{
		AgentDir: dir,
		Env:      func(string) string { return "env-key" },
		Secrets:  secretSource{},
	}
	if _, err := resolver.APIKey(context.Background(), "zai"); !errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("err = %v, want ErrNoKey", err)
	}
	if _, err := (llm.KeyResolver{Secrets: secretSource{"provider/zai": "  "}}).APIKey(context.Background(), "zai"); !errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("blank secret err = %v, want ErrNoKey", err)
	}
}

func TestKeyResolutionReportsSecretErrors(t *testing.T) {
	resolver := llm.KeyResolver{Env: func(string) string { return "env-key" }, Secrets: failingSource{}}
	if _, err := resolver.APIKey(context.Background(), "zai"); err == nil || errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("err = %v, want the secret lookup failure", err)
	}
	if _, err := resolver.APIKey(context.Background(), "../zai"); !errors.Is(err, llm.ErrUnknownProvider) {
		t.Fatalf("err = %v, want ErrUnknownProvider", err)
	}
}
