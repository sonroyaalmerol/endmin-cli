package agent

import (
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

// AgyNativeTools are the tools agy has of its own, which a workflow session
// either maps to the bridge or refuses.
var AgyNativeTools = []string{
	"read_file",
	"run_command",
	"update_steps",
	"send_message",
	"schedule",
	"invoke_subagent",
	"define_subagent",
	"manage_subagents",
	"write_file",
	"edit_file",
	"search_web",
	"run_workflow",
	"swarm",
	"ask_question",
	"generate_image",
}

// AgyResidualTools are agy tools that still show up after the others are
// turned off.
var AgyResidualTools = []string{"manage_task", "list_resources", "read_resource"}

// AgyMCPCallTool is the tool agy calls an MCP server's tool through.
const AgyMCPCallTool = "call_mcp_tool"

// AgyBridge maps agy's names for its file, shell and chat tools to the
// bridge tools that do the same.
var AgyBridge = []struct{ Native, Bridge string }{
	{"view_file", "read_file"},
	{"list_dir", "ls"},
	{"find_by_name", "glob_files"},
	{"replace_file_content", "edit_file"},
	{"write_file", "write"},
	{"run_command", "bash"},
	{"search_web", "web_search"},
	{"ask_question", "ask_user"},
	{"update_steps", "todo"},
	{"manage_task", "todo"},
}

// The agy tools, for prompts to name them; agyBridge says the mapping.
func init() {
	prompt.Tools(AgyNativeTools...)
	prompt.Tools(AgyResidualTools...)
	prompt.Tools(AgyMCPCallTool)
	for _, b := range AgyBridge {
		prompt.Tools(b.Native)
	}
	prompt.Func("agyBridge", agyBridgeText)
}

// agyBridgeText is the mapping as prose: "view_file to read_file, ...".
func agyBridgeText() string {
	parts := make([]string, len(AgyBridge))
	for i, b := range AgyBridge {
		parts[i] = b.Native + " to " + b.Bridge
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}
