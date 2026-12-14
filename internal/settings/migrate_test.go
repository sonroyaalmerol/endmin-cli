package settings_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflowdb"
)

type envMap map[string]string

func (e envMap) get(key string) string { return e[key] }

func writeLegacy(t *testing.T, dir, name, body string, perm os.FileMode) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(body), perm); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func legacyFixture(t *testing.T) (string, envMap) {
	t.Helper()
	dir := t.TempDir()
	doc := `{"providers":{"custom":{"baseURL":"https://custom.test/v1","apiKeyEnv":"CUSTOM_KEY"}}}`
	writeLegacy(t, dir, "workflow-models.json", doc, 0o600)
	writeLegacy(t, dir, "keys/openai", "sk-openai-key-value\n", 0o600)
	writeLegacy(t, dir, "keys/bad", "sk-bad", 0o644)
	env := envMap{
		"ENDMIN_SKILL_ROOTS":   "/srv/skills" + string(os.PathListSeparator) + "/opt/skills",
		"ENDMIN_SKILLS":        "deploy, release",
		"BRAVE_API_KEY":        "brave-key-value",
		"CUSTOM_KEY":           "custom-secret-value",
		"OPENAI_API_KEY":       "ignored-without-a-provider-entry",
		"OLLAMA_CLOUD_API_KEY": "ollama-cloud-secret-value",
	}
	return dir, env
}

func TestMigrateLegacyImports(t *testing.T) {
	dir, env := legacyFixture(t)
	beforeDoc := readFile(t, filepath.Join(dir, "workflow-models.json"))
	beforeKey := readFile(t, filepath.Join(dir, "keys/openai"))
	store := open(t, dir)

	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: env.get}, false)
	if err != nil {
		t.Fatalf("MigrateLegacy err = %v", err)
	}
	assertList(t, store, "skills.roots", []string{"/srv/skills", "/opt/skills"})
	assertList(t, store, "skills.enabled", []string{"deploy", "release"})
	entry, err := store.Get("driver")
	if err != nil {
		t.Fatalf("Get(driver) err = %v, want deprecated keys to read cleanly", err)
	}
	if entry.Value != "" || entry.Source != settings.SourceDefault {
		t.Fatalf("driver = %+v, want a deprecated key left at its empty default", entry)
	}
	for _, gone := range []string{"driver", "driver.command"} {
		if contains(report.Imported, gone) {
			t.Fatalf("Report.Imported = %v, %q must not be imported", report.Imported, gone)
		}
	}

	assertSecret(t, store, "brave", "brave-key-value")
	assertSecret(t, store, "provider/openai", "sk-openai-key-value")
	assertSecret(t, store, "provider/custom", "custom-secret-value")
	assertSecret(t, store, "provider/ollama-cloud", "ollama-cloud-secret-value")
	if _, ok, _ := store.Secret("provider/ignored-without-a-provider-entry"); ok {
		t.Fatal("a provider absent from the model config and the builtins must not be imported")
	}

	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig err = %v", err)
	}
	if _, ok := cfg.Providers["custom"]; !ok {
		t.Fatalf("the legacy model config was not imported: %+v", cfg.Providers)
	}
	for _, want := range []string{"skills.roots", "docs/modelconfig", "secrets/brave", "secrets/provider/openai"} {
		if !contains(report.Imported, want) {
			t.Errorf("Report.Imported = %v, want %q", report.Imported, want)
		}
	}
	if runtime.GOOS != "windows" {
		if len(report.Skipped) != 1 || !strings.Contains(report.Skipped[0], "keys/bad") || !strings.Contains(report.Skipped[0], "0644") {
			t.Fatalf("Report.Skipped = %v", report.Skipped)
		}
	}

	if !bytes.Equal(beforeDoc, readFile(t, filepath.Join(dir, "workflow-models.json"))) {
		t.Fatal("the legacy model config file changed")
	}
	if !bytes.Equal(beforeKey, readFile(t, filepath.Join(dir, "keys/openai"))) {
		t.Fatal("the legacy key file changed")
	}
}

func TestMigrateLegacySecondRunIsNoop(t *testing.T) {
	dir, env := legacyFixture(t)
	store := open(t, dir)
	if _, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: env.get}, false); err != nil {
		t.Fatalf("first migrate err = %v", err)
	}
	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: envMap{}.get}, false)
	if err != nil {
		t.Fatalf("second migrate err = %v", err)
	}
	if len(report.Imported) != 0 || len(report.Skipped) != 0 {
		t.Fatalf("second run = %+v, want an empty report", report)
	}
	assertList(t, store, "skills.roots", []string{"/srv/skills", "/opt/skills"})
	assertSecret(t, store, "brave", "brave-key-value")
}

