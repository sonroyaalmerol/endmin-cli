package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func configRun(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := runConfig(args, strings.NewReader(stdin), &out)
	return out.String(), err
}

func TestConfigLsShowsDefaults(t *testing.T) {
	agentDir := t.TempDir()
	out, err := configRun(t, "", "ls", "--agent-dir", agentDir)
	if err != nil {
		t.Fatalf("config ls: %v", err)
	}
	for _, want := range []string{"KEY", "VALUE", "SOURCE", "APPLY", "agy.path", "default", "log.level", "info", "default.effort"} {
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
	if !strings.Contains(out, "restart required") {
		t.Fatalf("config set output has no restart notice: %q", out)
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

func TestConfigSetLiveKeySkipsRestartNotice(t *testing.T) {
	agentDir := t.TempDir()
	out, err := configRun(t, "", "set", "--agent-dir", agentDir, "default.effort", "high")
	if err != nil {
		t.Fatalf("config set: %v", err)
	}
	if strings.Contains(out, "restart required") {
		t.Fatalf("config set printed a restart notice for a live key: %q", out)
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
		{"a negative int", "web.max_runs", "-1"},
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
	const doc = `{"driver":"api"}`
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
	if _, err := configRun(t, `{"driver":`, "models", "import", "--agent-dir", agentDir, "-"); err == nil {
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
	if err := os.WriteFile(modelconfig.Path(agentDir), []byte(`{"driver":"acp"}`), 0o600); err != nil {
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
