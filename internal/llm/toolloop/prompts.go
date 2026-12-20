package toolloop

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

// The tools this package names, for prompts to name them.
func init() {
	prompt.Tools(GoBreakCheckToolName, EditFileToolName, GlobFilesToolName, GrepSearchToolName, ReadFileToolName, ReadToolName, ListToolName, EditToolName, WriteToolName, BashToolName, GitInspectToolName, GoCheckToolName, RunScriptToolName, SubmitToolName, WebSearchToolName, WebFetchToolName)
}
