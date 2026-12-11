package llm_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
