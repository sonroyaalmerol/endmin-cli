package backups_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/backups"
)

type vault struct {
	typed  string
	values map[string]string
	asked  []string
}

func (v *vault) Ask(_ context.Context, name, purpose string) error {
	v.asked = append(v.asked, purpose)
	if _, ok := v.values[name]; !ok {
		v.values[name] = v.typed
	}
	return nil
}
func (v *vault) Value(name string) (string, bool) { value, ok := v.values[name]; return value, ok }
func (v *vault) Forget(name string)               { delete(v.values, name) }
func (v *vault) Redact(text string) string        { return text }

type approver struct {
	answer string
	levels []risk.Level
}

func (a *approver) HasUI() bool { return true }
func (a *approver) Select(ctx context.Context, _ string, options []string) (string, bool) {
	a.levels = append(a.levels, risk.Of(ctx))
	if a.answer == "" {
		return options[0], true
	}
	return a.answer, true
}

func call(t *testing.T, deps backups.Deps, args map[string]any) (string, bool) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := backups.Tool(deps).Run(t.Context(), raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return result.Text, result.IsError
}

func TestTheToolBacksUpAndRestoresWithTheUsersConsent(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "app.conf"), []byte("port=80\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keys := &vault{typed: "s3cret", values: map[string]string{}}
	asker := &approver{}
	deps := backups.Deps{Vault: keys, Approver: asker, Default: filepath.Join(t.TempDir(), "backups")}

	if text, failed := call(t, deps, map[string]any{"action": "snapshots"}); !failed || !strings.Contains(text, "init makes one") {
		t.Fatalf("snapshots before init = %q", text)
	}
	if text, failed := call(t, deps, map[string]any{"action": "init"}); failed {
		t.Fatal(text)
	}
	if text, failed := call(t, deps, map[string]any{"action": "backup", "paths": []string{src}}); failed || !strings.Contains(text, "1 files") {
		t.Fatalf("backup = %q", text)
	}
	if text, _ := call(t, deps, map[string]any{"action": "ls", "path": src}); !strings.Contains(text, "app.conf") {
		t.Fatalf("ls = %q", text)
	}
	into := t.TempDir()
	if text, failed := call(t, deps, map[string]any{"action": "restore", "into": into}); failed {
		t.Fatal(text)
	}
	if text, failed := call(t, deps, map[string]any{"action": "restore", "into": into, "overwrite": true}); failed {
		t.Fatal(text)
	}
	got, err := os.ReadFile(filepath.Join(into, src, "app.conf"))
	if err != nil || string(got) != "port=80\n" {
		t.Fatalf("restored %q, %v", got, err)
	}
	want := []risk.Level{risk.Medium, risk.Medium, risk.High, risk.Extreme}
	if len(asker.levels) != len(want) {
		t.Fatalf("asked %v, want %v", asker.levels, want)
	}
	for i := range want {
		if asker.levels[i] != want[i] {
			t.Fatalf("asked at %v, want %v", asker.levels, want)
		}
	}

	asker.answer = "No"
	if text, failed := call(t, deps, map[string]any{"action": "backup", "paths": []string{src}}); !failed || !strings.Contains(text, "did not approve") {
		t.Fatalf("a refused backup = %q", text)
	}
	keys.values = map[string]string{}
	keys.typed = "wrong"
	if text, failed := call(t, deps, map[string]any{"action": "snapshots"}); !failed || !strings.Contains(text, "wrong 3 times") || len(keys.asked) < 3 {
		t.Fatalf("a wrong password = %q", text)
	}
}

func TestTheConfiguredRepositoryWinsOverTheDefault(t *testing.T) {
	configured := filepath.Join(t.TempDir(), "elsewhere")
	deps := backups.Deps{Vault: &vault{typed: "x", values: map[string]string{}}, Approver: &approver{}, Default: filepath.Join(t.TempDir(), "default"), Repository: func() string { return configured }}
	if text, failed := call(t, deps, map[string]any{"action": "init"}); failed || !strings.Contains(text, configured) {
		t.Fatalf("init = %q", text)
	}
	if _, err := os.Stat(filepath.Join(configured, "config")); err != nil {
		t.Fatal(err)
	}
	if text, failed := call(t, deps, map[string]any{"action": "init", "repository": "relative/folder"}); !failed || !strings.Contains(text, "absolute") {
		t.Fatalf("a relative repository = %q", text)
	}
}
