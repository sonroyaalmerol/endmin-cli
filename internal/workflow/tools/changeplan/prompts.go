package changeplan

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

// The tools this package names, for prompts to name them.
func init() {
	prompt.Tools(Name)
}

// description is the tool's description, read by the model that plans.
var description = prompt.New("tools/changeplan/description", "Make changes: propose every step at once. The user sees the whole plan and approves each step before it runs; the harness runs each step's run "+
	"command and its check, stops at the first that fails, and offers to run the rollbacks of the steps done, newest first. "+
	"A check must exit {{lit \"0\"}} only when the change worked, such as systemctl is-active nginx. Write commands in each target's dialect; "+
	"use sudo and {{secret \"NAME\"}} as in any other command. With target {{lit \"cloudflare\"}} they are API requests, as that target's introduction says. Assess first: never propose a step you have not checked is needed.")
