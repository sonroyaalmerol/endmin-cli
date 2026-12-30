package declared

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp/external"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/manifest"
	codegraphtools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/mcpbridge"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/results"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// hostTools are the host's tools a workflow may list.
var hostTools = []string{
	toolloop.ReadFileToolName, toolloop.ListToolName, toolloop.GlobFilesToolName, toolloop.GrepSearchToolName,
	toolloop.EditFileToolName, toolloop.WriteToolName, toolloop.RunProgramToolName, toolloop.BackgroundToolName,
	toolloop.GitInspectToolName, toolloop.ProjectCheckToolName, toolloop.RunScriptToolName, toolloop.WaitUntilToolName,
	toolloop.WebSearchToolName, toolloop.WebFetchToolName,
}

// agentNames are what agents with tools of their own call the same ones.
var agentNames = map[string]string{
	toolloop.ReadFileToolName:   "read",
	toolloop.EditFileToolName:   "edit",
	toolloop.GrepSearchToolName: "grep",
	toolloop.GlobFilesToolName:  "find",
}

// everySession are the host's tools every session has.
var everySession = []string{guidance.ReadSkillName, workflow.AskUserTool, workflow.TodoTool, workflow.ReadMoreTool, workflow.ContextInspectTool, results.Search, results.Read}

// ownTools are the tools the workflows bring themselves: memory for every
// session, the code graph and those of MCP servers for the ones that list
// them.
func ownTools(deps adapter.Deps, servers []toolkit.Tool) []toolkit.Tool {
	return slices.Concat(memory.Tools(deps.Memory, deps.Host), codegraphtools.Tools(cwdOf(deps), deps.Env), servers)
}

// sessionTools are the names a session with the listed tools has them by.
func sessionTools(m *manifest.Manifest, listed []string) []string {
	names := slices.Concat(everySession, toolkit.Names(memory.Tools(nil, nil)))
	exposed := mcpbridge.Exposed(serverToolNames(m))
	for _, name := range listed {
		if as, ok := exposed[name]; ok {
			name = as
		}
		names = append(names, name)
		if as, ok := agentNames[name]; ok {
			names = append(names, as)
		}
	}
	return names
}

// knownTools are all the tools a session of a workflow could have.
func knownTools(desc adapter.Description) []string {
	names := slices.Concat(hostTools, everySession)
	for _, name := range hostTools {
		if as, ok := agentNames[name]; ok {
			names = append(names, as)
		}
	}
	for _, tool := range desc.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// toolLists are the tools a workflow lists, by where it does.
func toolLists(m *manifest.Manifest) map[string][]string {
	lists := map[string][]string{"tools": m.Tools}
	for _, stage := range m.Stages {
		lists[fmt.Sprintf("stage %q", stage.Name)] = stage.Tools
	}
	return lists
}

// serverToolNames are the tools of MCP servers a workflow lists, as it writes
// them.
func serverToolNames(m *manifest.Manifest) []string {
	var names []string
	for _, tools := range toolLists(m) {
		for _, name := range tools {
			if _, _, ok := external.ParseToolName(name); ok {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func checkTools(m *manifest.Manifest) error {
	usable := slices.Concat(hostTools, codegraphtools.Names())
	for where, tools := range toolLists(m) {
		for _, name := range tools {
			if _, _, ok := external.ParseToolName(name); !ok && !slices.Contains(usable, name) {
				return fmt.Errorf("%s: unknown tool %q: use mcp:<server>:<tool>, or one of %s", where, name, strings.Join(usable, ", "))
			}
		}
	}
	return nil
}
