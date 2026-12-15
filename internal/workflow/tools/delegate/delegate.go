// Package delegate hands a task to a worker model: a cheaper model that
// runs its own tool loop over the tools it is given and reports back in a
// fixed shape. A workflow keeps its expensive primary model for judgement
// and lets the worker do the bulk of the tool calls. Any workflow can offer
// a delegate tool over any of its toolkit tools.
package delegate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// ErrNoWorker says no worker model is configured.
var ErrNoWorker = errors.New("delegate: no worker model is configured")

// Config describes one delegate tool.
type Config struct {
	// Spec names and describes the tool for the primary model; Parameters
	// is filled in.
	Spec adapter.ToolSpec
	// Client reaches the worker models.
	Client *llm.Client
	// Models are the worker models to try, in order: when one fails in a
	// way another could avoid, such as a quota, the next one runs the task.
	Models []spec.ModelRef
	// SystemPrompt tells the worker how to work.
	SystemPrompt string
	// Tools are what the worker may use.
	Tools []toolkit.Tool
	// Stage is the report schema the worker submits, such as
	// spec.StageOperate.
	Stage spec.StageID
	// Workspace is a directory the loop runs in; the worker gets no file or
	// shell tools of its own.
	Workspace string
	MaxTurns  int
	Deadline  time.Duration
}

// Models are the worker models of role in models that run as API loops;
// agent backends such as agy cannot run a delegate's tools.
func Models(models spec.ModelConfig, role spec.Role) []spec.ModelRef {
	var refs []spec.ModelRef
	for _, key := range models.Chain(role) {
		provider, id, ok := strings.Cut(key, "/")
		if !ok || provider == "" || id == "" || spec.IsAntigravity(key) {
			continue
		}
		// Provider also knows the built-in API providers, which a config
		// names in its roles without declaring.
		if _, api := models.Provider(provider); api {
			refs = append(refs, spec.ModelRef{Provider: provider, ID: id})
		}
	}
	return refs
}

// Tool is the delegate tool for cfg.
func Tool(cfg Config) toolkit.Tool {
	toolSpec := cfg.Spec
	toolSpec.Parameters = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["task"],"properties":{` +
		`"task":{"type":"string","description":"The whole task: the goal, the targets, what is already known and what to report. The worker sees nothing else."}}}`)
	return toolkit.Tool{
		Spec: toolSpec,
		Run: func(ctx context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Task string `json:"task"`
			}
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			if strings.TrimSpace(args.Task) == "" {
				return toolkit.Fail("give the worker a task"), nil
			}
			if update == nil {
				update = func(string) {}
			}
			return run(ctx, cfg, args.Task, update)
		},
	}
}

func run(ctx context.Context, cfg Config, task string, update adapter.Update) (adapter.ToolResult, error) {
	if len(cfg.Models) == 0 || cfg.Client == nil {
		return toolkit.Fail("%v", ErrNoWorker), nil
	}
	tools := loopTools(cfg.Tools)
	var failures []string
	for _, model := range cfg.Models {
		update("worker " + model.ID + " started")
		loop := &llm.Loop{
			Client:       cfg.Client,
			Model:        model,
			Stage:        cfg.Stage,
			SystemPrompt: cfg.SystemPrompt,
			Prompt:       task,
			Workspace:    cfg.Workspace,
			Tools:        tools,
			Builtins:     []string{},
			MaxTurns:     cfg.MaxTurns,
			Deadline:     cfg.Deadline,
			OnEvent:      progress(model.ID, update),
		}
		output, err := loop.Run(ctx)
		if err == nil {
			return report(model, output), nil
		}
		if ctx.Err() != nil {
			return adapter.ToolResult{}, ctx.Err()
		}
		failures = append(failures, model.Provider+"/"+model.ID+": "+err.Error())
		if errors.Is(err, llm.ErrMaxTurns) || llm.FailoverClassify(err) == llm.FailoverNone {
			break
		}
	}
	return toolkit.Fail("The worker could not finish: %s", strings.Join(failures, "; ")), nil
}

// report is the worker's submitted report as the primary model reads it.
func report(model spec.ModelRef, output spec.StageOutput) adapter.ToolResult {
	text := fmt.Sprintf("Worker %s finished with outcome %s.\n\n%s", model.ID, output.Outcome, strings.TrimSpace(output.Markdown))
	return adapter.ToolResult{Text: text, IsError: output.Outcome == spec.OutcomeBlocked}
}

// loopTools adapts toolkit tools to the worker loop: a failed result is an
// error the worker reads and can correct.
func loopTools(tools []toolkit.Tool) []llm.Tool {
	out := make([]llm.Tool, 0, len(tools))
	for _, tool := range tools {
		out = append(out, llm.Tool{
			ToolSpec: llm.ToolSpec{Name: tool.Spec.Name, Description: tool.Spec.Description, Parameters: tool.Spec.Parameters},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				result, err := tool.Run(ctx, args, nil)
				if err != nil {
					return "", err
				}
				if result.IsError {
					return "", errors.New(result.Text)
				}
				return result.Text, nil
			},
		})
	}
	return out
}

// progress shows each tool the worker calls as one short line.
func progress(model string, update adapter.Update) func(llm.LoopEvent) {
	return func(event llm.LoopEvent) {
		if event.Kind != llm.LoopToolStart {
			return
		}
		args := strings.Join(strings.Fields(event.Text), " ")
		if runes := []rune(args); len(runes) > 120 {
			args = string(runes[:120]) + "…"
		}
		update(fmt.Sprintf("worker %s: %s %s", model, event.Name, args))
	}
}
