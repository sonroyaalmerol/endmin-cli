// Package worker runs the worker models of any workflow: cheaper models that
// do a task in a tool loop of their own and report back in a fixed shape, while
// the expensive primary model keeps to judgement.
//
// Run does a task on the first model of a pool that can. RunLoop is the one way
// to run a worker's loop, in this process or an agent's, for a workflow that
// handles failures its own way. A Monitor shows every worker live and keeps
// its log, and a Team says which worker fits which kind of task.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	otelmetrics "github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics/otel"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// ErrNoWorker says no worker model is configured.
var ErrNoWorker = errors.New("worker: no worker model is configured")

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
	Runnable func(ctx context.Context) failover.Runnable
	// Ledger remembers failing models; workers of one session share it.
	Ledger *failover.Ledger
	// Monitor shows the worker while it works.
	Monitor *Monitor
	// SystemPrompt tells the worker how to work.
	SystemPrompt prompt.Text
	// Tools are what the worker may use.
	Tools      []toolkit.Tool
	Builtins   []string
	Gate       toolloop.Gate
	ShellGuard string
	// Stage is the report schema the worker submits, such as
	// spec.StageOperate.
	Stage     spec.StageID
	Workspace string
	Env       []string
	Watch     func(ctx context.Context, tool string, args json.RawMessage) (done func())
	MaxTurns  int
	Deadline  time.Duration
	// Metrics receives failover, compaction and tool events; nil discards them.
	Metrics        metrics.Recorder
	TracerProvider trace.TracerProvider
	OnAccount      func(provider, from, to, reason string)
}

// Chain are the models that can be workers in role's pool, or in the first
// pool it inherits from that has any. The pools of the roles that lead a
// session are not among those: a task its own lead would do is better not
// handed over. Workers are
// models with an API, and agy, whose process the host restricts to the
// worker's tools; other agents bring tools the harness does not control.
func Chain(models spec.ModelConfig, role spec.Role) []string {
	for ; role != "" && !role.Spec().Leads; role = role.Spec().Inherits {
		if chain := workableModels(models, models.Chain(role)); len(chain) > 0 {
			return chain
		}
	}
	return nil
}

func ChainFor(models spec.ModelConfig, role spec.Role, current *spec.Current) []string {
	return workableModels(models, models.ChainFor(role, current))
}

func workableModels(models spec.ModelConfig, keys []string) []string {
	var chain []string
	for _, key := range keys {
		if canWork(models, key) {
			chain = append(chain, key)
		}
	}
	return chain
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
	ctx, span := otelmetrics.StartStageSpan(ctx, cfg.TracerProvider, "", string(cfg.Stage), cfg.Role.String())
	defer func() { otelmetrics.EndSpan(span, err) }()
	cfg.Metrics = otelmetrics.WrapRecorder(cfg.Metrics, cfg.TracerProvider)
	if len(cfg.Models) == 0 || cfg.Client == nil {
		return output, "", ErrNoWorker
	}
	ctx = metrics.WithScope(ctx, metrics.CallScope{Role: cfg.Role.String(), Stage: string(cfg.Stage)})
	monitor := cfg.Monitor
	if monitor == nil {
		monitor = NewMonitor(nil, "")
	}
	var skipped []string
	options := failover.WalkOptions{
		Slot:    cfg.Role.String(),
		List:    cfg.Models,
		Ledger:  cfg.Ledger,
		Metrics: cfg.Metrics,
		Try: func(key string) (err error) {
			provider, _, _ := strings.Cut(key, "/")
			return failover.WalkAccounts(ctx, failover.AccountWalkOptions{
				Provider: provider,
				Model:    key,
				Source:   cfg.Client.Accounts,
				Metrics:  cfg.Metrics,
				OnSwitch: func(from, to, reason string) {
					if cfg.OnAccount != nil {
						cfg.OnAccount(provider, from, to, reason)
					}
				},
				Try: func(attemptCtx context.Context, _ string) error {
					feed := monitor.Start(cfg.Role, key, update, skipped...)
					var runErr error
					output, runErr = RunLoop(attemptCtx, cfg.AgentLoop, feed, loopFor(cfg, key, task, feed.progress))
					feed.Finish(Outcome(runErr))
					return runErr
				},
			})
		},
		OnSkip: func(key, reason string) { skipped = append(skipped, key+": "+reason) },
	}
	if cfg.Runnable != nil {
		options.Runnable = cfg.Runnable(ctx)
	}
	model, err = failover.Walk(ctx, options)
	return output, model, err
}

func loopFor(cfg Config, key, task string, update adapter.Update) *toolloop.Loop {
	provider, id, _ := strings.Cut(key, "/")
	return &toolloop.Loop{
		Client:       cfg.Client,
		Model:        spec.ModelRef{Provider: provider, ID: id},
		Stage:        cfg.Stage,
		SystemPrompt: cfg.SystemPrompt,
		Prompt:       task,
		Workspace:    cfg.Workspace,
		Tools:        loopTools(cfg.Tools, update),
		Builtins:     append([]string{}, cfg.Builtins...),
		Gate:         cfg.Gate,
		ShellGuard:   cfg.ShellGuard,
		Env:          cfg.Env,
		Watch:        cfg.Watch,
		MaxTurns:     cfg.MaxTurns,
		Deadline:     cfg.Deadline,
		Metrics:      cfg.Metrics,
	}
}

