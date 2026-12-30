// Package adapter is the contract between the host and a workflow type.
//
// The host (package core) runs sessions, permissions and the model runtime;
// a workflow type decides what a session works through: its stages, tools and
// routing prompt. A type plugs in by returning a Type whose New builds a
// Driver, and the host only ever talks to that Driver. The coding workflow in
// internal/workflow/types/coding is one such type; another workflow lives in its own
// package beside it.
package adapter

import (
	"context"
	"encoding/json"
	"io/fs"
	"sync"

	"go.opentelemetry.io/otel/trace"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/contract"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/lease"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/working"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/auth/github"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/repeat"
)

// Type is one workflow type the host can run.
type Type struct {
	// Name is the identifier settings and run state store, such as "coding".
	Name string
	// Title is how the type is shown to people.
	Title string
	// Description says what the type is for, in a sentence home's prompt
	// lists the type with.
	Description string
	// Entries are where a run of the type can start, the first being the
	// default; nil is one start.
	Entries []Entry
	// Stages are the stages of the type's runs; nil when it has none.
	Stages *Stages
	// Lead is the model role whose pool leads the type's sessions.
	Lead spec.Role
	// Prompt is the routing system prompt every session of this type starts with.
	Prompt prompt.Text
	// Contracts is the tree the run store serves to the type's sessions; build
	// it with workflow.ContractFS.
	Contracts fs.FS
	Input     contract.Schema
	Output    contract.Schema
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
	New          func(Deps) (Driver, error)
	PromptScopes func(tempDir string) ([]PromptScope, error)
	// Lends is the work this type does for sessions of the others; nil lends
	// none. Crossing between workflows is normal: the host gives every type
	// what the others lend.
	Lends *Lending
}

type PromptScope struct {
	Name        string
	Prompt      prompt.Text
	Offered     []string
	Tools       []llm.ToolSpec
	FromSession bool
}

func WorkerScope(name string, brief prompt.Text, loop *toolloop.Loop) (PromptScope, error) {
	loop.Tools = append(loop.Tools, (&guidance.Guide{}).Tool())
	tools, err := loop.Offered()
	if err != nil {
		return PromptScope{}, err
	}
	scope := PromptScope{Name: name, Prompt: brief}
	for _, tool := range tools {
		scope.Offered = append(scope.Offered, tool.Name)
		scope.Tools = append(scope.Tools, tool.ToolSpec)
	}
	return scope, nil
}

// Lending is a tool a workflow type lends to the others, so that a session
// does a piece of another's work without leaving its own.
type Lending struct {
	// Tool builds the tool for a session of another type. It takes its work as
	// {"task": "..."}; the host adds what the session knows to the task.
	Tool func(Deps) Tool
	// Purpose says, in a sentence for the router, what work the borrowing
	// type can now do without a switch.
	Purpose string
}

// Tool is a tool with the code that runs it.
type Tool struct {
	Spec ToolSpec
	Run  func(ctx context.Context, params json.RawMessage, update Update) (ToolResult, error)
}

// LazyTool builds the tool on its first Run call.
func LazyTool(spec ToolSpec, build func() Tool) Tool {
	var (
		once sync.Once
		tool Tool
	)
	return Tool{
		Spec: spec,
		Run: func(ctx context.Context, params json.RawMessage, update Update) (ToolResult, error) {
			once.Do(func() { tool = build() })
			return tool.Run(ctx, params, update)
		},
	}
}

// Deps is what the host hands a workflow type when a session starts.
type Deps struct {
	// Host is the session the driver works through: its UI, model, tools and
	// environment.
	Host     spec.Host
	Runner   Runner
	Doer     llm.Doer
	AgentDir string
	// Models is the model config as it is now; ask again for each use so a
	// change in the settings applies without a restart.
	Models  func() spec.ModelConfig
	Secrets llm.SecretSource
	// Guide is the user's guidance: instructions and skills for every model.
	Guide *guidance.Guide
	// Repeats warns a model that makes the same failing call again.
	Repeats *repeat.Guard
	// Setting reads a setting by its key, at the time it is needed; nil reads
	// none.
	Setting  func(key string) string
	Env      []string
	Registry *agent.BackendRegistry
	// Memory is the persistent user and repo memory; nil when it could not be
	// opened.
	Memory *memory.Store
	// Events forwards a driver event to the host's clients.
	Events    func(kind string, data any)
	OnAccount func(provider, from, to, reason string)
	// Vault holds the secrets the user typed in this session.
	Vault secrets.Vault
	// ToModel is what everything the type hands a model directly, such as a
	// worker's prompt, has to pass. Tool results pass it on their way out.
	ToModel *modelio.Gate
	// Watch records what a tool changes in the project, for the user to undo.
	// It is called before a worker's tool that may change files runs, with no
	// name for an agent that has tools of its own, and what it returns after.
	Watch func(ctx context.Context, tool string, args json.RawMessage) (done func())
	// AgentLoop runs a loop on a model that comes as an agent process.
	AgentLoop AgentLoop
	// Metrics receives token, tool and failover events; nil discards them.
	Metrics        metrics.Recorder
	TracerProvider trace.TracerProvider
	// Previews shows the user what is built; nil outside a daemon.
	Previews preview.ForRun
	// GitHub is GitHub as the user; nil outside a daemon.
	GitHub GitHub
	// Finish ends the workflow and hands the conversation back; a driver
	// calls it once, when its work is over. Nil hands nothing back.
	Finish func(Finished)
	// Call hands work to another workflow, which comes in front once the
	// turn that asked for it settles; the session pauses until it ended. It
	// says what keeps the call from being made, such as a workflow that is
	// in the stack already or a run named in From that never finished.
	Call func(Call) error
	// Leases starts, keeps and stops what the session needs for a while;
	// nil keeps none.
	Leases lease.Host
}

