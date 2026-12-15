package toolkit

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// SecretRequestName is the name of the tool SecretRequest returns.
const SecretRequestName = "secret_request"

// SecretRequest is a tool that asks the user for a secret through the
// vault. The model never sees the value: it gets a placeholder to write
// where the value belongs, and tools that run commands bind it.
func SecretRequest(vault secrets.Vault) Tool {
	return Tool{
		Spec: adapter.ToolSpec{
			Name:  SecretRequestName,
			Label: "Ask for a secret",
			Description: "Ask the user for a password, token or key without seeing it. Afterwards write {{secret:NAME}} " +
				"where the value goes in a command; it is filled in when the command runs and replaced back in output. " +
				"ssh and sudo passwords are asked for automatically; do not request them.",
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
