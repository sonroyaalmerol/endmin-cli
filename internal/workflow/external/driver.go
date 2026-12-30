package external

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/jsonrpc"
	otelmetrics "github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics/otel"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

var emptyObject = json.RawMessage(`{}`)

type briefPayload struct {
	Task    string           `json:"task,omitempty"`
	Entry   string           `json:"entry,omitempty"`
	Context string           `json:"context,omitempty"`
	From    string           `json:"from,omitempty"`
	Prior   *finishedPayload `json:"prior,omitempty"`
	Project string           `json:"project,omitempty"`
	Args    json.RawMessage  `json:"args,omitempty"`
}

type workflowRef struct {
	Workflow string `json:"workflow,omitempty"`
}

type finishedPayload struct {
	workflowRef
	RunID   string          `json:"runId,omitempty"`
	Outcome adapter.Outcome `json:"outcome,omitempty"`
	Report  string          `json:"report,omitempty"`
	Changed []string        `json:"changed,omitempty"`
	Value   json.RawMessage `json:"value,omitempty"`
}

type callPayload struct {
	workflowRef
	Why   string       `json:"why,omitempty"`
	Brief briefPayload `json:"brief,omitempty"`
}

type returnPayload struct {
	workflowRef
	RunID        string           `json:"runId,omitempty"`
	Brief        briefPayload     `json:"brief,omitempty"`
	Checkpoint   string           `json:"checkpoint,omitempty"`
	Conversation string           `json:"conversation,omitempty"`
	Call         *callPayload     `json:"call,omitempty"`
	Result       *finishedPayload `json:"result,omitempty"`
	Interrupted  bool             `json:"interrupted,omitempty"`
}

type startResult struct {
	Finished *finishedPayload `json:"finished,omitempty"`
}

type suspendResult struct {
	Checkpoint string `json:"checkpoint"`
}