func TestMigrateLegacyBuiltinEnvDoesNotOverwrite(t *testing.T) {
	dir, env := legacyFixture(t)
	store := open(t, dir)
	if err := store.SetSecret("provider/ollama-cloud", "stored-secret"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	if _, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: env.get}, false); err != nil {
		t.Fatalf("MigrateLegacy err = %v", err)
	}
	assertSecret(t, store, "provider/ollama-cloud", "stored-secret")
}

func TestMigrateLegacyBuiltinEnvRunsOnceAfterV1(t *testing.T) {
	dir := t.TempDir()
	db, err := workflowdb.Open(filepath.Join(dir, settings.DBName))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.Update(func(tx *workflowdb.Tx) error {
		return tx.Put("meta", "migrated_v1", []byte("2026-01-01T00:00:00Z"))
	}); err != nil {
		t.Fatalf("mark v1: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	store := open(t, dir)
	env := envMap{"OLLAMA_CLOUD_API_KEY": "late-builtin-key", "CUSTOM_KEY": "custom-secret-value"}
	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: env.get}, false)
	if err != nil {
		t.Fatalf("MigrateLegacy err = %v", err)
	}
	assertSecret(t, store, "provider/ollama-cloud", "late-builtin-key")
	if !contains(report.Imported, "secrets/provider/ollama-cloud") {
		t.Fatalf("Report.Imported = %v", report.Imported)
	}
	if _, ok, _ := store.Secret("provider/custom"); ok {
		t.Fatal("the builtin pass imported a configured provider without reading the model config")
	}
	again, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: envMap{}.get}, false)
	if err != nil {
		t.Fatalf("second migrate err = %v", err)
	}
	if len(again.Imported) != 0 || len(again.Skipped) != 0 {
		t.Fatalf("second run = %+v, want an empty report", again)
	}
}

func TestMigrateLegacyForceOverwrites(t *testing.T) {
	dir, env := legacyFixture(t)
	store := open(t, dir)
	if _, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: env.get}, false); err != nil {
		t.Fatalf("first migrate err = %v", err)
	}
	second := envMap{}
	for key, value := range env {
		second[key] = value
	}
	second["ENDMIN_SKILLS"] = "deploy"
	second["BRAVE_API_KEY"] = "brave-key-value-2"
	if _, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: second.get}, false); err != nil {
		t.Fatalf("unforced migrate err = %v", err)
	}
	assertList(t, store, "skills.enabled", []string{"deploy", "release"})
	assertSecret(t, store, "brave", "brave-key-value")

	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: second.get}, true)
	if err != nil {
		t.Fatalf("forced migrate err = %v", err)
	}
	assertList(t, store, "skills.enabled", []string{"deploy"})
	assertSecret(t, store, "brave", "brave-key-value-2")
	if !contains(report.Imported, "skills.enabled") {
		t.Fatalf("Report.Imported = %v", report.Imported)
	}
}

func TestMigrateLegacyKeepsExistingValues(t *testing.T) {
	dir, env := legacyFixture(t)
	store := open(t, dir)
	if err := store.Set("agy.path", "/usr/local/bin/agy"); err != nil {
		t.Fatalf("Set err = %v", err)
	}
	if err := store.SetSecret("provider/openai", "sk-db-value"); err != nil {
		t.Fatalf("SetSecret err = %v", err)
	}
	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: env.get}, false)
	if err != nil {
		t.Fatalf("MigrateLegacy err = %v", err)
	}
	assertValue(t, store, "agy.path", "/usr/local/bin/agy")
	assertSecret(t, store, "provider/openai", "sk-db-value")
	if contains(report.Imported, "agy.path") || contains(report.Imported, "secrets/provider/openai") {
		t.Fatalf("Report.Imported = %v", report.Imported)
	}
}

func TestMigrateLegacySkipsAnInvalidModelConfig(t *testing.T) {
	dir := t.TempDir()
	writeLegacy(t, dir, "workflow-models.json", `{"bogus":1}`, 0o600)
	store := open(t, dir)
	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: envMap{}.get}, false)
	if err != nil {
		t.Fatalf("MigrateLegacy err = %v", err)
	}
	if len(report.Skipped) != 1 || !strings.Contains(report.Skipped[0], "workflow-models.json") {
		t.Fatalf("Report.Skipped = %v", report.Skipped)
	}
	doc, err := store.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc err = %v", err)
	}
	if len(doc) != 0 {
		t.Fatalf("an invalid doc was imported: %s", doc)
	}
	again, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: envMap{}.get}, false)
	if err != nil {
		t.Fatalf("second migrate err = %v", err)
	}
	if len(again.Skipped) != 0 {
		t.Fatalf("the marker was not written: %v", again.Skipped)
	}
}

