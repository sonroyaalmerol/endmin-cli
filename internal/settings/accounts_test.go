package settings_test

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func putRawRecord(t *testing.T, dir, bucket, key string, value []byte) {
	t.Helper()
	db, err := base.OpenDB(filepath.Join(dir, settings.DBName))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	err = db.Update(func(tx *base.Tx) error {
		return tx.Put(bucket, key, value)
	})
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatalf("seed %s/%s: %v", bucket, key, err)
	}
}

func rawRecord(t *testing.T, dir, bucket, key string) (string, bool) {
	t.Helper()
	db, err := base.OpenDB(filepath.Join(dir, settings.DBName))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	var value string
	found := false
	err = db.View(func(tx *base.Tx) error {
		raw, ok := tx.Get(bucket, key)
		if ok {
			value = string(raw)
			found = true
		}
		return nil
	})
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatalf("read %s/%s: %v", bucket, key, err)
	}
	return value, found
}

func TestAccountsListTheDefaultFirst(t *testing.T) {
	store := open(t, t.TempDir())
	if slugs, err := store.Accounts("anthropic"); err != nil || len(slugs) != 0 {
		t.Fatalf("Accounts without a record = %v, %v, want no accounts and no error", slugs, err)
	}
	if err := store.SetSecret("provider/openai", "first"); err != nil {
		t.Fatalf("SetSecret default: %v", err)
	}
	if err := store.SetSecret("provider/openai/work", "second"); err != nil {
		t.Fatalf("SetSecret work: %v", err)
	}
	slugs, err := store.Accounts("openai")
	if err != nil || !slices.Equal(slugs, []string{"default", "work"}) {
		t.Fatalf("Accounts = %v, %v, want the default first", slugs, err)
	}
	list, err := store.AccountList("openai")
	if err != nil || len(list) != 2 {
		t.Fatalf("AccountList = %+v, %v, want two accounts", list, err)
	}
	if list[0].Slug != "default" || list[1].Slug != "work" {
		t.Fatalf("AccountList order = %q, %q, want default then work", list[0].Slug, list[1].Slug)
	}
	if list[0].Kind != settings.AccountKindKey || list[1].Kind != settings.AccountKindKey {
		t.Fatalf("account kinds = %q, %q, want key", list[0].Kind, list[1].Kind)
	}
	if list[0].Added.IsZero() || list[1].Added.IsZero() {
		t.Fatalf("account Added times = %v, %v, want a timestamp", list[0].Added, list[1].Added)
	}
	if _, ok, err := store.Account("openai", "missing"); err != nil || ok {
		t.Fatalf("Account(missing) = %v, %v, want not found", ok, err)
	}
	if err := store.SetDefaultAccount("openai", "work"); err != nil {
		t.Fatalf("SetDefaultAccount(work): %v", err)
	}
	slugs, err = store.Accounts("openai")
	if err != nil || !slices.Equal(slugs, []string{"work", "default"}) {
		t.Fatalf("Accounts after SetDefaultAccount = %v, %v, want work first", slugs, err)
	}
	account, ok, err := store.Account("openai", "")
	if err != nil || !ok || account.Slug != "work" {
		t.Fatalf("Account(default) = %+v, %v, %v, want work", account, ok, err)
	}
	if err := store.SetDefaultAccount("openai", "missing"); err == nil {
		t.Fatal("SetDefaultAccount accepted a missing account")
	}
	if err := store.SetDefaultAccount("missing", "work"); err == nil {
		t.Fatal("SetDefaultAccount accepted a missing provider")
	}
	if err := store.SetDefaultAccount("openai", ""); err != nil {
		t.Fatalf("SetDefaultAccount(clear): %v", err)
	}
	slugs, err = store.Accounts("openai")
	if err != nil || !slices.Equal(slugs, []string{"default", "work"}) {
		t.Fatalf("Accounts after clearing the default = %v, %v, want stored order", slugs, err)
	}
	if _, ok, err := store.Account("openai", ""); err != nil || ok {
		t.Fatalf("Account with no default = %v, %v, want not found", ok, err)
	}
}

