package cloudflare

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

// The tools this package names, for prompts to name them.
func init() {
	prompt.Tools(Name, guard.OpsExec)
}

// Introduction tells a technician what the target is.
var Introduction = prompt.New("tools/cloudflare/introduction", `Target {{lit "cloudflare"}}: the user's Cloudflare account, through its API. Read it with the {{tool "cloudflare"}} tool; it is no host, so {{tool "ops_manual"}} does not work on it and {{tool "ops_exec"}} only changes it, with why and check.`)
