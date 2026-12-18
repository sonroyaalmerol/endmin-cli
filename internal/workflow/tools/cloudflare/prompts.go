package cloudflare

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

// The tools this package names, for prompts to name them.
func init() {
	prompt.Tools(Name)
}

// Introduction tells a technician what the target is.
var Introduction = prompt.New("tools/cloudflare/introduction", `Target {{lit "cloudflare"}}: the user's Cloudflare account, through its API. Read it with the {{tool "cloudflare"}} tool; it is no host, so {{tool "ops_exec"}} and {{tool "ops_manual"}} do not work on it.`)
