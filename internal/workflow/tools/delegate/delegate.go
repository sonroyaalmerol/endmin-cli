// Package delegate hands a task to a worker model: a cheaper model that
// runs its own tool loop over the tools it is given and reports back in a
// fixed shape. A workflow keeps its expensive primary model for judgement
// and lets the worker do the bulk of the tool calls. A workflow declares
// its workers as a Team and starts one with Run, over any toolkit tools.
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

// Config describes one kind of worker.
type Config struct {
	// Role is the scoped model pool the worker comes from, and Models its
	// models in order; see Chain.
	Role   spec.Role
	Models []string
	// Client reaches the models that have an API, AgentLoop those that come as
	// an agent process.
	Client    *llm.Client
	AgentLoop adapter.AgentLoop
	// Runnable says whether a model can run now; nil tries every one.
	Runnable func(ctx context.Context) llm.FailoverRunnable
	// Ledger remembers failing models; workers of one session share it.
	Ledger *llm.FailoverLedger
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

// Chain are the models that can be workers in role's pool, or in the first
// pool it inherits from that has any. The primary pool is not among those: a
// task the primary model would do is better not handed over. Workers are
// models with an API, and agy, whose process the host restricts to the
// worker's tools; other agents bring tools the harness does not control.
func Chain(models spec.ModelConfig, role spec.Role) []string {
	for ; role != "" && role != spec.Primary; role = role.Spec().Inherits {
		var chain []string
		for _, key := range models.Chain(role) {
			if canWork(models, key) {
				chain = append(chain, key)
			}
		}
		if len(chain) > 0 {
			return chain
		}
	}
	return nil
}

func canWork(models spec.ModelConfig, key string) bool {
	name, id, ok := strings.Cut(key, "/")
	if !ok || id == "" || spec.IsPattern(key) {
		return false
	}
	// Provider also knows the built-in providers, which a config names in its
	// roles without declaring.
	provider, known := models.Provider(name)
	return known && provider.TransportKind() != spec.ProviderKindACP
}

// Run has one worker do task and returns its report and the model that wrote
// it. When a model fails in a way another could avoid, such as a quota, the
// next one of the pool starts over.
func Run(ctx context.Context, cfg Config, task string, update adapter.Update) (output spec.StageOutput, model string, err error) {
	if len(cfg.Models) == 0 || cfg.Client == nil {
		return output, "", ErrNoWorker
	}
	if update == nil {
		update = func(string) {}
	}
	options := llm.FailoverWalkOptions{
		Slot:   cfg.Role.String(),
		List:   cfg.Models,
		Ledger: cfg.Ledger,
		Try: func(key string) (err error) {
			output, err = runOn(ctx, cfg, key, task, update)
			return err
		},
		OnSkip: func(key, reason string) { update(fmt.Sprintf("%s skipped: %s", key, reason)) },
	}
	if cfg.Runnable != nil {
		options.Runnable = cfg.Runnable(ctx)
	}
	model, err = llm.FailoverWalk(ctx, options)
	return output, model, err
}

func runOn(ctx context.Context, cfg Config, key, task string, update adapter.Update) (spec.StageOutput, error) {
	provider, id, _ := strings.Cut(key, "/")
	update(fmt.Sprintf("%s %s started", cfg.Role, id))
	loop := &llm.Loop{
		Client:       cfg.Client,
		Model:        spec.ModelRef{Provider: provider, ID: id},
		Stage:        cfg.Stage,
		SystemPrompt: cfg.SystemPrompt,
		Prompt:       task,
		Workspace:    cfg.Workspace,
		Tools:        loopTools(cfg.Tools),
		Builtins:     []string{},
		MaxTurns:     cfg.MaxTurns,
		Deadline:     cfg.Deadline,
		OnEvent:      progress(cfg.Role.String()+" "+id, update),
	}
	if !spec.IsAntigravity(key) {
		return loop.Run(ctx)
	}
	if cfg.AgentLoop == nil {
		return spec.StageOutput{}, llm.FailoverWith(llm.FailoverUnavailable, errors.New("this session cannot run workers on agent models"))
	}
	return cfg.AgentLoop(ctx, key, loop)
}

// Report is the worker's submitted report as the primary model reads it.
func Report(model string, output spec.StageOutput) adapter.ToolResult {
	text := fmt.Sprintf("%s finished with outcome %s.\n\n%s", model, output.Outcome, strings.TrimSpace(output.Markdown))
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
func progress(worker string, update adapter.Update) func(llm.LoopEvent) {
	return func(event llm.LoopEvent) {
		if event.Kind != llm.LoopToolStart {
			return
		}
		args := strings.Join(strings.Fields(event.Text), " ")
		if runes := []rune(args); len(runes) > 120 {
			args = string(runes[:120]) + "…"
		}
		update(fmt.Sprintf("%s: %s %s", worker, event.Name, args))
	}
}
