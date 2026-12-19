package settings_test

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/kv"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings/agy"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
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

func TestMigrateLegacyBuiltinEnvRunsOnceAfterV1(t *testing.T) {
	dir := t.TempDir()
	db, err := kv.Open(filepath.Join(dir, settings.DBName))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.Update(func(tx *kv.Tx) error {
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

func TestMigrateLegacyMovesProviderSecretsToAccounts(t *testing.T) {
	dir := t.TempDir()
	putRawRecord(t, dir, "secrets", "provider/openai", []byte("sk-legacy"))
	putRawRecord(t, dir, "secrets", "oauth/cloudflare", []byte(`{"access":"cf-token"}`))
	store := open(t, dir)
	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: envMap{}.get}, false)
	if err != nil {
		t.Fatalf("MigrateLegacy err = %v", err)
	}
	assertSecret(t, store, "provider/openai/default", "sk-legacy")
	assertSecret(t, store, "provider/openai", "sk-legacy")
	if _, ok := rawRecord(t, dir, "secrets", "provider/openai"); ok {
		t.Fatal("the old provider secret key is still present")
	}
	if got, ok := rawRecord(t, dir, "secrets", "oauth/cloudflare/default"); !ok || got != `{"access":"cf-token"}` {
		t.Fatalf("migrated grant = %q, %v, want the old grant value", got, ok)
	}
	if _, ok := rawRecord(t, dir, "secrets", "oauth/cloudflare"); ok {
		t.Fatal("the old grant key is still present")
	}
	openai, err := store.AccountList("openai")
	if err != nil || len(openai) != 1 || openai[0].Slug != "default" || openai[0].Kind != settings.AccountKindKey {
		t.Fatalf("openai accounts = %+v, %v, want default key account", openai, err)
	}
	cloudflare, err := store.AccountList("cloudflare")
	if err != nil || len(cloudflare) != 1 || cloudflare[0].Slug != "default" || cloudflare[0].Kind != settings.AccountKindGrant {
		t.Fatalf("cloudflare accounts = %+v, %v, want default grant account", cloudflare, err)
	}
	if account, ok, err := store.Account("openai", ""); err != nil || !ok || account.Slug != "default" {
		t.Fatalf("openai account = %+v, %v, %v, want default", account, ok, err)
	}
	for _, label := range []string{"secrets/provider/openai", "secrets/oauth/cloudflare"} {
		if !contains(report.Imported, label) {
			t.Fatalf("Report.Imported = %v, want %s", report.Imported, label)
		}
	}
	if slugs, err := store.Accounts("openai"); err != nil || len(slugs) != 1 || slugs[0] != "default" {
		t.Fatalf("openai slugs = %v, %v, want [default]", slugs, err)
	}
	again, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: envMap{}.get}, false)
	if err != nil {
		t.Fatalf("second MigrateLegacy err = %v", err)
	}
	if len(again.Imported) != 0 || len(again.Skipped) != 0 {
		t.Fatalf("second run = %+v, want an empty report", again)
	}
}

func TestMigrateLegacyAdoptsTheAgyToken(t *testing.T) {
	agentDir := t.TempDir()
	home := t.TempDir()
	idToken := "header." + base64.RawURLEncoding.EncodeToString([]byte(`{"email":"me@example.test"}`)) + ".signature"
	body, err := agy.TokenFile{
		Token:      agy.Token{AccessToken: "access", RefreshToken: "refresh"},
		AuthMethod: "oauth",
		IDToken:    idToken,
	}.Marshal()
	if err != nil {
		t.Fatalf("marshal token: %v", err)
	}
	writeLegacy(t, home, filepath.Join(".gemini", "antigravity-cli", "antigravity-oauth-token"), string(body), 0o600)
	store := open(t, agentDir)
	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: agentDir, Home: home, Env: envMap{}.get}, false)
	if err != nil {
		t.Fatalf("MigrateLegacy err = %v", err)
	}
	target := filepath.Join(agentDir, "agy", "accounts", "default", "antigravity-oauth-token")
	got, err := os.ReadFile(target)
	if err != nil || string(got) != string(body) {
		t.Fatalf("copied token = %q, %v, want the source content", got, err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("stat copied token: %v", err)
	}
	if info.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Fatalf("copied token mode = %04o, want 0600", info.Mode().Perm())
	}
	source := agy.TokenPath(home)
	if got, err := os.ReadFile(source); err != nil || string(got) != string(body) {
		t.Fatalf("source token = %q, %v, want it left in place", got, err)
	}
	account, ok, err := store.Account("antigravity", "")
	if err != nil || !ok || account.Slug != "default" || account.Name != "me@example.test" || account.Kind != settings.AccountKindGrant {
		t.Fatalf("antigravity account = %+v, %v, %v, want default grant named me@example.test", account, ok, err)
	}
	if !contains(report.Imported, "agy/accounts/default/antigravity-oauth-token") {
		t.Fatalf("Report.Imported = %v, want the adopted agy token", report.Imported)
	}
	again, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: agentDir, Home: home, Env: envMap{}.get}, false)
	if err != nil {
		t.Fatalf("second MigrateLegacy err = %v", err)
	}
	if len(again.Imported) != 0 || len(again.Skipped) != 0 {
		t.Fatalf("second run = %+v, want an empty report", again)
	}
}

func TestMigrateLegacySkipsAgyAdoptionWithoutAToken(t *testing.T) {
	agentDir := t.TempDir()
	home := t.TempDir()
	store := open(t, agentDir)
	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: agentDir, Home: home, Env: envMap{}.get}, false)
	if err != nil {
		t.Fatalf("MigrateLegacy err = %v", err)
	}
	if len(report.Imported) != 0 || len(report.Skipped) != 0 {
		t.Fatalf("report = %+v, want nothing imported", report)
	}
	accounts, err := store.AccountList("antigravity")
	if err != nil || len(accounts) != 0 {
		t.Fatalf("antigravity accounts = %+v, %v, want none", accounts, err)
	}
	target := filepath.Join(agentDir, "agy", "accounts", "default", "antigravity-oauth-token")
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("copied token stat = %v, want not exist", err)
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
	db, err := kv.Open(filepath.Join(dir, settings.DBName))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.Update(func(tx *kv.Tx) error {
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
	if got := cfg.Chain(spec.Primary); strings.Join(got, ",") != "foo/bar,a/b" {
		t.Fatalf("primary = %v", got)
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
	if got := after.Chain(spec.Primary); strings.Join(got, ",") != "foo/bar,a/b" {
		t.Fatalf("primary after the second migration = %v", got)
	}
}
