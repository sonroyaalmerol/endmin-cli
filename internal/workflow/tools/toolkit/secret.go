package toolkit

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// SecretRequestName is the name of the tool SecretRequest returns.
const SecretRequestName = "secret_request"

var secretRequestDescription = prompt.New("tools/toolkit/secret/request", `Ask the user for a password, token or key without seeing it. Afterwards write {{lit "{{secret:NAME}}"}} `+
	`where the value goes in a command; it is filled in when the command runs and replaced back in output. `+
	`ssh and sudo passwords are asked for automatically; do not request them.`)

// SecretRequest is a tool that asks the user for a secret through the
// vault. The model never sees the value: it gets a placeholder to write
// where the value belongs, and tools that run commands bind it.
func SecretRequest(vault secrets.Vault) Tool {
	return Tool{
		Spec: adapter.ToolSpec{
			Name:        SecretRequestName,
			Label:       "Ask for a secret",
			Description: secretRequestDescription.Text(),
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["name","purpose"],"properties":{` +
				`"name":{"type":"string","pattern":"^[A-Za-z][A-Za-z0-9_]{0,63}$","description":"Short name such as db_password"},` +
				`"purpose":{"type":"string","description":"What it is for, shown to the user"}}}`),
		},
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Name    string `json:"name"`
				Purpose string `json:"purpose"`
			}
			if err := Decode(params, &args); err != nil {
				return Fail("%v", err), nil
			}
			if vault == nil {
				return Fail("this session cannot hold secrets"), nil
			}
			if err := vault.Ask(ctx, args.Name, args.Purpose); err != nil {
				return Fail("the secret %s was not set: %v", args.Name, err), nil
			}
			return Text(fmt.Sprintf("The secret is set. Write {{secret:%s}} where its value goes.", args.Name)), nil
		},
	}
}

// SecretGenerateName is the name of the tool SecretGenerate returns.
const SecretGenerateName = "secret_generate"

// generator is a vault that can make passwords.
type generator interface {
	Generate(ctx context.Context, name, purpose string, rule secrets.PasswordRule) error
}

var secretGenerateDescription = prompt.New("tools/toolkit/secret/generate", `Make a new random password, such as for a database user or an account you are about to create, without seeing it. The user is shown it once to keep; `+
	`you write {{lit "{{secret:NAME}}"}} where it goes in a command, as for {{tool "secret_request"}}. Say what the system allows: length and kinds of characters.`)

// SecretGenerate makes a password that the user is shown and no model sees,
// for a new account, database user or key.
func SecretGenerate(vault secrets.Vault) Tool {
	return Tool{
		Spec: adapter.ToolSpec{
			Name:        SecretGenerateName,
			Label:       "Make a password",
			Description: secretGenerateDescription.Text(),
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["name","purpose"],"properties":{` +
				`"name":{"type":"string","pattern":"^[A-Za-z][A-Za-z0-9_]{0,63}$","description":"Short name such as app_db_password"},` +
				`"purpose":{"type":"string","description":"What it is for, shown to the user"},` +
				`"length":{"type":"integer","minimum":12,"maximum":128,"description":"Default 24"},` +
				`"lower":{"type":"boolean"},"upper":{"type":"boolean"},"digits":{"type":"boolean"},"symbols":{"type":"boolean","description":"Leave all four out for all of them"},` +
				`"symbolSet":{"type":"string","description":"The symbols the system allows, when it limits them"},` +
				`"unambiguous":{"type":"boolean","description":"Leave out characters that look alike, for passwords people type"}}}`),
		},
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Name, Purpose                 string
				Length                        int
				Lower, Upper, Digits, Symbols bool
				SymbolSet                     string `json:"symbolSet"`
				Unambiguous                   bool
			}
			if err := Decode(params, &args); err != nil {
				return Fail("%v", err), nil
			}
			maker, ok := vault.(generator)
			if !ok {
				return Fail("this session cannot make passwords"), nil
			}
			rule := secrets.PasswordRule{Length: args.Length, Lower: args.Lower, Upper: args.Upper, Digits: args.Digits, Symbols: args.Symbols, SymbolSet: args.SymbolSet, Unambiguous: args.Unambiguous}
			if err := maker.Generate(ctx, args.Name, args.Purpose, rule); err != nil {
				return Fail("no password was made: %v", err), nil
			}
			return Text(fmt.Sprintf("A password is made and set as %[1]s. Write {{secret:%[1]s}} where it goes; the user has it.", args.Name)), nil
		},
	}
}
