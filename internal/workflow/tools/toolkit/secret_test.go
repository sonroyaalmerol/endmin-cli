package toolkit_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// maker is a vault that makes passwords, and records the rule it was given.
type maker struct {
	rule  secrets.PasswordRule
	names []string
}

func (m *maker) Ask(context.Context, string, string) error { return nil }
func (m *maker) Value(string) (string, bool)               { return "", false }
func (m *maker) Forget(string)                             {}
func (m *maker) Redact(text string) string                 { return text }
func (m *maker) Generate(_ context.Context, name, _ string, rule secrets.PasswordRule) error {
	m.names, m.rule = append(m.names, name), rule
	return nil
}

func TestSecretGeneratePassesTheRuleAndShowsOnlyThePlaceholder(t *testing.T) {
	vault := &maker{}
	params := json.RawMessage(`{"name":"app_db_password","purpose":"db user","length":20,"symbols":true,"symbolSet":"#!","unambiguous":true}`)
	result, err := toolkit.SecretGenerate(vault).Run(t.Context(), params, nil)
	if err != nil || result.IsError || !strings.Contains(result.Text, "{{secret:app_db_password}}") {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if want := (secrets.PasswordRule{Length: 20, Symbols: true, SymbolSet: "#!", Unambiguous: true}); vault.rule != want {
		t.Fatalf("rule = %+v, want %+v", vault.rule, want)
	}
	if result, _ := toolkit.SecretGenerate(nil).Run(t.Context(), params, nil); !result.IsError {
		t.Fatalf("a session without a vault made a password: %+v", result)
	}
}
