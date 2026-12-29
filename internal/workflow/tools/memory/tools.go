// Package memory has the tools that read and write what outlives a session:
// rules, instructions, topics, state and artifacts.
package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const (
	HandoffName = "mem_handoff_get"
	ReadName    = "mem_artifact_read"
	DiffName    = "mem_artifact_diff"
	CommitName  = "mem_artifact_commit"
	StateName   = memory.StateToolName
	RecallName  = "mem_recall"
)

const (
	ErrUnavailable = "Persistent memory is unavailable: no memory store is open in this session. Continue without it."
	ErrReadOnly    = "memory: this worker only reads memory."
)

const maxLines = 2000

const (
	handoffSchema      = `{"type":"object","additionalProperties":false,"properties":{"run_id":{"type":"string","pattern":"^run-[A-Za-z0-9]{6}$"},"stage":{"type":"string","description":"research, design, plan or execute"},"outline":{"type":"boolean"},"heading":{"type":"string"},"occurrence":{"type":"integer","minimum":1},"offset":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1}}}`
	readSchema         = `{"type":"object","additionalProperties":false,"required":["uri"],"properties":{"uri":{"type":"string"},"rev":{"type":"integer","minimum":1},"outline":{"type":"boolean"},"heading":{"type":"string"},"occurrence":{"type":"integer","minimum":1},"offset":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1}}}`
	diffSchema         = `{"type":"object","additionalProperties":false,"required":["uri"],"properties":{"uri":{"type":"string"},"from_rev":{"type":"integer","minimum":1},"to_rev":{"type":"integer","minimum":1},"other_uri":{"type":"string"}}}`
	commitSchema       = `{"type":"object","additionalProperties":false,"required":["uri","content"],"properties":{"uri":{"type":"string"},"content":{"type":"string","minLength":1},"expected_rev":{"type":"integer","minimum":0}}}`
	stateSchema        = `{"type":"object","additionalProperties":false,"required":["op","bucket"],"properties":{"op":{"type":"string","enum":["get","set","delete","list"]},"scope":{"type":"string","enum":["user","repo"]},"bucket":{"type":"string","enum":["rule","instruction","topic","state"]},"key":{"type":"string","maxLength":64},"value":{"type":["string","object"],"description":"for rule: category, content, globs, basis, sources, applicability; for topic: title, content, basis, sources, applicability; for state: any text"}}}`
	workerStateSchema  = `{"type":"object","additionalProperties":false,"required":["op","bucket"],"properties":{"op":{"type":"string","enum":["get","list"]},"scope":{"type":"string","enum":["repo"]},"bucket":{"type":"string","enum":["rule","instruction","topic","state"]},"key":{"type":"string","maxLength":64}}}`
	recallSchema       = `{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string","minLength":1},"scope":{"type":"string","enum":["user","repo"]},"kinds":{"type":"array","items":{"type":"string","enum":["artifact","topic","rule"]}},"limit":{"type":"integer","minimum":1,"maximum":50},"stage":{"type":"string"},"symbols":{"type":"array","items":{"type":"string"}},"paths":{"type":"array","items":{"type":"string"}}}}`
	workerRecallSchema = `{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string","minLength":1},"scope":{"type":"string","enum":["repo"]},"kinds":{"type":"array","items":{"type":"string","enum":["artifact","topic","rule"]}},"limit":{"type":"integer","minimum":1,"maximum":50},"stage":{"type":"string"},"symbols":{"type":"array","items":{"type":"string"}},"paths":{"type":"array","items":{"type":"string"}}}}`
)

var (
	handoffDescription = prompt.New("tools/memory/handoff/description", "Read a stage handoff by stage name (research, design, plan or execute) or stage folder name. Without stage it reads the latest handoff before the current stage. Name a run to read one other than the current run. The answer has the artifact URI, the revision, whether the glossary changed since, the headings, and the text, or the section under heading, windowed by offset and limit. outline leaves the text out. occurrence picks among headings of the same name.")
	readDescription    = prompt.New("tools/memory/read/description", "Read an artifact:// URI, at its latest revision or at rev. outline lists the headings with their lines and leaves the text out. heading gives one Markdown section, and occurrence picks among headings of the same name. offset and limit give a window of lines.")
	diffDescription    = prompt.New("tools/memory/diff/description", "Unified diff of an artifact. It compares revisions of an artifact, by default the latest with its predecessor. Name a second URI to compare it with that artifact.")
	commitDescription  = prompt.New("tools/memory/commit/description", "Save a new revision of an artifact://scope/run/stage/name.md URI. Pass the revision you read as the expected one, and none for a new artifact; a commit against an older revision changes nothing. Stage handoffs and memory topics are saved through their own tools.")
	stateDescription   = prompt.New("tools/memory/state/description", "Read and keep what outlives a session, outside the repository. scope repo (default) is this repository, user every project. bucket rule (key is the name; value {category, content, globs, basis, sources, applicability}; category is code, design, workflow, systems or decisions), topic (key is the slug; value {title, content, basis, sources, applicability}), instruction (the user's own, read only), or state (key and any value). op get, set, delete or list. The rules and the topic index are in your prompt already: get only a topic it names. Keep what a later session should know and cannot find in the project: a preference or a correction, a decision with its reason, how a system is set up. Not progress, what the code or Git says, or anything secret. basis is factual or preference. Give a fact read from the repository the files it rests on as sources, so that a later change flags it for another look. applicability lists stages, symbols or path globs it matters to.")
	workerDescription  = prompt.New("tools/memory/state/worker_description", "Read this repository's memory. bucket rule, topic, instruction or state; op get with a key, or list. Nothing here writes.")
	recallDescription  = prompt.New("tools/memory/recall/description", "Search saved artifacts, handoffs, memory topics and rules for any word of query, ranked by how well they fit the query and the stage, symbols and paths of the work. scope narrows topics and rules, kinds picks what to search.")
)