func TestDeletingTheDefaultAccountMovesItToTheNextAccount(t *testing.T) {
	store := open(t, t.TempDir())
	for _, slug := range []string{"default", "work", "me"} {
		if err := store.SetSecret(settings.AccountSecretName("openai", slug), "key-"+slug); err != nil {
			t.Fatalf("SetSecret %s: %v", slug, err)
		}
	}
	if err := store.DeleteSecret(settings.AccountSecretName("openai", "default")); err != nil {
		t.Fatalf("DeleteSecret(default): %v", err)
	}
	account, ok, err := store.Account("openai", "")
	if err != nil || !ok || account.Slug != "work" {
		t.Fatalf("default after deleting default = %+v, %v, %v, want work", account, ok, err)
	}
	if err := store.DeleteSecret(settings.AccountSecretName("openai", "work")); err != nil {
		t.Fatalf("DeleteSecret(work): %v", err)
	}
	account, ok, err = store.Account("openai", "")
	if err != nil || !ok || account.Slug != "me" {
		t.Fatalf("default after deleting work = %+v, %v, %v, want me", account, ok, err)
	}
	if err := store.DeleteSecret(settings.AccountSecretName("openai", "me")); err != nil {
		t.Fatalf("DeleteSecret(me): %v", err)
	}
	slugs, err := store.Accounts("openai")
	if err != nil || len(slugs) != 0 {
		t.Fatalf("Accounts after deleting the last account = %v, %v, want none", slugs, err)
	}
	if _, ok, err := store.Account("openai", ""); err != nil || ok {
		t.Fatalf("Account after deleting the last account = %v, %v, want not found", ok, err)
	}
}

func TestDeletingANonDefaultAccountKeepsTheDefault(t *testing.T) {
	store := open(t, t.TempDir())
	if err := store.SetSecret("provider/openai", "first"); err != nil {
		t.Fatalf("SetSecret default: %v", err)
	}
	if err := store.SetSecret("provider/openai/work", "second"); err != nil {
		t.Fatalf("SetSecret work: %v", err)
	}
	if err := store.DeleteSecret("provider/openai/work"); err != nil {
		t.Fatalf("DeleteSecret(work): %v", err)
	}
	account, ok, err := store.Account("openai", "")
	if err != nil || !ok || account.Slug != "default" {
		t.Fatalf("default after deleting work = %+v, %v, %v, want default", account, ok, err)
	}
	slugs, err := store.Accounts("openai")
	if err != nil || !slices.Equal(slugs, []string{"default"}) {
		t.Fatalf("Accounts after deleting work = %v, %v, want only default", slugs, err)
	}
}

