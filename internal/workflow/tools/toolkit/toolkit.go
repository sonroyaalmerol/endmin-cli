// Package toolkit builds a workflow driver from a list of tools.
//
// A workflow type whose work is "call the right tools, with the right
// guards" does not need an engine of its own: it lists its tools, names the
// host tools it refuses, and NewDriver gives it an adapter.Driver. Tool
// packages such as opstools and changeplan return []Tool, so any workflow
// can reuse them by adding them to its list.
package toolkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// Tool is one tool a workflow offers: its schema for the model and the code
// that runs it.
type Tool = adapter.Tool

// Options shape a Driver beyond its tools.
type Options struct {
	// Blocked maps kinds of agent tools the workflow refuses, such as bash,
	// write and edit (see adapter.NativeToolName), to the reason the model
	// is told.
	Blocked map[string]string
	// Redact cleans every result before the model sees it; nil keeps it.
	Redact func(string) string
	// Commands are the slash commands the workflow offers.
	Commands []Command
	// Handover says what the next workflow needs to know of this one's work;
	// nil says nothing.
	Handover func() string
	// Open opens a session of the workflow with first as its first
	// message: a brief starts there, and paused work carries on there with
	// what it kept. Nil can do neither.
	Open func(ctx context.Context, first string) error
	// Resume carries paused work on in its own way; nil opens a session
	// with the work's Return as its first message.
	Resume func(ctx context.Context, ret adapter.Return) error
}

// Command is a slash command and the code that runs it.
type Command struct {
	Spec adapter.CommandSpec
	Run  func(ctx context.Context, args string) error
}

// Driver is an adapter.Driver that offers a fixed set of tools and has no
// stages of its own.
type Driver struct {
	tools   []Tool
	byName  map[string]Tool
	options Options
}

// NewDriver builds a driver over tools. Names must be unique.
func NewDriver(tools []Tool, options Options) (*Driver, error) {
	byName := make(map[string]Tool, len(tools))
	for _, tool := range tools {
		if _, dup := byName[tool.Spec.Name]; dup {
			return nil, fmt.Errorf("toolkit: two tools are named %q", tool.Spec.Name)
		}
		byName[tool.Spec.Name] = tool
	}
	return &Driver{tools: tools, byName: byName, options: options}, nil
}

// Names are the names of tools, in order: a Type's Tools field.
func Names(tools []Tool) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Spec.Name)
	}
	return names
}

// Describe lists tools for the model: a Type's Describe result.
func Describe(tools []Tool) adapter.Description {
	specs := make([]adapter.ToolSpec, 0, len(tools))
	for _, tool := range tools {
		specs = append(specs, tool.Spec)
	}
	return adapter.Description{Tools: specs}
}

func (d *Driver) Describe() adapter.Description {
	description := Describe(d.tools)
	for _, command := range d.options.Commands {
		description.Commands = append(description.Commands, command.Spec)
	}
	return description
}

func (d *Driver) Execute(ctx context.Context, name, _ string, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
	tool, ok := d.byName[name]
	if !ok {
		return adapter.ToolResult{}, fmt.Errorf("toolkit: unknown tool %q", name)
	}
	if update == nil {
		update = func(string) {}
	}
	redact := d.redact()
	params = edit.Fit(params, tool.Spec.Parameters)
	result, err := tool.Run(ctx, params, func(text string) { update(redact(text)) })
	if result.IsError && strings.HasPrefix(result.Text, invalidArguments) {
		// Some agents do not show their model the schema; without it the
		// model can only guess again.
		result.Text += "\nThe parameters of " + name + " are: " + string(tool.Spec.Parameters)
	}
	result.Text = redact(result.Text)
	return result, err
}

func (d *Driver) OnToolCall(_ context.Context, ev adapter.ToolCallEvent) (*adapter.Block, map[string]any) {
	if reason, blocked := d.options.Blocked[adapter.NativeToolName(ev.ToolName)]; blocked {
		return &adapter.Block{Block: true, Reason: reason}, nil
	}
	return nil, nil
}

func (d *Driver) redact() func(string) string {
	if d.options.Redact == nil {
		return func(text string) string { return text }
	}
	return d.options.Redact
}

// The driver has no stages, so session events need no handling.

func (d *Driver) OnUsage(context.Context, adapter.UsageEvent) {}
func (d *Driver) Changed(context.Context, adapter.ToolCallEvent, []string) ([]string, string) {
	return nil, ""
}
func (d *Driver) OnAgentSettled(context.Context, adapter.SettledEvent) {}
func (d *Driver) OnInput(context.Context, adapter.InputEvent) adapter.InputResult {
	return adapter.InputResult{Action: adapter.InputContinue}
}
func (d *Driver) OnResume(context.Context, adapter.ResumeEvent) bool { return false }
func (d *Driver) OnSessionStart(context.Context)                     {}
func (d *Driver) OnSessionReplaced(context.Context, string)          {}
func (d *Driver) ContainsVirtual(string) bool                        { return false }
func (d *Driver) Start(ctx context.Context, brief adapter.Brief) error {
	if d.options.Open == nil {
		return errors.New("toolkit: this workflow cannot be started with a brief")
	}
	return d.options.Open(ctx, brief.Text())
}

// Suspend keeps what the workflow would hand over: a driver with no stages
// holds nothing else.
func (d *Driver) Suspend(ctx context.Context, _ adapter.Call) (string, error) {
	return d.Handover(ctx), nil
}

func (d *Driver) Resume(ctx context.Context, ret adapter.Return) error {
	if d.options.Resume != nil {
		return d.options.Resume(ctx, ret)
	}
	if d.options.Open == nil {
		return errors.New("toolkit: this workflow cannot carry paused work on")
	}
	return d.options.Open(ctx, ret.Text())
}
func (d *Driver) ReadVirtual(path string) ([]byte, error) {
	return nil, fmt.Errorf("toolkit: no virtual file %s", path)
}
func (d *Driver) RunCommand(ctx context.Context, name, args string) error {
	for _, command := range d.options.Commands {
		if command.Spec.Name == name {
			return command.Run(ctx, args)
		}
	}
	return fmt.Errorf("toolkit: unknown command /%s", name)
}
func (d *Driver) Close() error { return nil }

// Handover implements adapter.Handover.
func (d *Driver) Handover(context.Context) string {
	if d.options.Handover == nil {
		return ""
	}
	return d.options.Handover()
}

var _ adapter.Driver = (*Driver)(nil)

// invalidArguments starts every error of Decode.
const invalidArguments = "invalid arguments"

// Decode reads a tool's parameters strictly: unknown fields are an error the
// model can correct, instead of a silently ignored argument.
func Decode(params json.RawMessage, into any) error {
	if len(params) == 0 {
		params = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(params))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf(invalidArguments+": %w", err)
	}
	return nil
}

// Fail is a result the model reads as a failed call it can correct.
func Fail(format string, args ...any) adapter.ToolResult {
	return adapter.ToolResult{Text: fmt.Sprintf(format, args...), IsError: true}
}

// Text is a successful result.
func Text(text string) adapter.ToolResult {
	return adapter.ToolResult{Text: text}
}