type executeParams struct {
	Tool   string          `json:"tool"`
	CallID string          `json:"callId,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
}

type executeResult struct {
	adapter.ToolResult
	Finished *finishedPayload `json:"finished,omitempty"`
}

type runCommandParams struct {
	Name string `json:"name"`
	Args string `json:"args,omitempty"`
}

type onToolCallParams struct {
	ID       string          `json:"id,omitempty"`
	ToolName string          `json:"toolName"`
	Input    json.RawMessage `json:"input,omitempty"`
}

type onToolCallResult struct {
	Block   *adapter.Block  `json:"block,omitempty"`
	Details json.RawMessage `json:"details,omitempty"`
}

type onInputParams struct {
	Text      string `json:"text"`
	Source    string `json:"source,omitempty"`
	HasImages bool   `json:"hasImages,omitempty"`
}

type onAgentSettledParams struct {
	Aborted bool `json:"aborted,omitempty"`
}

type Driver struct {
	m       *Manifest
	deps    adapter.Deps
	timeout time.Duration
	proc    *childProcess
}

func newDriver(m *Manifest, deps adapter.Deps) (*Driver, error) {
	timeout, err := m.rpcTimeout()
	if err != nil {
		return nil, err
	}
	proc, err := startProcess(m, driverWorkspace(deps), deps.Env)
	if err != nil {
		return nil, fmt.Errorf("external driver %q: %w", m.Name, err)
	}
	return &Driver{m: m, deps: deps, timeout: timeout, proc: proc}, nil
}

func driverWorkspace(deps adapter.Deps) string {
	if deps.Host != nil {
		if cwd := strings.TrimSpace(deps.Host.Cwd()); cwd != "" {
			return cwd
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return ""
}

func (d *Driver) call(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.proc.call(ctx, d.timeout, method, params)
}

func (d *Driver) finish(p *finishedPayload) {
	if p == nil || d.deps.Finish == nil {
		return
	}
	finished := adapter.Finished{
		Workflow: p.Workflow,
		RunID:    p.RunID,
		Outcome:  p.Outcome,
		Report:   p.Report,
		Changed:  p.Changed,
		Value:    p.Value,
	}
	if p.Outcome == adapter.OutcomeDone {
		if err := validateObject(d.m.OutputSchema, p.Value); err != nil {
			finished.Outcome, finished.Value = adapter.OutcomeBlocked, nil
			finished.Report = strings.TrimSpace(p.Report) + "\n\n/value: " + err.Error()
		}
	}
	d.deps.Finish(finished)
}

func validateObject(schema dataSchema, object json.RawMessage) error {
	if schema.IsZero() {
		return nil
	}
	if len(object) == 0 {
		object = emptyObject
	}
	return schema.Validate(object)
}

type describeWire struct {
	Tools    []toolWire            `json:"tools"`
	Commands []adapter.CommandSpec `json:"commands"`
}

func (d *Driver) Describe() adapter.Description {
	var wire describeWire
	result, err := d.proc.callTimeout(d.timeout, methodDescribe, nil)
	if err == nil && len(result) > 0 && !isNullRaw(result) {
		if decodeErr := json.Unmarshal(result, &wire); decodeErr != nil {
			wire = describeWire{}
		}
	}
	description := adapter.Description{Commands: wire.Commands}
	for _, tool := range wire.Tools {
		description.Tools = append(description.Tools, tool.spec())
	}
	if len(description.Tools) == 0 {
		description.Tools = d.m.toolSpecs()
	}
	return description
}

func (d *Driver) Start(ctx context.Context, brief adapter.Brief) (err error) {
	ctx, span := otelmetrics.StartStageSpan(ctx, d.deps.TracerProvider, d.m.Name, methodStart, "external")
	defer func() { otelmetrics.EndSpan(span, err) }()
	if err := validateObject(d.m.InputSchema, brief.Args); err != nil {
		return fmt.Errorf("external driver %q: args: %w", d.m.Name, err)
	}
	payload, err := json.Marshal(briefPayloadOf(brief))
	if err != nil {
		return err
	}
	result, err := d.call(ctx, methodStart, payload)
	if err != nil {
		return err
	}
	var response startResult
	if len(result) > 0 && !isNullRaw(result) {
		if err := json.Unmarshal(result, &response); err != nil {
			return fmt.Errorf("external driver %q: %s: decode result: %w", d.m.Name, methodStart, err)
		}
	}
	d.finish(response.Finished)
	return nil
}

func (d *Driver) Suspend(ctx context.Context, call adapter.Call) (string, error) {
	payload, err := json.Marshal(callPayloadOf(call))
	if err != nil {
		return "", err
	}
	result, err := d.call(ctx, methodSuspend, payload)
	if err != nil {
		return "", err
	}
	var response suspendResult
	if len(result) > 0 && !isNullRaw(result) {
		if err := json.Unmarshal(result, &response); err != nil {
			return "", fmt.Errorf("external driver %q: %s: decode result: %w", d.m.Name, methodSuspend, err)
		}
	}
	return response.Checkpoint, nil
}

func (d *Driver) Resume(ctx context.Context, ret adapter.Return) (err error) {
	ctx, span := otelmetrics.StartStageSpan(ctx, d.deps.TracerProvider, d.m.Name, methodResume, "external")
	defer func() { otelmetrics.EndSpan(span, err) }()
	payload, err := json.Marshal(returnPayloadOf(ret))
	if err != nil {
		return err
	}
	result, err := d.call(ctx, methodResume, payload)
	if err != nil {
		return err
	}
	var response startResult
	if len(result) > 0 && !isNullRaw(result) {
		if err := json.Unmarshal(result, &response); err != nil {
			return fmt.Errorf("external driver %q: %s: decode result: %w", d.m.Name, methodResume, err)
		}
	}
	d.finish(response.Finished)
	return nil
}

func (d *Driver) Execute(ctx context.Context, tool, callID string, arguments json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
	payload, err := json.Marshal(executeParams{Tool: tool, CallID: callID, Params: arguments})
	if err != nil {
		return adapter.ToolResult{}, err
	}
	result, err := d.call(ctx, methodExecute, payload)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	var response executeResult
	if len(result) > 0 && !isNullRaw(result) {
		if err := json.Unmarshal(result, &response); err != nil {
			return adapter.ToolResult{}, fmt.Errorf("external driver %q: %s: decode result: %w", d.m.Name, methodExecute, err)
		}
	}
	d.finish(response.Finished)
	return response.ToolResult, nil
}

func (d *Driver) RunCommand(ctx context.Context, name, args string) error {
	payload, err := json.Marshal(runCommandParams{Name: name, Args: args})
	if err != nil {
		return err
	}
	result, err := d.call(ctx, methodRunCommand, payload)
	if isMethodNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var response startResult
	if len(result) > 0 && !isNullRaw(result) {
		if err := json.Unmarshal(result, &response); err != nil {
			return fmt.Errorf("external driver %q: %s: decode result: %w", d.m.Name, methodRunCommand, err)
		}
	}
	d.finish(response.Finished)
	return nil
}

func (d *Driver) OnToolCall(ctx context.Context, ev adapter.ToolCallEvent) (*adapter.Block, map[string]any) {
	input, err := json.Marshal(ev.Input)
	if err != nil {
		return &adapter.Block{Block: true, Reason: err.Error()}, nil
	}
	payload, err := json.Marshal(onToolCallParams{ID: ev.ID, ToolName: ev.ToolName, Input: input})
	if err != nil {
		return &adapter.Block{Block: true, Reason: err.Error()}, nil
	}
	result, err := d.call(ctx, methodOnToolCall, payload)
	if err != nil {
		if isMethodNotFound(err) {
			return nil, nil
		}
		return &adapter.Block{Block: true, Reason: err.Error()}, nil
	}
	var response onToolCallResult
	if len(result) > 0 && !isNullRaw(result) {
		if err := json.Unmarshal(result, &response); err != nil {
			return &adapter.Block{Block: true, Reason: err.Error()}, nil
		}
	}
	var details map[string]any
	if len(response.Details) > 0 && !isNullRaw(response.Details) {
		if err := json.Unmarshal(response.Details, &details); err != nil {
			return &adapter.Block{Block: true, Reason: err.Error()}, nil
		}
	}
	return response.Block, details
}

func (d *Driver) OnInput(ctx context.Context, ev adapter.InputEvent) adapter.InputResult {
	payload, err := json.Marshal(onInputParams{Text: ev.Text, Source: ev.Source, HasImages: ev.HasImages})
	if err != nil {
		return adapter.InputResult{Action: adapter.InputContinue}
	}
	result, err := d.call(ctx, methodOnInput, payload)
	if err != nil {
		return adapter.InputResult{Action: adapter.InputContinue}
	}
	var response adapter.InputResult
	if len(result) > 0 && !isNullRaw(result) {
		if err := json.Unmarshal(result, &response); err != nil {
			return adapter.InputResult{Action: adapter.InputContinue}
		}
	}
	return response
}

func (d *Driver) OnSessionStart(ctx context.Context) {
	_, err := d.call(ctx, methodOnSessionStart, nil)
	if err != nil && !isMethodNotFound(err) {
		return
	}
}

func (d *Driver) OnAgentSettled(ctx context.Context, ev adapter.SettledEvent) {
	payload, err := json.Marshal(onAgentSettledParams{Aborted: ev.Aborted})
	if err != nil {
		return
	}
	_, err = d.call(ctx, methodOnAgentSettled, payload)
	if err != nil && !isMethodNotFound(err) {
		return
	}
}

func (d *Driver) Stop(ctx context.Context) error {
	_, err := d.call(ctx, methodStop, nil)
	if isMethodNotFound(err) {
		return nil
	}
	return err
}

func (d *Driver) Close() error {
	return d.proc.Close()
}

func (d *Driver) Changed(context.Context, adapter.ToolCallEvent, []string) ([]string, string) {
	return nil, ""
}

func (d *Driver) OnUsage(context.Context, adapter.UsageEvent) {}

func (d *Driver) OnResume(context.Context, adapter.ResumeEvent) bool { return false }

func (d *Driver) OnSessionReplaced(context.Context, string) {}

func (d *Driver) ContainsVirtual(string) bool { return false }

func (d *Driver) RunFiles() (string, fs.FS) { return "", nil }

func (d *Driver) ReadVirtual(path string) ([]byte, error) {
	return nil, fmt.Errorf("external driver %q: no virtual file %s", d.m.Name, path)
}

func isMethodNotFound(err error) bool {
	if err == nil {
		return false
	}
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) {
		return false
	}
	return rpcErr.Code == jsonrpc.CodeMethodNotFound
}

func briefPayloadOf(brief adapter.Brief) briefPayload {
	payload := briefPayload{
		Task:    brief.Task,
		Entry:   brief.Entry,
		Context: brief.Context,
		From:    brief.From,
		Project: brief.Project,
		Args:    brief.Args,
	}
	if brief.Prior != nil {
		prior := finishedPayloadOf(*brief.Prior)
		payload.Prior = &prior
	}
	return payload
}

func finishedPayloadOf(finished adapter.Finished) finishedPayload {
	return finishedPayload{
		workflowRef: workflowRef{Workflow: finished.Workflow},
		RunID:       finished.RunID,
		Outcome:     finished.Outcome,
		Report:      finished.Report,
		Changed:     finished.Changed,
		Value:       finished.Value,
	}
}

func callPayloadOf(call adapter.Call) callPayload {
	return callPayload{
		workflowRef: workflowRef{Workflow: call.Workflow},
		Why:         call.Why,
		Brief:       briefPayloadOf(call.Brief),
	}
}

func returnPayloadOf(ret adapter.Return) returnPayload {
	payload := returnPayload{
		workflowRef:  workflowRef{Workflow: ret.Workflow},
		RunID:        ret.RunID,
		Brief:        briefPayloadOf(ret.Brief),
		Checkpoint:   ret.Checkpoint,
		Conversation: ret.Conversation,
		Interrupted:  ret.Interrupted,
	}
	if ret.Call != nil {
		call := callPayloadOf(*ret.Call)
		payload.Call = &call
	}
	if ret.Result != nil {
		result := finishedPayloadOf(*ret.Result)
		payload.Result = &result
	}
	return payload
}

var (
	_ adapter.Driver  = (*Driver)(nil)
	_ adapter.Stopper = (*Driver)(nil)
)
