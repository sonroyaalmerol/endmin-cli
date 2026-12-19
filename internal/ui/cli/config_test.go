package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func configRun(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := Config(t.Context(), args, strings.NewReader(stdin), &out)
	return out.String(), err
}

func TestConfigLsShowsDefaults(t *testing.T) {
	agentDir := t.TempDir()
	out, err := configRun(t, "", "ls", "--agent-dir", agentDir)
	if err != nil {
		t.Fatalf("config ls: %v", err)
	}
	for _, want := range []string{"KEY", "VALUE", "SOURCE", "agy.path", "default", "log.level", "info", "default.effort"} {
		if !strings.Contains(out, want) {
			t.Fatalf("config ls output has no %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "SECRET") {
		t.Fatalf("config ls printed a secret section without secrets:\n%s", out)
	}
	if strings.Contains(out, "driver") {
		t.Fatalf("config ls still prints a driver setting:\n%s", out)
	}
}

func TestConfigSetGetUnset(t *testing.T) {
	agentDir := t.TempDir()
	out, err := configRun(t, "", "set", "--agent-dir", agentDir, "log.level", "debug")
	if err != nil {
		t.Fatalf("config set: %v", err)
	}
	if !strings.Contains(out, "log.level = debug (db)") {
		t.Fatalf("config set output = %q", out)
	}
	if strings.Contains(out, "restart required") {
		t.Fatalf("config set asks for a restart: %q", out)
	}
	out, err = configRun(t, "", "get", "--agent-dir", agentDir, "log.level")
	if err != nil {
		t.Fatalf("config get: %v", err)
	}
	if strings.TrimSpace(out) != "debug (db)" {
		t.Fatalf("config get output = %q", out)
	}
	out, err = configRun(t, "", "unset", "--agent-dir", agentDir, "log.level")
	if err != nil {
		t.Fatalf("config unset: %v", err)
	}
	if strings.TrimSpace(out) != "log.level = info (default)" {
		t.Fatalf("config unset output = %q", out)
	}
}

func TestConfigRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		value string
	}{
		{"an unknown key", "nope", "x"},
		{"an unknown enum value", "log.level", "bogus"},
		{"a bad duration", "cancel.grace", "soon"},
		{"a negative int", "backup.max_mb", "-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agentDir := t.TempDir()
			if _, err := configRun(t, "", "set", "--agent-dir", agentDir, tc.key, tc.value); err == nil {
				t.Fatalf("config set %s = %q succeeded", tc.key, tc.value)
			}
			store, err := settings.Open(agentDir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			entry, err := store.Get(tc.key)
			if tc.key == "nope" {
				if err == nil {
					t.Fatalf("store.Get(nope) = %v", entry)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if entry.Source != settings.SourceDefault {
				t.Fatalf("%s source = %s, want default", tc.key, entry.Source)
			}
		})
	}
}

func TestConfigSecretNeverPrintsTheValue(t *testing.T) {
	agentDir := t.TempDir()
	const secret = "sk-test-super-secret-value-1234"
	out, err := configRun(t, secret+"\n", "secret", "set", "--agent-dir", agentDir, "provider/openai")
	if err != nil {
		t.Fatalf("secret set: %v", err)
	}
	if strings.Contains(out, secret) {
		t.Fatalf("secret set printed the value: %q", out)
	}
	if !strings.Contains(out, "…1234") {
		t.Fatalf("secret set output = %q", out)
	}
	out, err = configRun(t, "", "secret", "ls", "--agent-dir", agentDir)
	if err != nil {
		t.Fatalf("secret ls: %v", err)
	}
	if strings.Contains(out, secret) || !strings.Contains(out, "provider/openai") || !strings.Contains(out, "…1234") {
		t.Fatalf("secret ls output = %q", out)
	}
	out, err = configRun(t, "", "ls", "--agent-dir", agentDir)
	if err != nil {
		t.Fatalf("config ls: %v", err)
	}
	if strings.Contains(out, secret) || !strings.Contains(out, "SECRET") {
		t.Fatalf("config ls output = %q", out)
	}
	out, err = configRun(t, "", "secret", "rm", "--agent-dir", agentDir, "provider/openai")
	if err != nil {
		t.Fatalf("secret rm: %v", err)
	}
	if strings.Contains(out, secret) {
		t.Fatalf("secret rm printed the value: %q", out)
	}
}

func TestConfigSecretRejectsBadNamesAndEmptyValues(t *testing.T) {
	agentDir := t.TempDir()
	if _, err := configRun(t, "value\n", "secret", "set", "--agent-dir", agentDir, "Provider/OpenAI"); err == nil {
		t.Fatal("secret set accepted an invalid name")
	}
	if _, err := configRun(t, "  \n", "secret", "set", "--agent-dir", agentDir, "provider/openai"); err == nil {
		t.Fatal("secret set accepted an empty value")
	}
}

func TestConfigModelsRoundTrip(t *testing.T) {
	agentDir := t.TempDir()
	const doc = `{"maxTokens":{"zai/glm-5":100}}`
	out, err := configRun(t, doc, "models", "import", "--agent-dir", agentDir, "-")
	if err != nil {
		t.Fatalf("models import: %v", err)
	}
	if !strings.Contains(out, "imported") {
		t.Fatalf("models import output = %q", out)
	}
	out, err = configRun(t, "", "models", "export", "--agent-dir", agentDir, "-")
	if err != nil {
		t.Fatalf("models export: %v", err)
	}
	if strings.TrimSpace(out) != doc {
		t.Fatalf("models export = %q, want %q", out, doc)
	}
	target := filepath.Join(agentDir, "models.json")
	if _, err := configRun(t, "", "models", "export", "--agent-dir", agentDir, target); err != nil {
		t.Fatalf("models export file: %v", err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(data)) != doc {
		t.Fatalf("exported file = %q", data)
	}
}

func TestConfigModelsRejectsInvalidJSON(t *testing.T) {
	agentDir := t.TempDir()
	if _, err := configRun(t, `{"maxTokens":`, "models", "import", "--agent-dir", agentDir, "-"); err == nil {
		t.Fatal("models import accepted invalid json")
	}
	out, err := configRun(t, "", "models", "export", "--agent-dir", agentDir, "-")
	if err != nil {
		t.Fatalf("models export: %v", err)
	}
	if strings.TrimSpace(out) != "{}" {
		t.Fatalf("models export after a rejected import = %q", out)
	}
}

func TestConfigImportMigratesLegacyFiles(t *testing.T) {
	t.Setenv("ENDMIN_DRIVER", "")
	t.Setenv("ENDMIN_DRIVER_COMMAND", "")
	t.Setenv("ENDMIN_SKILL_ROOTS", "")
	t.Setenv("ENDMIN_SKILLS", "")
	t.Setenv("BRAVE_API_KEY", "")
	agentDir := t.TempDir()
	if err := os.WriteFile(spec.ModelConfigPath(agentDir), []byte(`{"driver":"acp"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	keysDir := filepath.Join(agentDir, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keysDir, "openai"), []byte("sk-legacy-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := configRun(t, "", "import", "--agent-dir", agentDir)
	if err != nil {
		t.Fatalf("config import: %v", err)
	}
	if !strings.Contains(out, "imported docs/modelconfig") || !strings.Contains(out, "imported secrets/provider/openai") {
		t.Fatalf("config import output = %q", out)
	}
	if strings.Contains(out, "sk-legacy-value") {
		t.Fatalf("config import leaked the secret: %q", out)
	}
	store, err := settings.Open(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if _, ok, err := store.Secret("provider/openai"); err != nil || !ok {
		t.Fatalf("the legacy key was not imported: %v, %v", ok, err)
	}
	out, err = configRun(t, "", "import", "--agent-dir", agentDir)
	if err != nil {
		t.Fatalf("second config import: %v", err)
	}
	if strings.TrimSpace(out) != "" {
		t.Fatalf("second config import output = %q", out)
	}
}

func configAccountFields(t *testing.T, out, provider, slug string) []string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == provider && fields[1] == slug {
			return fields
		}
	}
	t.Fatalf("account %s %s is missing from:\n%s", provider, slug, out)
	return nil
}

func configListsAccount(out, slug string) bool {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == slug {
			return true
		}
	}
	return false
}

func TestConfigAccountAddListsSlugsAndHints(t *testing.T) {
	agentDir := t.TempDir()
	out, err := configRun(t, "sk-work-1234\n", "account", "add", "--agent-dir", agentDir, "openai", "work")
	if err != nil {
		t.Fatalf("config account add work: %v", err)
	}
	if !strings.Contains(out, "added openai work") {
		t.Fatalf("config account add output = %q", out)
	}
	if _, err := configRun(t, "sk-me-5678\n", "account", "add", "--agent-dir", agentDir, "openai", "me"); err != nil {
		t.Fatalf("config account add me: %v", err)
	}
	store, err := settings.Open(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateAccount("openai", "work", "work@example.test", "", ""); err != nil {
		t.Fatalf("update account name: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	out, err = configRun(t, "", "account", "ls", "--agent-dir", agentDir)
	if err != nil {
		t.Fatalf("config account ls: %v", err)
	}
	for _, header := range []string{"PROVIDER", "ACCOUNT", "DEFAULT", "STATUS"} {
		if !strings.Contains(out, header) {
			t.Fatalf("config account ls has no header %q:\n%s", header, out)
		}
	}
	work := configAccountFields(t, out, "openai", "work")
	if want := []string{"openai", "work", "*", "…1234"}; !slices.Equal(work, want) {
		t.Fatalf("work row = %v, want %v", work, want)
	}
	me := configAccountFields(t, out, "openai", "me")
	if want := []string{"openai", "me", "…5678"}; !slices.Equal(me, want) {
		t.Fatalf("me row = %v, want %v", me, want)
	}
	for _, leaked := range []string{"sk-work-1234", "sk-me-5678", "work@example.test"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("config account ls printed %q:\n%s", leaked, out)
		}
	}
}

func TestConfigAccountListFiltersByProvider(t *testing.T) {
	agentDir := t.TempDir()
	if _, err := configRun(t, "sk-openai-1111\n", "account", "add", "--agent-dir", agentDir, "openai", "work"); err != nil {
		t.Fatalf("config account add openai: %v", err)
	}
	if _, err := configRun(t, "sk-zai-2222\n", "account", "add", "--agent-dir", agentDir, "zai", "work"); err != nil {
		t.Fatalf("config account add zai: %v", err)
	}
	out, err := configRun(t, "", "account", "ls", "--agent-dir", agentDir, "zai")
	if err != nil {
		t.Fatalf("config account ls zai: %v", err)
	}
	row := configAccountFields(t, out, "zai", "work")
	if want := []string{"zai", "work", "*", "…2222"}; !slices.Equal(row, want) {
		t.Fatalf("zai row = %v, want %v", row, want)
	}
	if strings.Contains(out, "openai") {
		t.Fatalf("config account ls zai printed openai:\n%s", out)
	}
}

func TestConfigAccountDefaultAndUseSelectTheAccount(t *testing.T) {
	agentDir := t.TempDir()
	if _, err := configRun(t, "sk-work-1234\n", "account", "add", "--agent-dir", agentDir, "openai", "work"); err != nil {
		t.Fatalf("config account add work: %v", err)
	}
	if _, err := configRun(t, "sk-me-5678\n", "account", "add", "--agent-dir", agentDir, "openai", "me"); err != nil {
		t.Fatalf("config account add me: %v", err)
	}
	out, err := configRun(t, "", "account", "default", "--agent-dir", agentDir, "openai", "me")
	if err != nil {
		t.Fatalf("config account default: %v", err)
	}
	if !strings.Contains(out, "openai default account is me") {
		t.Fatalf("config account default output = %q", out)
	}
	out, err = configRun(t, "", "account", "ls", "--agent-dir", agentDir)
	if err != nil {
		t.Fatalf("config account ls: %v", err)
	}
	me := configAccountFields(t, out, "openai", "me")
	if want := []string{"openai", "me", "*", "…5678"}; !slices.Equal(me, want) {
		t.Fatalf("me row after default = %v, want %v", me, want)
	}
	work := configAccountFields(t, out, "openai", "work")
	if want := []string{"openai", "work", "…1234"}; !slices.Equal(work, want) {
		t.Fatalf("work row after default = %v, want %v", work, want)
	}
	out, err = configRun(t, "", "account", "use", "--agent-dir", agentDir, "openai", "work")
	if err != nil {
		t.Fatalf("config account use: %v", err)
	}
	if !strings.Contains(out, "openai default account is work") {
		t.Fatalf("config account use output = %q", out)
	}
	out, err = configRun(t, "", "account", "ls", "--agent-dir", agentDir)
	if err != nil {
		t.Fatalf("config account ls: %v", err)
	}
	work = configAccountFields(t, out, "openai", "work")
	if want := []string{"openai", "work", "*", "…1234"}; !slices.Equal(work, want) {
		t.Fatalf("work row after use = %v, want %v", work, want)
	}
	me = configAccountFields(t, out, "openai", "me")
	if want := []string{"openai", "me", "…5678"}; !slices.Equal(me, want) {
		t.Fatalf("me row after use = %v, want %v", me, want)
	}
}

func TestConfigAccountDefaultRejectsMissingAccount(t *testing.T) {
	agentDir := t.TempDir()
	if _, err := configRun(t, "sk-work-1234\n", "account", "add", "--agent-dir", agentDir, "openai", "work"); err != nil {
		t.Fatalf("config account add work: %v", err)
	}
	if _, err := configRun(t, "", "account", "default", "--agent-dir", agentDir, "openai", "missing"); err == nil {
		t.Fatal("config account default accepted a missing account")
	}
}

func TestConfigAccountRemoveMovesTheDefault(t *testing.T) {
	agentDir := t.TempDir()
	if _, err := configRun(t, "sk-work-1234\n", "account", "add", "--agent-dir", agentDir, "openai", "work"); err != nil {
		t.Fatalf("config account add work: %v", err)
	}
	if _, err := configRun(t, "sk-me-5678\n", "account", "add", "--agent-dir", agentDir, "openai", "me"); err != nil {
		t.Fatalf("config account add me: %v", err)
	}
	out, err := configRun(t, "", "account", "rm", "--agent-dir", agentDir, "openai", "work")
	if err != nil {
		t.Fatalf("config account rm: %v", err)
	}
	if !strings.Contains(out, "removed openai work") {
		t.Fatalf("config account rm output = %q", out)
	}
	out, err = configRun(t, "", "account", "ls", "--agent-dir", agentDir)
	if err != nil {
		t.Fatalf("config account ls: %v", err)
	}
	if configListsAccount(out, "work") {
		t.Fatalf("the removed account is still listed:\n%s", out)
	}
	me := configAccountFields(t, out, "openai", "me")
	if want := []string{"openai", "me", "*", "…5678"}; !slices.Equal(me, want) {
		t.Fatalf("me row after rm = %v, want %v", me, want)
	}
}

func TestConfigAccountAddRejectsSignInProviders(t *testing.T) {
	for _, provider := range []string{spec.ProviderAntigravity, spec.ProviderClaudeOAuth, spec.ProviderCloudflare, spec.ProviderOpenRouter} {
		t.Run(provider, func(t *testing.T) {
			agentDir := t.TempDir()
			if _, err := configRun(t, "sk-value-1234\n", "account", "add", "--agent-dir", agentDir, provider, "work"); err == nil {
				t.Fatalf("config account add accepted sign-in provider %s", provider)
			}
		})
	}
}

func TestConfigAccountAddRejectsDuplicateSlug(t *testing.T) {
	agentDir := t.TempDir()
	if _, err := configRun(t, "sk-work-1234\n", "account", "add", "--agent-dir", agentDir, "openai", "work"); err != nil {
		t.Fatalf("config account add work: %v", err)
	}
	if _, err := configRun(t, "sk-other-9999\n", "account", "add", "--agent-dir", agentDir, "openai", "work"); err == nil {
		t.Fatal("config account add accepted a duplicate account")
	}
	out, err := configRun(t, "", "account", "ls", "--agent-dir", agentDir)
	if err != nil {
		t.Fatalf("config account ls: %v", err)
	}
	work := configAccountFields(t, out, "openai", "work")
	if want := []string{"openai", "work", "*", "…1234"}; !slices.Equal(work, want) {
		t.Fatalf("work row = %v, want the original key kept (%v)", work, want)
	}
}

func TestConfigAccountAddRejectsEmptyKey(t *testing.T) {
	agentDir := t.TempDir()
	if _, err := configRun(t, "  \n", "account", "add", "--agent-dir", agentDir, "openai", "work"); err == nil {
		t.Fatal("config account add accepted an empty key")
	}
	out, err := configRun(t, "", "account", "ls", "--agent-dir", agentDir)
	if err != nil {
		t.Fatalf("config account ls: %v", err)
	}
	if configListsAccount(out, "work") {
		t.Fatalf("an empty key added an account:\n%s", out)
	}
}

func TestConfigAccountAddRejectsUnknownProvider(t *testing.T) {
	agentDir := t.TempDir()
	if _, err := configRun(t, "sk-value-1234\n", "account", "add", "--agent-dir", agentDir, "bogus", "work"); err == nil {
		t.Fatal("config account add accepted an unknown provider")
	}
}

func TestConfigAccountAddRejectsBadSlug(t *testing.T) {
	agentDir := t.TempDir()
	if _, err := configRun(t, "sk-value-1234\n", "account", "add", "--agent-dir", agentDir, "openai", "Work"); err == nil {
		t.Fatal("config account add accepted an uppercase slug")
	}
}

func TestConfigAccountListMarksAMissingKeyNotConfigured(t *testing.T) {
	agentDir := t.TempDir()
	store, err := settings.Open(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateAccount("openai", "ghost", "", settings.AccountKindKey, ""); err != nil {
		t.Fatalf("update account: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := configRun(t, "", "account", "ls", "--agent-dir", agentDir)
	if err != nil {
		t.Fatalf("config account ls: %v", err)
	}
	row := configAccountFields(t, out, "openai", "ghost")
	if !slices.Equal(row[:3], []string{"openai", "ghost", "*"}) || strings.Join(row[3:], " ") != "not configured" {
		t.Fatalf("ghost row = %v, want [openai ghost * not configured]", row)
	}
}

func TestConfigAccountListReportsAgyConnection(t *testing.T) {
	agentDir := t.TempDir()
	store, err := settings.Open(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateAccount(spec.ProviderAntigravity, "work", "", settings.AccountKindGrant, ""); err != nil {
		t.Fatalf("update account: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := configRun(t, "", "account", "ls", "--agent-dir", agentDir)
	if err != nil {
		t.Fatalf("config account ls: %v", err)
	}
	row := configAccountFields(t, out, "antigravity", "work")
	if !slices.Equal(row[:3], []string{"antigravity", "work", "*"}) || strings.Join(row[3:], " ") != "not connected" {
		t.Fatalf("antigravity row before sign-in = %v, want [antigravity work * not connected]", row)
	}
	path := agent.AgyAccountTokenPath(agentDir, "work")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = configRun(t, "", "account", "ls", "--agent-dir", agentDir)
	if err != nil {
		t.Fatalf("config account ls: %v", err)
	}
	row = configAccountFields(t, out, "antigravity", "work")
	if want := []string{"antigravity", "work", "*", "connected"}; !slices.Equal(row, want) {
		t.Fatalf("antigravity row after sign-in = %v, want %v", row, want)
	}
}

func TestConfigUsage(t *testing.T) {
	if _, err := configRun(t, ""); err == nil {
		t.Fatal("config without a subcommand succeeded")
	}
	if _, err := configRun(t, "", "help"); err == nil {
		t.Fatal("config help returned a nil error")
	}
	if _, err := configRun(t, "", "bogus"); err == nil {
		t.Fatal("config bogus succeeded")
	}
}
