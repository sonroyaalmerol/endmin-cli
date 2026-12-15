// Package adapter is the contract between the host and a workflow type.
//
// The host (package core) runs sessions, permissions and the model runtime;
// a workflow type decides what a session works through: its stages, tools and
// routing prompt. A type plugs in by returning a Type whose New builds a
// Driver, and the host only ever talks to that Driver. The coding workflow in
// internal/workflow/coding is one such type; another workflow lives in its own
// package beside it and reuses the stage packages under internal/workflow/stages.
package adapter

import (
	"context"
	"encoding/json"
	"io/fs"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

// Type is one workflow type the host can run.
type Type struct {
	// Name is the identifier settings and run state store, such as "coding".
	Name string
	// Title is how the type is shown to people.
	Title string
	// Description says what the type is for, in a sentence the classifier
	// reads when it decides whether a request fits another type better.
	Description string
	// Prompt is the routing system prompt every session of this type starts with.
	Prompt string
	// Contracts is the tree the run store serves to the type's sessions; build
	// it with workflow.ContractFS.
	Contracts fs.FS
	// Describe lists the tools and commands the type offers, without a session.
	Describe func(spec.ModelConfig) Description
	// Tools are the names of the type's own tools the host serves over the
	// bridge; Describe gives their schemas.
	Tools []string
	// ToolSets lists the tools a session of this type knows and those enabled
	// when it starts. Nil means every described tool, enabled unless its
	// spec says otherwise.
	ToolSets func(Description) (known, active []string)
	// New builds the driver for one session.
	New func(Deps) (Driver, error)
}

// Deps is what the host hands a workflow type when a session starts.
type Deps struct {
	// Host is the session the driver works through: its UI, model, tools and
	// environment.
	Host     spec.Host
	Runner   Runner
	Doer     llm.Doer
	AgentDir string
	Models   spec.ModelConfig
	Secrets  llm.SecretSource
	Skills   SkillSource
	Env      []string
	Registry *agent.BackendRegistry
	// Memory is the persistent user and repo memory; nil when it could not be
	// opened.
	Memory *memory.Store
	// Events forwards a driver event to the host's clients.
	Events func(kind string, data any)
	// Vault holds the secrets the user typed in this session.
	Vault Vault
	// ToModel is what everything the type hands a model directly, such as a
	// worker's prompt, has to pass. Tool results pass it on their way out.
	ToModel *modelio.Gate
}

// Vault holds secrets the user typed for this session. Values live only in
// host memory: a model sees a secret as its placeholder, {{secret:NAME}}, a
// tool binds the value into the process it starts, and every tool result the
// host returns has the values replaced by their placeholders again.
type Vault interface {
	// Ask prompts the user for the secret name with masked input, saying
	// why it is needed, unless the session already holds it.
	Ask(ctx context.Context, name, purpose string) error
	// Value is the secret's value, for a tool to bind into a process.
	Value(name string) (string, bool)
	// Forget drops a value that turned out to be wrong, so the next Ask
	// prompts again.
	Forget(name string)
	// Redact replaces every held value in text with its placeholder.
	Redact(text string) string
}

// Driver runs one session of a workflow type. The host calls it on every
// session event and routes the type's tools and commands to it.
type Driver interface {
	OnToolCall(ctx context.Context, ev ToolCallEvent) (*Block, map[string]any)
	OnUsage(ctx context.Context, ev UsageEvent)
	OnAgentSettled(ctx context.Context, ev SettledEvent)
	OnInput(ctx context.Context, ev InputEvent) InputResult
	OnResume(ctx context.Context, ev ResumeEvent) bool
	OnSessionStart(ctx context.Context)
	OnSessionReplaced(ctx context.Context, previous string)
	ContainsVirtual(path string) bool
	ReadVirtual(path string) ([]byte, error)
	Describe() Description
	Execute(ctx context.Context, tool, callID string, params json.RawMessage, onUpdate Update) (ToolResult, error)
	RunCommand(ctx context.Context, name, args string) error
	Close() error
}

// Block stops a tool call, with the reason the model is told.
type Block = workflow.Block

// SkillSource is where the host keeps the skills a session may read.
type SkillSource interface {
	SkillRoots() []string
	SkillAllowlist() []string
}

// Update reports progress text while a tool runs.
type Update func(text string)

// DescribedToolSets is the default ToolSets: every described tool is known,
// and enabled unless its spec turns it off.
func DescribedToolSets(desc Description) (known, active []string) {
	for _, tool := range desc.Tools {
		known = append(known, tool.Name)
		if tool.DefaultActive == nil || *tool.DefaultActive {
			active = append(active, tool.Name)
		}
	}
	return known, active
}

// nativeToolNames maps the names agents give their built-in tools to one
// name per kind: read, write, edit and bash.
var nativeToolNames = map[string]string{
	"read_file":                  "read",
	"view_file":                  "read",
	"read":                       "read",
	"write_file":                 "write",
	"write_to_file":              "write",
	"create_file":                "write",
	"replace":                    "edit",
	"edit_file":                  "edit",
	"replace_file_content":       "edit",
	"multi_replace_file_content": "edit",
	"edit":                       "edit",
	"run_shell_command":          "bash",
	"run_command":                "bash",
	"shell":                      "bash",
}

// NativeToolName is the kind of an agent's built-in tool, such as bash for
// run_shell_command, or name itself when it is not a known alias. Workflows
// use it to allow or refuse a kind of tool whatever the agent calls it.
func NativeToolName(name string) string {
	if kind, ok := nativeToolNames[name]; ok {
		return kind
	}
	return name
}
