package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agyoauth"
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

func TestResolveDriver(t *testing.T) {
	cases := []struct {
		name    string
		doc     string
		value   string
		overlay map[string]string
		want    string
	}{
		{name: "default", want: driverAgy},
		{name: "model config", doc: `{"driver":"acp"}`, want: driverACP},
		{name: "db wins over the model config", doc: `{"driver":"acp"}`, value: "api", want: driverAPI},
		{name: "flag wins over the db", value: "api", overlay: map[string]string{"driver": "acp"}, want: driverACP},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newStore(t)
			if tc.doc != "" {
				if err := store.SetModelConfig([]byte(tc.doc)); err != nil {
					t.Fatalf("set the model config: %v", err)
				}
			}
			if tc.value != "" {
				if err := store.Set("driver", tc.value); err != nil {
					t.Fatalf("set the driver: %v", err)
				}
			}
			effective := store
			if tc.overlay != nil {
				var err error
				effective, err = store.WithOverlay(tc.overlay)
				if err != nil {
					t.Fatalf("overlay: %v", err)
				}
			}
			got, err := resolveDriver(effective)
			if err != nil {
				t.Fatalf("resolveDriver: %v", err)
			}
			if got != tc.want {
				t.Fatalf("resolveDriver() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDriverOption(t *testing.T) {
	cases := []struct {
		name    string
		driver  string
		command string
		wantErr bool
	}{
		{name: "agy", driver: driverAgy},
		{name: "acp", driver: driverACP, command: "node server.js"},
		{name: "api", driver: driverAPI},
		{name: "acp missing command", driver: driverACP, wantErr: true},
		{name: "unknown", driver: "bogus", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			option, err := driverOption(tc.driver, tc.command, "/usr/local/bin/agy")
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if option == nil {
				t.Fatal("expected option")
			}
		})
	}
}

func TestRunBridgeRequiresSocket(t *testing.T) {
	err := run([]string{"mcp-bridge"})
	if err == nil || err.Error() != "mcp-bridge: --socket is required" {
		t.Fatalf("run(mcp-bridge) error = %v", err)
	}
}

func TestParseFlagsDefaults(t *testing.T) {
	cfg, _, err := parseFlags(nil)
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if cfg.oidcIssuer != "" || cfg.antigravity != "own" || cfg.tenantDriver != "agy" {
		t.Fatalf("defaults = %+v", cfg)
	}
	if cfg.sessionTTL != 168*time.Hour {
		t.Fatalf("session TTL = %v", cfg.sessionTTL)
	}
	if cfg.secureCookies {
		t.Fatal("cookies are Secure without an https external URL")
	}
}

func TestParseFlagsSecureCookiesFromExternalURL(t *testing.T) {
	cfg, _, err := parseFlags([]string{
		"--oidc-issuer", "https://id.example.test",
		"--oidc-client-id", "endmin-web",
		"--external-url", "https://agents.example.test",
	})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if !cfg.secureCookies {
		t.Fatal("cookies are not Secure with an https external URL")
	}
	disabled, _, err := parseFlags([]string{
		"--oidc-issuer", "https://id.example.test",
		"--oidc-client-id", "endmin-web",
		"--external-url", "https://agents.example.test",
		"--secure-cookies=false",
	})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if disabled.secureCookies {
		t.Fatal("--secure-cookies=false was ignored")
	}
	plain, _, err := parseFlags([]string{
		"--oidc-issuer", "https://id.example.test",
		"--oidc-client-id", "endmin-web",
		"--external-url", "http://localhost:7878",
	})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if plain.secureCookies {
		t.Fatal("cookies are Secure with an http external URL")
	}
}

func TestParseFlagsValidatesMultiUserConfig(t *testing.T) {
	cases := [][]string{
		{"--oidc-issuer", "https://id.example.test"},
		{"--oidc-issuer", "https://id.example.test", "--oidc-client-id", "endmin-web"},
		{"--oidc-issuer", "https://id.example.test", "--oidc-client-id", "endmin-web", "--external-url", "not-a-url"},
		{"--oidc-issuer", "https://id.example.test", "--oidc-client-id", "endmin-web", "--external-url", "https://agents.example.test", "--antigravity", "bogus"},
		{"--oidc-issuer", "https://id.example.test", "--oidc-client-id", "endmin-web", "--external-url", "https://agents.example.test", "--tenant-driver", "acp"},
		{"--oidc-issuer", "https://id.example.test", "--oidc-client-id", "endmin-web", "--external-url", "https://agents.example.test", "--session-ttl", "0s"},
	}
	for _, args := range cases {
		if _, _, err := parseFlags(args); err == nil {
			t.Errorf("parseFlags(%v) succeeded, want an error", args)
		}
	}
}

func TestParseFlagsReadsClientSecret(t *testing.T) {
	t.Setenv(clientSecretEnv, "")
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("  file-secret\n"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	base := []string{
		"--oidc-issuer", "https://id.example.test",
		"--oidc-client-id", "endmin-web",
		"--external-url", "https://agents.example.test",
	}
	cfg, _, err := parseFlags(append(base, "--oidc-client-secret-file", path))
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if cfg.oidcSecret != "file-secret" {
		t.Fatalf("secret = %q", cfg.oidcSecret)
	}
	t.Setenv(clientSecretEnv, "env-secret")
	fromEnv, _, err := parseFlags(base)
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if fromEnv.oidcSecret != "env-secret" {
		t.Fatalf("secret = %q", fromEnv.oidcSecret)
	}
	if _, _, err := parseFlags(append(base, "--oidc-client-secret-file", filepath.Join(t.TempDir(), "missing"))); err == nil {
		t.Fatal("parseFlags accepted a missing secret file")
	}
}

func TestParseFlagsAntigravityOAuth(t *testing.T) {
	t.Setenv(antigravityClientIDEnv, "")
	t.Setenv(antigravitySecretEnv, "")
	cfg, _, err := parseFlags(nil)
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if cfg.agyClientID != agyoauth.ConsumerClientID || cfg.agySecret != "" {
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

func TestParseFlagsScopesAndClaims(t *testing.T) {
	cfg, _, err := parseFlags([]string{
		"--oidc-issuer", "https://id.example.test",
		"--oidc-client-id", "endmin-web",
		"--external-url", "https://agents.example.test",
		"--oidc-scopes", "openid",
		"--oidc-scopes", "offline_access",
		"--oidc-admin-claim", "groups",
		"--oidc-admin-values", "endmin-admins",
	})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if len(cfg.scopes) != 2 || cfg.scopes[1] != "offline_access" {
		t.Fatalf("scopes = %v", cfg.scopes)
	}
	if cfg.adminClaim != "groups" || len(cfg.adminValues) != 1 || cfg.adminValues[0] != "endmin-admins" {
		t.Fatalf("admin config = %+v", cfg)
	}
}

func TestParseFlagsProviderAllow(t *testing.T) {
	t.Setenv("ENDMIN_PROVIDER_ALLOW_CIDR", "")
	base := []string{
		"--oidc-issuer", "https://id.example.test",
		"--oidc-client-id", "endmin-web",
		"--external-url", "https://agents.example.test",
	}
	args := append(slices.Clone(base), "--provider-allow-cidr", "10.0.0.5", "--provider-allow-cidr", "fd00::/8")
	cfg, _, err := parseFlags(args)
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	prefixes, err := parseAllow(cfg.providerAllow)
	if err != nil {
		t.Fatalf("parseAllow: %v", err)
	}
	if len(prefixes) != 2 {
		t.Fatalf("prefixes = %v, want 2", prefixes)
	}
	if prefixes[0].String() != "10.0.0.5/32" || prefixes[1].String() != "fd00::/8" {
		t.Fatalf("prefixes = %v", prefixes)
	}
	if _, _, err := parseFlags(append(slices.Clone(base), "--provider-allow-cidr", "nope")); err == nil {
		t.Fatal("parseFlags accepted an invalid --provider-allow-cidr")
	}
	if _, _, err := parseFlags([]string{"--provider-allow-cidr", "nope"}); err != nil {
		t.Fatalf("single-user parseFlags rejected an invalid --provider-allow-cidr: %v", err)
	}
}

func TestParseFlagsProviderAllowFromEnv(t *testing.T) {
	t.Setenv("ENDMIN_PROVIDER_ALLOW_CIDR", "10.0.0.5, fd00::/8 ,")
	cfg, _, err := parseFlags([]string{
		"--oidc-issuer", "https://id.example.test",
		"--oidc-client-id", "endmin-web",
		"--external-url", "https://agents.example.test",
	})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	prefixes, err := parseAllow(cfg.providerAllow)
	if err != nil {
		t.Fatalf("parseAllow: %v", err)
	}
	if len(prefixes) != 2 {
		t.Fatalf("prefixes = %v, want 2", prefixes)
	}
}

func TestCompanionOption(t *testing.T) {
	cases := []struct {
		name           string
		driver         string
		agyPath        string
		antigravityOff bool
		found          bool
		want           string
	}{
		{name: "agy pairs with api", driver: driverAgy, want: driverAPI},
		{name: "acp pairs with api", driver: driverACP, want: driverAPI},
		{name: "api pairs with agy", driver: driverAPI, found: true, want: driverAgy},
		{name: "api keeps the configured path", driver: driverAPI, agyPath: "/opt/bin/agy", found: true, want: driverAgy},
		{name: "api without the agy cli", driver: driverAPI, want: ""},
		{name: "api with antigravity off", driver: driverAPI, antigravityOff: true, found: true, want: ""},
		{name: "unknown driver", driver: "bogus", found: true, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			original := lookPath
			t.Cleanup(func() { lookPath = original })
			lookPath = func(path string) (string, error) {
				if tc.found && path != "agy" && tc.agyPath == "" {
					t.Fatalf("looked up %q", path)
				}
				if tc.found {
					return path, nil
				}
				return "", os.ErrNotExist
			}
			companion := companionOption(tc.driver, tc.agyPath, tc.antigravityOff)
			if tc.want == "" {
				if companion != nil {
					t.Fatalf("companion = %q, want none", companion.Name())
				}
				return
			}
			if companion == nil || companion.Name() != tc.want {
				t.Fatalf("companion = %v, want %q", companion, tc.want)
			}
		})
	}
}