var specs = []adapter.ToolSpec{
	adapter.Register(adapter.ToolSpec{Name: HandoffName, Label: "Read stage handoff", Description: handoffDescription.Text(), ExecutionMode: adapter.ExecutionParallel, Parameters: json.RawMessage(handoffSchema)}),
	adapter.Register(adapter.ToolSpec{Name: ReadName, Label: "Read artifact", Description: readDescription.Text(), ExecutionMode: adapter.ExecutionParallel, Parameters: json.RawMessage(readSchema)}),
	adapter.Register(adapter.ToolSpec{Name: DiffName, Label: "Compare artifacts", Description: diffDescription.Text(), ExecutionMode: adapter.ExecutionParallel, Parameters: json.RawMessage(diffSchema)}),
	adapter.Register(adapter.ToolSpec{Name: CommitName, Label: "Save artifact", Description: commitDescription.Text(), Parameters: json.RawMessage(commitSchema)}),
	adapter.Register(adapter.ToolSpec{Name: StateName, Label: "Read or keep memory", Description: stateDescription.Text(), Parameters: json.RawMessage(stateSchema)}),
	adapter.Register(adapter.ToolSpec{Name: RecallName, Label: "Search memory", Deferred: true, Description: recallDescription.Text(), ExecutionMode: adapter.ExecutionParallel, Parameters: json.RawMessage(recallSchema)}),
}

func Specs() []adapter.ToolSpec { return slices.Clone(specs) }

type Session struct {
	Store    *memory.Store
	Root     string
	Handoffs *artifact.Store
	RunID    string
	Stage    int
	ReadOnly bool
}

func GlossaryRoot(cwd string) string {
	if cwd == "" {
		return ""
	}
	return glossary.Root(cwd)
}

func (s Session) Call(ctx context.Context, tool string, params json.RawMessage) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if tool == HandoffName {
		return s.handoff(ctx, params)
	}
	if s.Store == nil {
		return "", errors.New(ErrUnavailable)
	}
	switch tool {
	case ReadName:
		return s.read(ctx, params)
	case DiffName:
		return s.diff(ctx, params)
	case CommitName:
		return s.commit(ctx, params)
	case StateName:
		return s.state(params)
	case RecallName:
		return s.recall(ctx, params)
	}
	return "", fmt.Errorf("memory: no tool %q", tool)
}

func Tools(store *memory.Store, host spec.Host) []toolkit.Tool {
	var tools []toolkit.Tool
	for _, offered := range specs {
		if offered.Name == HandoffName {
			continue
		}
		tools = append(tools, toolkit.Tool{
			Spec: offered,
			Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
				session := Session{Store: store}
				if host != nil {
					session.Root = GlossaryRoot(host.Cwd())
				}
				text, err := session.Call(ctx, offered.Name, params)
				if err != nil {
					if cancelled := ctx.Err(); cancelled != nil {
						return adapter.ToolResult{}, cancelled
					}
					return toolkit.Fail("%v", err), nil
				}
				return toolkit.Text(text), nil
			},
		})
	}
	return tools
}

func WorkerTools(store *memory.Store, cwd string) []toolloop.Tool {
	var tools []toolloop.Tool
	for _, offered := range specs {
		description, parameters := offered.Description, offered.Parameters
		switch offered.Name {
		case HandoffName, CommitName:
			continue
		case StateName:
			description, parameters = workerDescription.Text(), json.RawMessage(workerStateSchema)
		case RecallName:
			parameters = json.RawMessage(workerRecallSchema)
		}
		tools = append(tools, toolloop.Tool{
			Name:        offered.Name,
			Parallel:    true,
			Description: description,
			Parameters:  parameters,
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				return Session{Store: store, Root: GlossaryRoot(cwd), ReadOnly: true}.Call(ctx, offered.Name, args)
			},
		})
	}
	return tools
}
