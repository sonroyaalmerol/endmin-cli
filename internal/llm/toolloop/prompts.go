package toolloop

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

// The tools this package names, for prompts to name them.
func init() {
	prompt.Tools(BreakCheckToolName, EditFileToolName, GlobFilesToolName, GrepSearchToolName, ReadFileToolName, ReadToolName, ListToolName, EditToolName, WriteToolName, BashToolName, BackgroundToolName, GitInspectToolName, ProjectCheckToolName, RunScriptToolName, SubmitToolName, WaitUntilToolName, WebSearchToolName, WebFetchToolName)
}