func TestRenameAccountMovesKeyGrantAndAgyFolder(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	if err := store.SetSecret("provider/openai", "key-default"); err != nil {
		t.Fatalf("SetSecret default: %v", err)
	}
	if err := store.SetSecret("provider/openai/work", "key-work"); err != nil {
		t.Fatalf("SetSecret work: %v", err)
	}
	putRawRecord(t, dir, "secrets", "oauth/openai/default", []byte(`{"access":"default-token"}`))
	putRawRecord(t, dir, "secrets", "oauth/openai/work", []byte(`{"access":"work-token"}`))
	workDir := filepath.Join(dir, "agy", "accounts", "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatalf("mkdir work account folder: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "token"), []byte("token"), 0o600); err != nil {
		t.Fatalf("write work token: %v", err)
	}
	if err := store.RenameAccount("openai", "default", "personal"); err != nil {
		t.Fatalf("RenameAccount(default, personal): %v", err)
	}
	if got, ok, err := store.Secret("provider/openai/personal"); err != nil || !ok || got != "key-default" {
		t.Fatalf("key after rename = %q, %v, %v, want key-default", got, ok, err)
	}
	if _, ok, err := store.Secret("provider/openai/default"); err != nil || ok {
		t.Fatalf("old default key = %v, %v, want gone", ok, err)
	}
	account, ok, err := store.Account("openai", "")
	if err != nil || !ok || account.Slug != "personal" {
		t.Fatalf("default after rename = %+v, %v, %v, want personal", account, ok, err)
	}
	if _, exists := rawRecord(t, dir, "secrets", "oauth/openai/default"); exists {
		t.Fatal("rename kept the old default grant key")
	}
	if got, exists := rawRecord(t, dir, "secrets", "oauth/openai/personal"); !exists || got != `{"access":"default-token"}` {
		t.Fatalf("renamed grant = %q, %v, want the default grant value", got, exists)
	}
	if err := store.RenameAccount("openai", "work", "home"); err != nil {
		t.Fatalf("RenameAccount(work, home): %v", err)
	}
	if got, ok, err := store.Secret("provider/openai/home"); err != nil || !ok || got != "key-work" {
		t.Fatalf("key after second rename = %q, %v, %v, want key-work", got, ok, err)
	}
	if _, exists := rawRecord(t, dir, "secrets", "oauth/openai/work"); exists {
		t.Fatal("rename kept the old account grant key")
	}
	if got, exists := rawRecord(t, dir, "secrets", "oauth/openai/home"); !exists || got != `{"access":"work-token"}` {
		t.Fatalf("renamed work grant = %q, %v, want the work grant value", got, exists)
	}
	if _, err := os.Stat(filepath.Join(dir, "agy", "accounts", "work")); !os.IsNotExist(err) {
		t.Fatalf("old agy folder stat = %v, want not exist", err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "agy", "accounts", "home", "token")); err != nil || string(got) != "token" {
		t.Fatalf("moved agy token = %q, %v, want token", got, err)
	}
}

func TestRenameAccountRefusesCollisions(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	for _, slug := range []string{"default", "work", "me"} {
		if err := store.SetSecret(settings.AccountSecretName("openai", slug), "key-"+slug); err != nil {
			t.Fatalf("SetSecret %s: %v", slug, err)
		}
	}
	if err := store.RenameAccount("openai", "work", "me"); err == nil {
		t.Fatal("RenameAccount renamed onto an existing account")
	}
	if got, ok, err := store.Secret("provider/openai/work"); err != nil || !ok || got != "key-work" {
		t.Fatalf("work key after refused rename = %q, %v, %v, want key-work", got, ok, err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "agy", "accounts", "home"), 0o700); err != nil {
		t.Fatalf("mkdir collision folder: %v", err)
	}
	if err := store.RenameAccount("openai", "work", "home"); err == nil {
		t.Fatal("RenameAccount overwrote an existing agy account folder")
	}
	if _, ok, err := store.Account("openai", "home"); err != nil || ok {
		t.Fatalf("Account(home) = %v, %v, want not created", ok, err)
	}
	if got, ok, err := store.Secret("provider/openai/work"); err != nil || !ok || got != "key-work" {
		t.Fatalf("work key after folder collision = %q, %v, %v, want key-work", got, ok, err)
	}
}