func TestMigrateLegacyWithoutAnAgentDir(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	env := envMap{"ENDMIN_SKILLS": "deploy, release"}
	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{Env: env.get}, false)
	if err != nil {
		t.Fatalf("MigrateLegacy err = %v", err)
	}
	if !contains(report.Imported, "skills.enabled") {
		t.Fatalf("Report.Imported = %v", report.Imported)
	}
	assertList(t, store, "skills.enabled", []string{"deploy", "release"})
}

func TestMigrateLegacyHonoursACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	store := open(t, t.TempDir())
	if _, err := store.MigrateLegacy(ctx, settings.Legacy{}, false); err == nil {
		t.Fatal("MigrateLegacy must fail on a cancelled context")
	}
}

func assertValue(t *testing.T, store *settings.Store, key, want string) {
	t.Helper()
	entry, err := store.Get(key)
	if err != nil {
		t.Fatalf("Get(%q) err = %v", key, err)
	}
	if entry.Value != want {
		t.Fatalf("Get(%q) = %q, want %q", key, entry.Value, want)
	}
}

func assertList(t *testing.T, store *settings.Store, key string, want []string) {
	t.Helper()
	got, err := store.List(key)
	if err != nil {
		t.Fatalf("List(%q) err = %v", key, err)
	}
	if len(got) != len(want) {
		t.Fatalf("List(%q) = %v, want %v", key, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("List(%q) = %v, want %v", key, got, want)
		}
	}
}

func assertSecret(t *testing.T, store *settings.Store, name, want string) {
	t.Helper()
	got, ok, err := store.Secret(name)
	if err != nil {
		t.Fatalf("Secret(%q) err = %v", name, err)
	}
	if !ok || got != want {
		t.Fatalf("Secret(%q) = %q, %v, want %q", name, got, ok, want)
	}
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func TestMigrateLegacyDefaultModelPrependsPrimary(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	if err := store.SetModelConfig([]byte(`{"roles":{"primary":["a/b"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	db, err := workflowdb.Open(filepath.Join(dir, settings.DBName))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.Update(func(tx *workflowdb.Tx) error {
		return tx.Put("values", "default.model", []byte("foo/bar"))
	}); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	model, err := store.MigrateLegacyDefaultModel()
	if err != nil {
		t.Fatalf("MigrateLegacyDefaultModel: %v", err)
	}
	if model != "foo/bar" {
		t.Fatalf("migrated model = %q", model)
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Chain(role.Primary); strings.Join(got, ",") != "foo/bar,a/b" {
		t.Fatalf("primary = %v", got)
	}
	if got, err := store.String("default.model"); err != nil || got != "" {
		t.Fatalf("default.model = %q, %v", got, err)
	}
	second, err := store.MigrateLegacyDefaultModel()
	if err != nil {
		t.Fatalf("second MigrateLegacyDefaultModel: %v", err)
	}
	if second != "" {
		t.Fatalf("second migration returned %q", second)
	}
	after, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := after.Chain(role.Primary); strings.Join(got, ",") != "foo/bar,a/b" {
		t.Fatalf("primary after the second migration = %v", got)
	}
}

func TestMigrateLegacyDefaultModelKeepsExistingEntry(t *testing.T) {
	store := open(t, t.TempDir())
	if err := store.SetModelConfig([]byte(`{"roles":{"primary":["foo/bar","a/b"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	if err := store.Set("default.model", "foo/bar"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if _, err := store.MigrateLegacyDefaultModel(); err != nil {
		t.Fatalf("MigrateLegacyDefaultModel: %v", err)
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Chain(role.Primary); strings.Join(got, ",") != "foo/bar,a/b" {
		t.Fatalf("primary = %v", got)
	}
}

func TestMigrateLegacyDefaultModelWithoutAValueIsANoop(t *testing.T) {
	store := open(t, t.TempDir())
	if err := store.SetModelConfig([]byte(`{"roles":{"primary":["a/b"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	model, err := store.MigrateLegacyDefaultModel()
	if err != nil {
		t.Fatalf("MigrateLegacyDefaultModel: %v", err)
	}
	if model != "" {
		t.Fatalf("migrated model = %q", model)
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Chain(role.Primary); strings.Join(got, ",") != "a/b" {
		t.Fatalf("primary = %v", got)
	}
}
