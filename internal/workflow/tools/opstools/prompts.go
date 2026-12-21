package opstools

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/diff"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/inspect"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/query"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/versions"
)

// The tools this package names, for prompts to name them.
func init() {
	prompt.Tools(ExecName, HTTPCheckName, KubectlName, ManualName, NetCheckName, TargetsName, query.Name, diff.Name, inspect.Name, versions.Name, WaitName)
}
