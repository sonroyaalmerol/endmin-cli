package coding

import (
	"embed"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"io/fs"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit/codecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/principles"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// Name identifies the coding workflow in settings and run state.
const Name = "coding"

//go:embed prompt.md
var routing string

// routingPrompt is the routing system prompt of every coding session.
var routingPrompt = prompt.New("coding/prompt.md", routing)

//go:embed workers
var workers embed.FS

// workerBriefs are the briefs of the coding workflow's worker sessions.
var workerBriefs = func() map[string]*prompt.Source {
	briefs, err := fs.Sub(workers, "workers")
	if err != nil {
		panic(err) // the embedded folder is always there
	}
	return prompt.NewFS("coding/workers", briefs)
}()

// Contracts is the coding workflow's contract tree: the four stage contracts
// and its worker briefs, laid out as the run store serves them.
var Contracts = sync.OnceValue(func() fs.FS {
	tree, err := workflow.ContractFS(workflow.Stages[:], workerBriefs)
	if err != nil {
		panic(err) // every prompt renders: the prompt tests make sure
	}
	return tree
})

// Type is the coding workflow as the host sees it: Research, Design, Plan and
// Execute over a Git repository, run by the Engine.
func Type() adapter.Type {
	return adapter.Type{
		Name:        Name,
		Title:       "Coding",
		Description: "Changes to software in a Git repository: features, bug fixes, refactors, tests, and reviews or audits of code. Not the configuration of live systems kept in Git, such as GitOps manifests and Helm values: that is ops.",
		Prompt:      prompt.Join(routingPrompt.Text(), codecheck.Rules.Text(), principles.Rules(principles.ForLeads), prosecheck.WriterRules()),
		Contracts:   Contracts(),
		Describe:    Describe,
		Tools:       ExposedToolNames(),
		ToolSets:    ToolSets,
		Lends:       Lending(),
		New: func(deps adapter.Deps) (adapter.Driver, error) {
			judge := classifier.NewLiveScopeChecker(deps.Models, deps.Host)
			return New(deps.Host, deps.Runner, deps.Doer, Config{
				AgentDir:  deps.AgentDir,
				Models:    deps.Models,
				Secrets:   deps.Secrets,
				ToModel:   deps.ToModel,
				AgentLoop: deps.AgentLoop,
				Watch:     deps.Watch,
				Guide:     deps.Guide,
				Env:       deps.Env,
				Registry:  deps.Registry,
				Metrics:   deps.Metrics,
				Scope:     judge,
				ScopeTurn: judge,
				Strike:    judge,
				Rewrite:   judge,
				Memory:    deps.Memory,
				Events:    deps.Events,
				Setting:   deps.Setting,
			}), nil
		},
	}
}