// ModelConfig is the model config as it is now; empty without Models.
func (d Deps) ModelConfig() spec.ModelConfig {
	if d.Models == nil {
		return spec.ModelConfig{}
	}
	return d.Models()
}

// GitHub asks GitHub's API as the user, whom it has sign in when that is due;
// why tells them what for, in a few words.
type GitHub interface {
	Call(ctx context.Context, why, method, path string, body []byte) (github.Answer, error)
}

// AgentLoop does what loop.Run does, for a model that comes as an agent
// process with a loop of its own, such as agy: the process gets the loop's
// tools and no others. model is the model's key.
type AgentLoop func(ctx context.Context, model string, loop *toolloop.Loop) (spec.StageOutput, error)

// Driver runs one session of a workflow type. The host calls it on every
// session event and routes the type's tools and commands to it.
type Driver interface {
	OnToolCall(ctx context.Context, ev ToolCallEvent) (*Block, map[string]any)
	// Changed is told the files, by their full paths, that a call of the
	// session's model changed. It returns those that are to go back as they
	// were, and what to tell the model of it.
	Changed(ctx context.Context, ev ToolCallEvent, files []string) (back []string, note string)
	OnUsage(ctx context.Context, ev UsageEvent)
	OnAgentSettled(ctx context.Context, ev SettledEvent)
	OnInput(ctx context.Context, ev InputEvent) InputResult
	OnResume(ctx context.Context, ev ResumeEvent) bool
	OnSessionStart(ctx context.Context)
	OnSessionReplaced(ctx context.Context, previous string)
	// Start begins the work of brief, opening the session it runs in.
	Start(ctx context.Context, brief Brief) error
	// Suspend pauses the work for call, as the session's turn ends; the
	// driver is closed after. It returns what only the driver knows of the
	// work so far, which Resume gets back.
	Suspend(ctx context.Context, call Call) (checkpoint string, err error)
	// Resume carries paused or interrupted work on in a new session. The
	// driver is new: it knows only what ret and its own store hold.
	Resume(ctx context.Context, ret Return) error
	ContainsVirtual(path string) bool
	ReadVirtual(path string) ([]byte, error)
	RunFiles() (string, fs.FS)
	Describe() Description
	Execute(ctx context.Context, tool, callID string, params json.RawMessage, onUpdate Update) (ToolResult, error)
	RunCommand(ctx context.Context, name, args string) error
	Close() error
}

// SessionRestorer is a driver whose OnResume carries its work on by itself
// when the agent session it ran in is lost, from a store of its own; the
// host carries any other on with Resume.
type SessionRestorer interface {
	RestoresSession() bool
}

// Stopper is a driver that winds its work down itself when the user ends
// the workflow, rather than only being left.
type Stopper interface {
	Stop(ctx context.Context) error
}

// Handover is a driver that can say what the next workflow of the session
// needs to know of its work, when the user moves on to another one.
type Handover interface {
	Handover(ctx context.Context) string
}

type WorkingContext interface {
	StageAttempt() int
	WorkingContext(ctx context.Context, steered []working.Correction) (string, error)
}

// Block stops a tool call, with the reason the model is told.
type Block = workflow.Block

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

func Register(spec ToolSpec) ToolSpec {
	prompt.Tools(spec.Name)
	return spec
}

func Instructions(specs []ToolSpec) prompt.Text {
	texts := make([]prompt.Text, 0, len(specs))
	for _, spec := range specs {
		if !spec.Deferred {
			texts = append(texts, spec.Prompt)
		}
	}
	return prompt.Distinct(texts...)
}

const foreignShellName = "bash"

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
	"run_shell_command":          toolloop.RunProgramToolName,
	"run_command":                toolloop.RunProgramToolName,
	"shell":                      toolloop.RunProgramToolName,
}

func init() {
	for alias, kind := range nativeToolNames {
		prompt.Tools(alias, kind)
	}
	prompt.Tools(FinishToolName)
}

func NativeToolName(name string) string {
	if name == foreignShellName {
		return toolloop.RunProgramToolName
	}
	if kind, ok := nativeToolNames[name]; ok {
		return kind
	}
	return name
}