func TestAccountSlugNormalizesNames(t *testing.T) {
	for name, want := range map[string]string{
		"  Work Account  ":                     "work-account",
		"me@example.com":                       "me-example-com",
		"a__b--c":                              "a__b--c",
		"---leading and trailing---":           "leading-and-trailing",
		"abcdefghijklmnopqrstuvwxyz12345-more": "abcdefghijklmnopqrstuvwxyz12345",
		"abcdefghijklmnopqrstuvwxyz1234567890": "abcdefghijklmnopqrstuvwxyz123456",
		"!!!":                                  "",
	} {
		if got := settings.AccountSlug(name); got != want {
			t.Errorf("AccountSlug(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestAccountSlugsRejectBadNames(t *testing.T) {
	store := open(t, t.TempDir())
	if err := store.SetSecret("provider/openai", "key"); err != nil {
		t.Fatalf("SetSecret default: %v", err)
	}
	bad := []string{"", "UPPER", "with space", "a/b", strings.Repeat("a", 33)}
	for _, slug := range bad {
		if err := store.RenameAccount("openai", "default", slug); err == nil {
			t.Fatalf("RenameAccount accepted slug %q", slug)
		}
	}
	for _, name := range []string{"provider/openai/", "provider/openai/UPPER", "provider/openai/a b", "provider/openai/a/b", "provider/openai/" + strings.Repeat("a", 33)} {
		if err := store.SetSecret(name, "x"); err == nil {
			t.Fatalf("SetSecret(%q) accepted a bad slug", name)
		}
	}
	if err := store.SetSecret("provider/openai/"+strings.Repeat("z", 32), "x"); err != nil {
		t.Fatalf("SetSecret rejected a 32 character slug: %v", err)
	}
}

func TestForgetAccountRemovesSecretGrantRecordAndFolder(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	if err := store.SetSecret("provider/openai", "key-default"); err != nil {
		t.Fatalf("SetSecret default: %v", err)
	}
	if err := store.SetSecret("provider/openai/work", "key-work"); err != nil {
		t.Fatalf("SetSecret work: %v", err)
	}
	putRawRecord(t, dir, "secrets", "oauth/openai/default", []byte(`{"access":"default"}`))
	putRawRecord(t, dir, "secrets", "oauth/openai/work", []byte(`{"access":"work"}`))
	for _, slug := range []string{"default", "work"} {
		dirPath := filepath.Join(dir, "agy", "accounts", slug)
		if err := os.MkdirAll(dirPath, 0o700); err != nil {
			t.Fatalf("mkdir %s folder: %v", slug, err)
		}
		if err := os.WriteFile(filepath.Join(dirPath, "token"), []byte(slug), 0o600); err != nil {
			t.Fatalf("write %s token: %v", slug, err)
		}
	}
	if err := store.ForgetAccount("openai", "work"); err != nil {
		t.Fatalf("ForgetAccount(work): %v", err)
	}
	if _, ok, err := store.Secret("provider/openai/work"); err != nil || ok {
		t.Fatalf("work secret after ForgetAccount = %v, %v, want gone", ok, err)
	}
	if _, exists := rawRecord(t, dir, "secrets", "oauth/openai/work"); exists {
		t.Fatal("ForgetAccount kept the work grant")
	}
	if _, err := os.Stat(filepath.Join(dir, "agy", "accounts", "work")); !os.IsNotExist(err) {
		t.Fatalf("work agy folder stat = %v, want not exist", err)
	}
	if account, ok, err := store.Account("openai", ""); err != nil || !ok || account.Slug != "default" {
		t.Fatalf("default after forgetting work = %+v, %v, %v, want default", account, ok, err)
	}
	if err := store.ForgetAccount("openai", "default"); err != nil {
		t.Fatalf("ForgetAccount(default): %v", err)
	}
	if _, ok, err := store.Secret("provider/openai/default"); err != nil || ok {
		t.Fatalf("default secret after ForgetAccount = %v, %v, want gone", ok, err)
	}
	if _, exists := rawRecord(t, dir, "secrets", "oauth/openai/default"); exists {
		t.Fatal("ForgetAccount kept oauth/openai/default")
	}
	if _, err := os.Stat(filepath.Join(dir, "agy", "accounts", "default")); !os.IsNotExist(err) {
		t.Fatalf("default agy folder stat = %v, want not exist", err)
	}
	if slugs, err := store.Accounts("openai"); err != nil || len(slugs) != 0 {
		t.Fatalf("Accounts after forgetting the last account = %v, %v, want none", slugs, err)
	}
	if err := store.ForgetAccount("openai", "missing"); err == nil {
		t.Fatal("ForgetAccount accepted a missing account")
	}
}

func TestUpdateAccountSetsNameKindAndBaseURL(t *testing.T) {
	store := open(t, t.TempDir())
	if err := store.SetSecret("provider/openai", "key"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	if err := store.UpdateAccount("openai", "default", "work@example.test", settings.AccountKindGrant, "https://example.test/v1"); err != nil {
		t.Fatalf("UpdateAccount: %v", err)
	}
	account, ok, err := store.Account("openai", "default")
	if err != nil || !ok || account.Name != "work@example.test" || account.Kind != settings.AccountKindGrant || account.BaseURL != "https://example.test/v1" {
		t.Fatalf("Account after update = %+v, %v, %v, want name, grant kind and base URL", account, ok, err)
	}
	if err := store.UpdateAccount("openai", "default", "", "", ""); err != nil {
		t.Fatalf("UpdateAccount(clear base URL): %v", err)
	}
	account, ok, err = store.Account("openai", "default")
	if err != nil || !ok || account.Name != "work@example.test" || account.Kind != settings.AccountKindGrant || account.BaseURL != "" {
		t.Fatalf("Account after clearing base URL = %+v, %v, %v, want name and kind kept and base URL cleared", account, ok, err)
	}
	if err := store.UpdateAccount("openai", "default", "x", "bogus", ""); err == nil {
		t.Fatal("UpdateAccount accepted an unknown kind")
	}
	if err := store.UpdateAccount("openai", "missing", "x", settings.AccountKindKey, "https://example.test/v2"); err != nil {
		t.Fatalf("UpdateAccount(upsert): %v", err)
	}
	account, ok, err = store.Account("openai", "missing")
	if err != nil || !ok || account.Name != "x" || account.Kind != settings.AccountKindKey || account.BaseURL != "https://example.test/v2" {
		t.Fatalf("upserted account = %+v, %v, %v, want x with key kind and base URL", account, ok, err)
	}
	if account, ok, err = store.Account("openai", ""); err != nil || !ok || account.Slug != "default" {
		t.Fatalf("default after upserting missing = %+v, %v, %v, want default", account, ok, err)
	}
}

func TestConfigServiceAccountsReportStatusAndHints(t *testing.T) {
	s := newService(t)
	if err := s.LoginAccount("openai", "default", "sk-default-secret-abcd"); err != nil {
		t.Fatalf("LoginAccount default: %v", err)
	}
	if err := s.LoginAccount("openai", "work", "sk-work-secret-wxyz"); err != nil {
		t.Fatalf("LoginAccount work: %v", err)
	}
	if err := s.Store.UpdateAccount("openai", "work", "work@example.test", settings.AccountKindKey, ""); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Accounts("openai")
	if err != nil || len(rows) != 2 {
		t.Fatalf("Accounts = %+v, %v, want two rows", rows, err)
	}
	if rows[0].Slug != "default" || !rows[0].Default || !rows[0].Connected || rows[0].Hint != "…abcd" {
		t.Fatalf("default row = %+v, want default, connected, hint …abcd", rows[0])
	}
	if rows[1].Slug != "work" || rows[1].Default || !rows[1].Connected || rows[1].Hint != "…wxyz" || rows[1].Name != "work@example.test" {
		t.Fatalf("work row = %+v, want work, connected, hint …wxyz and its name", rows[1])
	}
	if err := s.SetDefaultAccount("openai", "work"); err != nil {
		t.Fatalf("SetDefaultAccount: %v", err)
	}
	rows, err = s.Accounts("openai")
	if err != nil || len(rows) != 2 || rows[0].Slug != "work" || !rows[0].Default || rows[1].Default {
		t.Fatalf("Accounts after default change = %+v, %v, want work first and default", rows, err)
	}
	if err := s.RenameAccount("openai", "work", "office"); err != nil {
		t.Fatalf("RenameAccount: %v", err)
	}
	if err := s.ForgetAccount("openai", "default"); err != nil {
		t.Fatalf("ForgetAccount: %v", err)
	}
	rows, err = s.Accounts("openai")
	if err != nil || len(rows) != 1 || rows[0].Slug != "office" || !rows[0].Default {
		t.Fatalf("Accounts after rename and forget = %+v, %v, want only office", rows, err)
	}
	if err := s.LoginAccount("missing", "work", "key"); err == nil {
		t.Fatal("LoginAccount accepted an unknown provider")
	}
	if err := s.SetDefaultAccount("missing", "work"); err == nil {
		t.Fatal("SetDefaultAccount accepted an unknown provider")
	}
}

func TestConfigServiceAntigravityAccountsReportConnectedState(t *testing.T) {
	s := newService(t)
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"work@example.test"}`))
	token := `{"id_token":"eyJhbGciOiJub25lIn0.` + payload + `.sig"}`
	path := agent.AgyAccountTokenPath(s.AgentDir, "work")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir work token folder: %v", err)
	}
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatalf("write work token: %v", err)
	}
	if err := s.Store.UpdateAccount(spec.ProviderAntigravity, "work", "", settings.AccountKindGrant, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.AgySaveToken("pasted", "default"); err != nil {
		t.Fatalf("AgySaveToken default: %v", err)
	}
	rows, err := s.Accounts(spec.ProviderAntigravity)
	if err != nil || len(rows) != 2 {
		t.Fatalf("antigravity accounts = %+v, %v, want two", rows, err)
	}
	if rows[0].Slug != "work" || !rows[0].Connected || rows[0].Name != "work@example.test" || rows[0].Hint != "" {
		t.Fatalf("work row = %+v, want connected with the token email as name", rows[0])
	}
	if rows[1].Slug != "default" || !rows[1].Connected || rows[1].Name != "" {
		t.Fatalf("default row = %+v, want connected with no name", rows[1])
	}
	if err := s.ForgetAccount(spec.ProviderAntigravity, "work"); err != nil {
		t.Fatalf("ForgetAccount work: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("work token stat = %v, want not exist", err)
	}
	rows, err = s.Accounts(spec.ProviderAntigravity)
	if err != nil || len(rows) != 1 || rows[0].Slug != "default" {
		t.Fatalf("rows after forgetting work = %+v, %v, want only default", rows, err)
	}
	if err := s.ForgetAccount(spec.ProviderAntigravity, "default"); err != nil {
		t.Fatalf("ForgetAccount default: %v", err)
	}
	if _, err := os.Stat(agent.AgyAccountTokenPath(s.AgentDir, "default")); !os.IsNotExist(err) {
		t.Fatalf("default token stat = %v, want not exist", err)
	}
}

func TestACorruptAccountRecordIsReported(t *testing.T) {
	dir := t.TempDir()
	putRawRecord(t, dir, "secrets", "accounts/openai", []byte("{not json"))
	store := open(t, dir)
	if _, err := store.Accounts("openai"); err == nil {
		t.Fatal("Accounts accepted a corrupt record")
	}
	if _, err := store.AccountList("openai"); err == nil {
		t.Fatal("AccountList accepted a corrupt record")
	}
	if _, _, err := store.Account("openai", ""); err == nil {
		t.Fatal("Account accepted a corrupt record")
	}
	if err := store.SetSecret("provider/openai", "key"); err == nil {
		t.Fatal("SetSecret overwrote a corrupt record")
	}
	if err := store.SetDefaultAccount("openai", "default"); err == nil {
		t.Fatal("SetDefaultAccount accepted a corrupt record")
	}
	if err := store.DeleteSecret("provider/openai/work"); err == nil {
		t.Fatal("DeleteSecret accepted a corrupt record")
	}
}