// ErrNoAgentLoop says the session has no way to run a worker on an agent model.
var ErrNoAgentLoop = errors.New("worker: this session cannot run workers on agent models such as agy")

// RunLoop runs a worker's loop on the model feed was started for: in this
// process for a model with an API, in a process of its own for agy. Either way
// the worker has the same tools, behind the same gate, the user's guidance
// for its role, and every step goes to feed. The caller finishes the feed, as it may run the loop again.
func RunLoop(ctx context.Context, agents adapter.AgentLoop, feed *Feed, loop *toolloop.Loop) (spec.StageOutput, error) {
	ctx = metrics.WithScope(ctx, metrics.CallScope{Stage: string(loop.Stage), Role: feed.role.String(), Operation: "worker_loop"})
	own := loop.OnEvent
	loop.OnEvent = func(event toolloop.LoopEvent) {
		if own != nil {
			own(event)
		}
		feed.Event(event)
	}
	loop.OnAlive = feed.alive
	if loop.AgentDir == "" {
		loop.AgentDir = feed.monitor.agentDir
	}
	if guide := feed.monitor.guide; guide != nil {
		loop.SystemPrompt = prompt.Join(loop.SystemPrompt, guide.Text(guidance.Audience{Workflow: feed.monitor.workflow, Role: feed.role, Task: loop.Prompt}))
		loop.Tools = append(loop.Tools, guide.Tool())
	}
	loop.SystemPrompt = prompt.Join(loop.SystemPrompt, toolInstructions(loop.Tools), glossary.Prompt(loop.Workspace))
	if note := feed.monitor.overNote(feed.role); note != "" {
		loop.Prompt += "\n\n" + note
	}
	output, err := run(ctx, agents, feed.model, loop)
	if err == nil {
		feed.monitor.measure(feed.role, output)
		report, err := output.ReportText()
		if err != nil {
			return output, err
		}
		if report = strings.TrimSpace(report); report != "" {
			feed.Event(toolloop.LoopEvent{Kind: toolloop.LoopText, Text: report})
		}
	}
	return output, err
}

func run(ctx context.Context, agents adapter.AgentLoop, model string, loop *toolloop.Loop) (spec.StageOutput, error) {
	if !spec.IsAntigravity(model) {
		return loop.Run(ctx)
	}
	if agents == nil {
		return spec.StageOutput{}, failover.With(failover.Unavailable, ErrNoAgentLoop)
	}
	return agents(ctx, model, loop)
}

// measure remembers whether a worker's output was too long.
func (m *Monitor) measure(role spec.Role, output spec.StageOutput) {
	schema, ok := spec.LookupSchema(output.Stage)
	if !ok {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.over == nil {
		m.over = map[spec.Role]string{}
	}
	m.over[role] = schema.Over(output.Markdown)
}

func (m *Monitor) overNote(role spec.Role) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.over[role]
}

// AgentGuidance is the user's guidance for a worker that runs in an agent
// with tools of its own, which RunLoop does not run: its prompt gets this.
func AgentGuidance(feed *Feed, task string) string {
	if feed == nil || feed.monitor.guide == nil {
		return ""
	}
	text := feed.monitor.guide.AgentText(guidance.Audience{Workflow: feed.monitor.workflow, Role: feed.role, Task: task}).String()
	if text == "" {
		return ""
	}
	return "\n\n" + text
}

// Report is the worker's submitted report as the primary model reads it.
func Report(model string, output spec.StageOutput) (adapter.ToolResult, error) {
	report, err := output.ReportText()
	if err != nil {
		return adapter.ToolResult{}, err
	}
	text := fmt.Sprintf("%s finished with outcome %s.\n\n%s", model, output.Outcome, report)
	return adapter.ToolResult{Text: text, IsError: output.Outcome == spec.OutcomeBlocked}, nil
}

// loopTools adapts toolkit tools to the worker loop: a failed result is an
// error the worker reads and can correct. update is told what a tool is doing
// while it runs.
func loopTools(tools []toolkit.Tool, update adapter.Update) []toolloop.Tool {
	out := make([]toolloop.Tool, 0, len(tools))
	for _, tool := range tools {
		out = append(out, toolloop.Tool{
			ToolSpec: llm.ToolSpec{Name: tool.Spec.Name, Description: tool.Spec.Description, Parameters: tool.Spec.Parameters},
			Parallel: tool.Spec.ExecutionMode == adapter.ExecutionParallel,
			Deferred: tool.Spec.Deferred,
			Prompt:   tool.Spec.Prompt,
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				result, err := tool.Run(ctx, args, update)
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

func toolInstructions(tools []toolloop.Tool) prompt.Text {
	texts := make([]prompt.Text, 0, len(tools))
	for _, tool := range tools {
		if !tool.Deferred {
			texts = append(texts, tool.Prompt)
		}
	}
	return prompt.Distinct(texts...)
}
