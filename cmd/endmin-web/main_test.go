package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func newStore(t *testing.T) *settings.Store {
	t.Helper()
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	return store
}

func TestParseFlagsRejectsDriverFlags(t *testing.T) {
	for _, name := range []string{"--driver", "--driver-command", "--tenant-driver"} {
		args := []string{name, "api"}
		if _, _, err := parseFlags(args); err == nil {
			t.Errorf("parseFlags(%v) succeeded, want an unknown flag error", args)
		}
	}
}

func TestRunBridgeRequiresSocket(t *testing.T) {
	err := run([]string{"mcp-bridge"})
	if err == nil || err.Error() != "mcp-bridge: --socket is required" {
		t.Fatalf("run(mcp-bridge) error = %v", err)
	}
}

func TestEnsureAgyBypassesLifecycleWhenConfigured(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	store := newStore(t)
	if err := store.Set("agy.path", "  /opt/agy  "); err != nil {
		t.Fatalf("set agy.path: %v", err)
	}
	agyPath, err := settings.EnsureAgy(context.Background(), t.TempDir(), store, logger)
	if err != nil {
		t.Fatalf("ensureAgy: %v", err)
	}
	if agyPath != "/opt/agy" {
		t.Fatalf("ensureAgy = %q, want /opt/agy", agyPath)
	}
}

func TestParseFlagsAntigravityOAuth(t *testing.T) {
	t.Setenv(antigravityClientIDEnv, "")
	t.Setenv(antigravitySecretEnv, "")
	cfg, _, err := parseFlags(nil)
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if cfg.agyClientID != settings.AgyConsumerClientID || cfg.agySecret != "" {
		t.Fatalf("antigravity oauth = %q, %q", cfg.agyClientID, cfg.agySecret)
	}
	t.Setenv(antigravityClientIDEnv, "env-client")
	t.Setenv(antigravitySecretEnv, "env-secret")
	cfg, _, err = parseFlags(nil)
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if cfg.agyClientID != "env-client" || cfg.agySecret != "env-secret" {
		t.Fatalf("antigravity oauth = %q, %q", cfg.agyClientID, cfg.agySecret)
	}
	cfg, _, err = parseFlags([]string{"--antigravity-client-id", "flag-client"})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if cfg.agyClientID != "flag-client" || cfg.agySecret != "env-secret" {
		t.Fatalf("antigravity oauth = %q, %q", cfg.agyClientID, cfg.agySecret)
	}
	path := filepath.Join(t.TempDir(), "agy-secret")
	if err := os.WriteFile(path, []byte("  file-secret\n"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	cfg, _, err = parseFlags([]string{"--antigravity-client-secret-file", path})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if cfg.agySecret != "file-secret" {
		t.Fatalf("antigravity secret = %q", cfg.agySecret)
	}
	if _, _, err := parseFlags([]string{"--antigravity-client-secret-file", filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatal("parseFlags accepted a missing antigravity secret file")
	}
}
