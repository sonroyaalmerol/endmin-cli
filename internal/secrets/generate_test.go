package secrets_test

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"unicode"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
)

func TestAMadePasswordGoesToTheUserAndNeverToTheModel(t *testing.T) {
	o := &classifying{}
	keeper := secrets.NewKeeper(o, t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := keeper.Generate(t.Context(), "app_db_password", "the app's database user", secrets.PasswordRule{Length: 32}); err != nil {
		t.Fatal(err)
	}
	value, ok := keeper.Value("app_db_password")
	if !ok || len(value) != 32 {
		t.Fatalf("the password is %d characters, set %v", len(value), ok)
	}
	if len(o.asked) != 1 || !strings.Contains(o.asked[0], value) || !strings.Contains(o.asked[0], "{{secret:app_db_password}}") {
		t.Fatalf("the user was shown %q", o.asked)
	}
	if out := keeper.ToModel(t.Context(), modelio.Input{Source: "bash", Text: "created user with " + value}); strings.Contains(out, value) || !strings.Contains(out, "{{secret:app_db_password}}") {
		t.Fatalf("the model would read %q", out)
	}
	if err := keeper.Generate(t.Context(), "app_db_password", "again", secrets.PasswordRule{}); err != secrets.ErrSecretTaken {
		t.Fatalf("a second password under the same name: %v", err)
	}
}

func TestMadePasswordsKeepToTheirRule(t *testing.T) {
	o := &classifying{}
	keeper := secrets.NewKeeper(o, t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	for i := range 200 {
		name := "p" + strings.Repeat("x", i%5) + string(rune('a'+i%26)) + string(rune('a'+i/26))
		if err := keeper.Generate(t.Context(), name, "x", secrets.PasswordRule{Length: 12, Digits: true, Symbols: true, SymbolSet: "#!", Unambiguous: true}); err != nil {
			t.Fatal(err)
		}
		value, _ := keeper.Value(name)
		hasDigit := strings.ContainsFunc(value, unicode.IsDigit)
		hasSymbol := strings.ContainsAny(value, "#!")
		if !hasDigit || !hasSymbol || strings.ContainsFunc(value, unicode.IsLetter) || strings.ContainsAny(value, "0158") {
			t.Fatalf("%q breaks its rule: digits and # or ! only, each at least once, none that look alike", value)
		}
	}
	for _, rule := range []secrets.PasswordRule{{Length: 8}, {Length: 500}, {Length: 12, Symbols: true, SymbolSet: " "}} {
		if err := keeper.Generate(t.Context(), "bad", "x", rule); err == nil {
			t.Fatalf("%+v made a password", rule)
		}
	}
}
