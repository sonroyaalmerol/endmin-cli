package toolloop

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

// ToolServer offers a loop's tools to a model that runs a loop of its own,
// such as an agent process: the same tools, guards and gate as Run gives an
// API model, and the same submission at the end.
type ToolServer struct {
	loop   *Loop
	schema spec.Schema
	index  map[string]Tool
	specs  []llm.ToolSpec

	// calling is held for reading by calls that may overlap.
	calling sync.RWMutex

	mu         sync.Mutex
	rejections progress.Trail
	output     *spec.StageOutput
	failure    error
	done       chan struct{}
}

// Serve prepares the loop's tools without running it.
func (l *Loop) Serve() (*ToolServer, error) {
	schema, index, specs, err := l.prepare()
	if err != nil {
		return nil, err
	}
	return &ToolServer{loop: l, schema: schema, index: index, specs: specs, done: make(chan struct{})}, nil
}

// Tools are all loaded eagerly: a worker's set is small, and only agy workers
// are served this way.
func (s *ToolServer) Tools() []mcp.Tool {
	tools := make([]mcp.Tool, 0, len(s.specs))
	for _, tool := range s.specs {
		tools = append(tools, mcp.Tool{Name: tool.Name, Description: tool.Description.String(), InputSchema: tool.Parameters, Meta: mcp.ToolMeta{AlwaysLoad: true}})
	}
	return tools
}

func (s *ToolServer) Parallel(name string) bool { return s.index[name].Parallel }

func (s *ToolServer) Call(ctx context.Context, name string, args json.RawMessage, _ func(string)) (mcp.Result, error) {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	call := s.loop.unwrap(llm.ToolCall{Name: name, Arguments: string(args)})
	if s.Parallel(call.Name) {
		s.calling.RLock()
		defer s.calling.RUnlock()
	} else {
		s.calling.Lock()
		defer s.calling.Unlock()
	}
	s.mu.Lock()
	finished := s.output != nil || s.failure != nil
	rejections := slices.Clone(s.rejections)
	base := len(rejections)
	s.mu.Unlock()
	if finished {
		return mcp.Result{Text: "Your report was already accepted. End your turn."}, nil
	}
	out := s.loop.runCall(ctx, s.index, s.schema, call, &rejections)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, key := range rejections[base:] {
		s.rejections.Add(key)
	}
	switch {
	case out.err != nil:
		s.finish(nil, out.err)
		return mcp.Result{IsError: true, Text: toolText(out.err)}, nil
	case out.accepted:
		s.finish(&out.output, nil)
		return mcp.Result{Text: "Report accepted. End your turn."}, nil
	}
	if s.loop.OnDelivered != nil && !out.failed && out.text == out.raw {
		s.loop.OnDelivered(call, out.text)
	}
	return mcp.Result{Text: out.text + out.note, Images: out.images}, nil
}

// finish records how the work ended; callers hold mu.
func (s *ToolServer) finish(output *spec.StageOutput, err error) {
	if s.output == nil && s.failure == nil {
		s.output, s.failure = output, err
		close(s.done)
	}
}

// Done is closed once the model submitted its report or may no longer try.
func (s *ToolServer) Done() <-chan struct{} { return s.done }

func (s *ToolServer) Close() error { return s.loop.background.Close() }

// Output is the accepted report, if there is one yet.
func (s *ToolServer) Output() (spec.StageOutput, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.output == nil {
		return spec.StageOutput{}, false, s.failure
	}
	return *s.output, true, nil
}

// WaitingTools answers within a time the caller can wait for: a call that
// takes longer goes on in the background, and the model asks for its result
// with the wait tool. Agents give up on a tool call after a few minutes; a
// test run, or a question to the user, can take longer.
type WaitingTools struct {
	mcp.Handler
	// ctx ends the calls in the background.
	ctx    context.Context
	wait   string
	budget time.Duration

	calls   sync.WaitGroup
	mu      sync.Mutex
	running map[string]*runningCall
}

type runningCall struct {
	name   string
	done   chan struct{}
	result mcp.Result
	err    error
}

// WithWaiting adds the wait tool named wait to tools, and limits every call to
// budget. Calls in progress end with the context they were made with, so that
// has to be the one of the session, not of the call.
func WithWaiting(ctx context.Context, tools mcp.Handler, wait string, budget time.Duration) *WaitingTools {
	return &WaitingTools{Handler: tools, ctx: ctx, wait: wait, budget: budget, running: map[string]*runningCall{}}
}

var waitJobDescription = prompt.New("toolloop/wait_job", `Wait for a tool call that is still running and return its result. Pass the job id from the notice.`)

func (w *WaitingTools) Tools() []mcp.Tool {
	return append(w.Handler.Tools(), mcp.Tool{
		Name:        w.wait,
		Description: waitJobDescription.Text().String(),
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["job"],"properties":{"job":{"type":"string"}}}`),
		Meta:        mcp.ToolMeta{AlwaysLoad: true},
	})
}

func (w *WaitingTools) Parallel(name string) bool {
	return name == w.wait || mcp.RunsParallel(w.Handler, name)
}

func (w *WaitingTools) ReadOnly(name string) bool {
	return name == w.wait || mcp.ReadsOnly(w.Handler, name)
}

func (w *WaitingTools) Call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (mcp.Result, error) {
	if name == w.wait {
		var input struct {
			Job string `json:"job"`
		}
		if err := DecodeArgs(args, &input); err != nil {
			return mcp.Result{IsError: true, Text: err.Error()}, nil
		}
		w.mu.Lock()
		call := w.running[input.Job]
		w.mu.Unlock()
		if call == nil {
			return mcp.Result{IsError: true, Text: fmt.Sprintf("no running job %q", input.Job)}, nil
		}
		return w.await(ctx, input.Job, call)
	}
	id, err := base.RandomHex(4)
	if err != nil {
		return mcp.Result{}, err
	}
	call := &runningCall{name: name, done: make(chan struct{})}
	w.mu.Lock()
	w.running[id] = call
	w.mu.Unlock()
	w.calls.Go(func() {
		defer close(call.done)
		call.result, call.err = w.Handler.Call(w.ctx, name, args, progress)
	})
	return w.await(ctx, id, call)
}

func (w *WaitingTools) await(ctx context.Context, id string, call *runningCall) (mcp.Result, error) {
	timer := time.NewTimer(w.budget)
	defer timer.Stop()
	select {
	case <-call.done:
		w.mu.Lock()
		delete(w.running, id)
		w.mu.Unlock()
		return call.result, call.err
	case <-timer.C:
		return mcp.Result{Text: fmt.Sprintf("%s is still running as job %s. Call %s with {\"job\":%q} for its result.", call.name, id, w.wait, id)}, nil
	case <-ctx.Done():
		return mcp.Result{}, ctx.Err()
	}
}

// Close waits for the calls in the background, which end with the context
// WithWaiting was given; cancel that first.
func (w *WaitingTools) Close() { w.calls.Wait() }
