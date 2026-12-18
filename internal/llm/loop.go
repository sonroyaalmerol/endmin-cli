package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/anthropic"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/cloudflare"
	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/seen"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/toolargs"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxTurns is generous on purpose: a worker making progress should
	// finish its job, and history compaction keeps long runs inside the prompt
	// budget. The wrap-up notice and forced submissions bound the tail.
	DefaultMaxTurns = 150
	// maxForcedSubmits is how many times a worker out of turns is asked to
	// submit, each attempt told why the previous one was rejected.
	maxForcedSubmits = 3
	// minWrapUpTurns is the smallest warning a worker gets before its turns
	// run out; longer budgets warn a tenth of the way from the end.
	minWrapUpTurns = 5
	// maxToolTextBytes caps one tool result in the prompt. 32 KiB keeps a full
	// file read useful while leaving room for the rest of the turn.
	maxToolTextBytes = 32 << 10
	// clipHeadShare is the fraction of the cap kept from the start of an
	// oversized tool result; the rest goes to the tail so trailing errors and
	// summaries survive.
	clipHeadShare = 6
	clipHeadParts = 10
	truncatedMark = "\n[output truncated]\n"

	// defaultPromptByteBudget bounds the whole message history of one loop run.
	// 512 KiB is roughly 128k tokens, the window most current models publish.
	defaultPromptByteBudget = 512 << 10
	// compactRecentTurns is how many of the newest turns stay verbatim when the
	// history is compacted.
	compactRecentTurns = 4
	// compactedToolText replaces tool output outside the recent window.
	compactedToolText = "[earlier tool output compacted]"
	// clipIterations bounds the final oversized-message clip so a pathological
	// history cannot spin.
	clipIterations = 64
)

var (
	ErrNoClient         = errors.New("llm: the loop has no client")
	ErrUnknownStage     = errors.New("llm: unknown pipeline stage")
	ErrUnknownTool      = errors.New("llm: the model called an unknown tool")
	ErrNoSubmission     = errors.New("llm: the model returned no submission")
	ErrMaxTurns         = errors.New("llm: the model used every turn without a submission")
	ErrPathEscape       = errors.New("llm: the path escapes the workspace")
	ErrNoWorkspace      = errors.New("llm: the workspace directory does not exist")
	ErrUnknownBuiltin   = errors.New("llm: unknown built-in tool")
	ErrToolNotPermitted = errors.New("tool not permitted in this stage")
)

type Tool struct {
	ToolSpec
	Run func(ctx context.Context, args json.RawMessage) (string, error)
	// RunImages, when set, runs the tool for callers that can show the model
	// images, such as read_file on a picture; Run serves the rest.
	RunImages func(ctx context.Context, args json.RawMessage) (string, []Image, error)
	// Parallel is for a tool that only reads: its calls may overlap.
	Parallel bool
}

// Call runs the tool, with the images it returns when it can return some.
func (t Tool) Call(ctx context.Context, args json.RawMessage) (string, []Image, error) {
	args = toolargs.Fit(args, t.Parameters)
	if t.RunImages != nil {
		return t.RunImages(ctx, args)
	}
	text, err := t.Run(ctx, args)
	return text, nil, err
}

type Gate func(ctx context.Context, call ToolCall) error

func AllowAll(context.Context, ToolCall) error {
	return nil
}

// LoopEvent kinds.
const (
	LoopThinking   = "thinking"
	LoopText       = "text"
	LoopToolStart  = "tool"
	LoopToolResult = "result"
)

// LoopEvent is one step of a worker run: the model's reasoning or text, a
// tool call it made, or that call's result.
type LoopEvent struct {
	Kind   string `json:"kind"`
	ID     string `json:"id,omitempty"`
	Name   string `json:"name,omitempty"`
	Text   string `json:"text,omitempty"`
	Failed bool   `json:"failed,omitempty"`
}

func (l *Loop) emit(event LoopEvent) {
	if l.OnEvent != nil {
		l.emitting.Lock()
		defer l.emitting.Unlock()
		l.OnEvent(event)
	}
}

// emitResponse reports what the model said in a turn, before its tool calls.
func (l *Loop) emitResponse(response ChatResponse) {
	if text := strings.TrimSpace(response.Reasoning); text != "" {
		l.emit(LoopEvent{Kind: LoopThinking, Text: text})
	}
	if text := strings.TrimSpace(response.Content); text != "" {
		l.emit(LoopEvent{Kind: LoopText, Text: text})
	}
}

type Loop struct {
	Client       *Client
	Model        spec.ModelRef
	Stage        spec.StageID
	SystemPrompt string
	Prompt       string
	Workspace    string
	Mount        *Mount
	Tools        []Tool
	Builtins     []string
	Env          []string
	Gate         Gate
	ShellGuard   string
	// ShellApproval decides about commands of high risk; nil refuses them.
	ShellApproval ShellApproval
	// OnEvent receives each step of the run as it happens, for live display.
	OnEvent func(LoopEvent)
	// OnAlive is called while the model answers, between events, so that a
	// slow answer can be told from none. It must be quick.
	OnAlive func()
	// Watch is told of a call that may change files before it runs; what it
	// returns is called after.
	Watch func(ctx context.Context, tool string, args json.RawMessage) (done func())
	// Review may send a valid submission back, with an error the model reads
	// and acts on. It must accept in the end.
	Review    func(spec.StageOutput) error
	MaxTurns  int
	MaxTokens int
	Deadline  time.Duration
	// Effort is how hard a model that comes as an agent process thinks;
	// empty leaves it at its own.
	Effort string
	// CacheRetention selects the prompt cache lifetime for every turn of the
	// run. A zero value keeps the short-lived default.
	CacheRetention string
	// PromptByteBudget bounds the whole message history. Once it is crossed the
	// loop compacts the older turns before the next request, so a long tool
	// heavy stage cannot overflow the model's context window.
	PromptByteBudget int
	// Metrics receives compaction and tool events; nil falls back to the
	// client's recorder and then to a no-op.
	Metrics metrics.Recorder

	emitting sync.Mutex

	// ledger is what this model saw of the files.
	ledger *seen.Ledger
}

// prepare builds the tools of the loop, each behind the gate, and the one that
// submits the report.
func (l *Loop) prepare() (spec.Schema, map[string]Tool, []ToolSpec, error) {
	l.ledger = seen.New(glossary.Names{Root: l.Workspace})
	if l.Client == nil {
		return spec.Schema{}, nil, nil, ErrNoClient
	}
	schema, ok := spec.LookupSchema(l.Stage)
	if !ok {
		return spec.Schema{}, nil, nil, fmt.Errorf("%w: %q", ErrUnknownStage, l.Stage)
	}
	workspace, err := newWorkspace(l.Workspace)
	if err != nil {
		return spec.Schema{}, nil, nil, err
	}
	workspace = workspace.withMount(l.Mount)
	workspace.guard = l.ShellGuard
	workspace.approve = l.ShellApproval
	workspace.env = l.Env
	tools, err := l.assemble(workspace)
	if err != nil {
		return spec.Schema{}, nil, nil, err
	}
	for i, tool := range tools {
		tools[i] = Gated(l.Client.Gate, workspace.root, tool)
	}
	tools = append(tools, submitTool(schema))
	index := make(map[string]Tool, len(tools))
	specs := make([]ToolSpec, 0, len(tools))
	for _, tool := range tools {
		index[tool.Name] = tool
		specs = append(specs, tool.ToolSpec)
	}
	return schema, index, specs, nil
}

func (l *Loop) metrics() metrics.Recorder {
	if l.Metrics != nil {
		return l.Metrics
	}
	if l.Client != nil && l.Client.Metrics != nil {
		return l.Client.Metrics
	}
	return metrics.Nop()
}

func (l *Loop) Run(ctx context.Context) (spec.StageOutput, error) {
	if ctx == nil {
		return spec.StageOutput{}, ErrNilContext
	}
	ctx = metrics.WithScope(ctx, metrics.CallScope{Stage: string(l.Stage), Operation: "worker_loop"})
	if err := ctx.Err(); err != nil {
		return spec.StageOutput{}, err
	}
	if l.Client == nil {
		return spec.StageOutput{}, ErrNoClient
	}
	if strings.TrimSpace(l.Model.Provider) == "" || strings.TrimSpace(l.Model.ID) == "" {
		return spec.StageOutput{}, fmt.Errorf("%w: the model reference is incomplete", ErrInvalidRequest)
	}
	if l.Deadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, l.Deadline)
		defer cancel()
	}
	schema, index, specs, err := l.prepare()
	if err != nil {
		return spec.StageOutput{}, err
	}
	maxTurns := l.MaxTurns
	if maxTurns <= 0 {
		maxTurns = DefaultMaxTurns
	}
	messages := make([]Message, 0, 8)
	if strings.TrimSpace(l.SystemPrompt) != "" {
		messages = append(messages, Message{Role: "system", Content: l.SystemPrompt})
	}
	messages = append(messages, Message{Role: "user", Content: l.Client.Gate.ToModel(ctx, modelio.Input{Source: fmt.Sprintf("the task for the %s worker", l.Stage), Text: l.Prompt})})
	// One cache key per run and provider: every turn of the run repeats the
	// same prefix, so the provider can serve it from its prompt cache. The key
	// ignores compaction on purpose. Providers match a prefix byte for byte, so
	// an entry for the old prompt can never answer the compacted one, and the
	// key only routes the request to the machine holding the run's entries,
	// including the system prompt and task that compaction never touches.
	runID := runCacheKey()
	budget := l.PromptByteBudget
	if budget <= 0 {
		budget = defaultPromptByteBudget
	}
	ids := &toolCallIDs{}
	repairs := 0
	cacheKey := func() string {
		return fmt.Sprintf("%s:%s", runID, l.Model.Provider)
	}
	wrapUpAt := maxTurns - max(minWrapUpTurns, maxTurns/10)
	// A worker out of time has its findings asked for before the deadline
	// cuts it off, so its work is not lost.
	var timeNoticeAt, submitAt time.Time
	if l.Deadline > 0 {
		started := time.Now()
		timeNoticeAt = started.Add(l.Deadline * 3 / 4)
		submitAt = started.Add(l.Deadline * 9 / 10)
	}
	for turn := 0; turn < maxTurns; turn++ {
		if turn == wrapUpAt && turn > 0 {
			messages = append(messages, wrapUpNotice(maxTurns-turn))
		}
		if !submitAt.IsZero() && time.Now().After(submitAt) {
			break
		}
		if !timeNoticeAt.IsZero() && time.Now().After(timeNoticeAt) {
			messages = append(messages, timeUpNotice())
			timeNoticeAt = time.Time{}
		}
		messages = l.compact(ctx, messages, budget)
		response, err := l.call(ctx, messages, specs, nil, cacheKey())
		if err != nil {
			return spec.StageOutput{}, err
		}
		ids.normalize(response.ToolCalls)
		l.emitResponse(response)
		messages = append(messages, assistantMessage(response))
		if len(response.ToolCalls) == 0 {
			messages = append(messages, submitNudge())
			forced, err := l.call(ctx, messages, specs, forcedSubmitChoice(), cacheKey())
			if err != nil {
				return spec.StageOutput{}, err
			}
			if len(forced.ToolCalls) == 0 {
				return spec.StageOutput{}, ErrNoSubmission
			}
			ids.normalize(forced.ToolCalls)
			response = forced
			messages = append(messages, assistantMessage(response))
		}
		calls := response.ToolCalls
		from := len(messages)
		messages = slices.Grow(messages, len(calls))[:from+len(calls)]
		results := messages[from:]
		var (
			output spec.StageOutput
			done   bool
			failed error
		)
		RunCalls(len(calls), func(i int) bool { return index[calls[i].Name].Parallel }, func(i int) bool {
			result := Message{Role: "tool", ToolCallID: calls[i].ID}
			// Only a submission, which runs alone, ends the run.
			report, accepted, text, images, err := l.runCall(ctx, index, schema, calls[i], &repairs)
			if accepted || err != nil {
				output, done, failed = report, accepted, err
				return false
			}
			result.Content, result.Images = text, images
			results[i] = result
			return true
		})
		if failed != nil {
			return spec.StageOutput{}, failed
		}
		if done {
			return output, nil
		}
	}
	// Out of turns: ask for the submission, feeding each rejection back so a
	// worker with useful findings is not discarded over one malformed answer.
	for attempt := 0; attempt < maxForcedSubmits; attempt++ {
		messages = l.compact(ctx, messages, budget)
		messages = append(messages, submitNudge())
		forced, err := l.call(ctx, messages, specs, forcedSubmitChoice(), cacheKey())
		if err != nil {
			return spec.StageOutput{}, err
		}
		ids.normalize(forced.ToolCalls)
		messages = append(messages, assistantMessage(forced))
		for _, call := range forced.ToolCalls {
			text := toolText(fmt.Errorf("%w: only %s is permitted here", ErrToolNotPermitted, SubmitToolName))
			if call.Name == SubmitToolName {
				output, done, reply, _, err := l.runCall(ctx, index, schema, call, &repairs)
				if err != nil {
					return spec.StageOutput{}, err
				}
				if done {
					return output, nil
				}
				text = reply
			}
			messages = append(messages, Message{Role: "tool", ToolCallID: call.ID, Content: text})
		}
	}
	return spec.StageOutput{}, ErrMaxTurns
}

// wrapUpNotice tells a worker its turns are nearly spent, so it submits what
// it has instead of being cut off mid-investigation.
func wrapUpNotice(left int) Message {
	return Message{
		Role:    "user",
		Content: fmt.Sprintf("Turn budget: %d turns left. Stop exploring, finish the step in hand, and call %s with what you have; note anything left unverified.", left, SubmitToolName),
	}
}

func timeUpNotice() Message {
	return Message{
		Role:    "user",
		Content: fmt.Sprintf("Time budget: most of your time is spent. Stop exploring and call %s with what you have now; note anything left unverified.", SubmitToolName),
	}
}

// forcedSubmitChoice is the tool_choice that forces the submission tool.
func forcedSubmitChoice() *ToolChoice {
	return &ToolChoice{Type: "function", Name: SubmitToolName}
}

func submitNudge() Message {
	return Message{
		Role:    "user",
		Content: fmt.Sprintf("You must now call the %s tool with your final answer. Do not reply in prose.", SubmitToolName),
	}
}

func (l *Loop) assemble(workspace workspace) ([]Tool, error) {
	tools := slices.Clone(l.Tools)
	if l.Builtins == nil {
		return append(tools, builtinTools(workspace)...), nil
	}
	available := builtinTools(workspace)
	index := make(map[string]Tool, len(available))
	for _, tool := range available {
		index[tool.Name] = tool
	}
	for _, name := range l.Builtins {
		tool, ok := index[name]
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrUnknownBuiltin, name)
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

func (l *Loop) call(ctx context.Context, messages []Message, specs []ToolSpec, choice *ToolChoice, cacheKey string) (ChatResponse, error) {
	if choice == nil {
		choice = &ToolChoice{Type: "auto"}
	}
	return l.Client.Stream(ctx, ChatRequest{
		Alive:          l.OnAlive,
		Provider:       l.Model.Provider,
		Model:          l.Model.ID,
		Messages:       messages,
		Tools:          specs,
		ToolChoice:     choice,
		MaxTokens:      l.MaxTokens,
		CacheKey:       cacheKey,
		CacheRetention: l.cacheRetention(),
	}, nil)
}

// cacheRetention resolves the configured retention, defaulting to the
// short-lived cache the loop has always asked for.
func (l *Loop) cacheRetention() string {
	if strings.TrimSpace(l.CacheRetention) == "" {
		return "short"
	}
	return l.CacheRetention
}

// runCacheKey returns the cache key that ties every turn of one loop run
// together. A fallback keeps a run working when the system entropy source
// fails rather than dropping the cache hint.
func runCacheKey() string {
	key, err := base.RandomHex(16)
	if err != nil {
		return fmt.Sprintf("run-%d", time.Now().UnixNano())
	}
	return key
}

func (l *Loop) runCall(ctx context.Context, index map[string]Tool, schema spec.Schema, call ToolCall, repairs *int) (spec.StageOutput, bool, string, []Image, error) {
	ctx = seen.With(ctx, l.ledger)
	started := time.Now()
	record := func(status, text string) {
		l.metrics().RecordToolCall(ctx, metrics.ToolRecord{Name: call.Name, Status: status, Duration: time.Since(started), ResultBytes: int64(len(text))})
	}
	if call.Name == SubmitToolName {
		output, done, text, err := l.submit(schema, call, repairs)
		status := "ok"
		if err != nil {
			status = "error"
		}
		record(status, text)
		return output, done, text, nil, err
	}
	tool, ok := index[call.Name]
	if !ok {
		text := toolText(fmt.Errorf("%w: %s", ErrUnknownTool, call.Name))
		record("error", text)
		return spec.StageOutput{}, false, text, nil, nil
	}
	l.emit(LoopEvent{Kind: LoopToolStart, ID: call.ID, Name: call.Name, Text: call.Arguments})
	text, images, err := l.execTool(ctx, tool, call)
	status := "ok"
	if err != nil {
		status = "error"
		var denied *toolDeniedError
		if errors.As(err, &denied) {
			status = "denied"
		}
		text = toolText(err)
	} else {
		text = ClipToolText(text)
	}
	l.emit(LoopEvent{Kind: LoopToolResult, ID: call.ID, Name: call.Name, Text: text, Failed: err != nil})
	record(status, text)
	return spec.StageOutput{}, false, text, images, nil
}

// toolDeniedError marks a tool call refused by the shell guard or the gate, so
// the metrics keep policy refusals apart from tool failures.
type toolDeniedError struct{ err error }

func (e *toolDeniedError) Error() string { return e.err.Error() }
func (e *toolDeniedError) Unwrap() error { return e.err }

// execTool runs one call past the shell guard and the gate; every refusal
// comes back as an error the model reads as the tool's result.
func (l *Loop) execTool(ctx context.Context, tool Tool, call ToolCall) (string, []Image, error) {
	if call.Name == BashToolName {
		var parsed bashArgs
		if err := DecodeArgs(json.RawMessage(call.Arguments), &parsed); err == nil && strings.TrimSpace(parsed.Command) != "" {
			if notices, deny := ShellGuardCheck(l.ShellGuard, parsed.Command); deny {
				return "", nil, &toolDeniedError{err: errors.New(strings.Join(notices, "\n"))}
			}
		}
	}
	if gatedTool(call.Name) {
		if l.Gate == nil {
			return "", nil, &toolDeniedError{err: ErrToolNotPermitted}
		}
		if err := l.Gate(ctx, call); err != nil {
			return "", nil, &toolDeniedError{err: err}
		}
		if l.Watch != nil {
			defer l.Watch(ctx, call.Name, json.RawMessage(call.Arguments))()
		}
	}
	return tool.Call(ctx, json.RawMessage(call.Arguments))
}

func (l *Loop) submit(schema spec.Schema, call ToolCall, repairs *int) (spec.StageOutput, bool, string, error) {
	submission, err := decodeSubmission(json.RawMessage(call.Arguments))
	if err == nil {
		output := spec.StageOutput{
			Stage:    l.Stage,
			Outcome:  spec.Outcome(strings.TrimSpace(submission.Outcome)),
			Markdown: submission.Markdown,
		}
		if violations := schema.Validate(output); len(violations) > 0 {
			err = &ViolationError{Violations: violations}
		} else {
			if l.Review != nil {
				if err := l.Review(output); err != nil {
					return spec.StageOutput{}, false, toolText(err), nil
				}
			}
			return output, true, "", nil
		}
	}
	if *repairs >= submitRepairs {
		return spec.StageOutput{}, false, "", fmt.Errorf("%w: %w", spec.ErrInvalidOutput, err)
	}
	*repairs++
	return spec.StageOutput{}, false, toolText(err) + " " + submitRepairHint(schema), nil
}

func assistantMessage(response ChatResponse) Message {
	return Message{
		Role:      "assistant",
		Content:   response.Content,
		ToolCalls: slices.Clone(response.ToolCalls),
		Reasoning: response.Reasoning,
	}
}

// toolCallIDs mints loop-scoped tool-call ids. A provider may omit an id or
// repeat one across turns; either way the tool_call_id pairs of the next
// request would collide, so a missing or already-used id is replaced with a
// fresh monotonic one.
type toolCallIDs struct {
	seq  uint64
	used map[string]bool
}

// normalize gives every call a unique id, keeping the provider's own id when it
// is present and unused so the transcript stays as close to the wire form as
// possible.
func (ids *toolCallIDs) normalize(calls []ToolCall) {
	for i := range calls {
		id := strings.TrimSpace(calls[i].ID)
		if id != "" && !ids.used[id] {
			ids.mark(id)
			continue
		}
		calls[i].ID = ids.mint()
	}
}

func (ids *toolCallIDs) mark(id string) {
	if ids.used == nil {
		ids.used = make(map[string]bool, 8)
	}
	ids.used[id] = true
}

// mint returns the next unused id in the loop's own namespace.
func (ids *toolCallIDs) mint() string {
	for {
		ids.seq++
		id := fmt.Sprintf("call_%d", ids.seq)
		if ids.used == nil || !ids.used[id] {
			ids.mark(id)
			return id
		}
	}
}

// compact compacts the history and records the tokens it saved when the
// history actually changed.
func (l *Loop) compact(ctx context.Context, messages []Message, budget int) []Message {
	beforeBytes := messageBytes(messages)
	compacted := compactHistory(messages, budget)
	afterBytes := messageBytes(compacted)
	if len(compacted) == len(messages) && afterBytes == beforeBytes {
		return compacted
	}
	beforeTokens, afterTokens := int64(beforeBytes)/4, int64(afterBytes)/4
	l.metrics().RecordCompaction(ctx, metrics.CompactionRecord{
		Trigger:        "loop_budget",
		TokensBefore:   beforeTokens,
		TokensAfter:    afterTokens,
		TokensSaved:    max(beforeTokens-afterTokens, 0),
		MessagesBefore: len(messages),
		MessagesAfter:  len(compacted),
	})
	return compacted
}

// compactHistory keeps the prompt of a long run under budget. It first replaces
// the tool output of the older turns with a placeholder, which leaves every role
// and every tool_call_id pair intact, and then drops the oldest complete turn
// groups when the prompt is still too large. The system prompt, the initial task
// and the newest turns are always retained. A single turn still over budget
// after both passes has its largest message clipped.
func compactHistory(messages []Message, budget int) []Message {
	if budget <= 0 || len(messages) == 0 || messageBytes(messages) <= budget {
		return messages
	}
	out, _ := clipOldToolOutput(messages, compactRecentTurns)
	if messageBytes(out) > budget {
		if trimmed, dropped := dropOldTurns(out, budget); dropped {
			out = trimmed
		}
	}
	return clipOversizedMessages(out, budget)
}

// clipOldToolOutput replaces the content of every tool message that predates the
// newest turns with a short placeholder, so the conversation keeps its shape
// while the bulk of the older output leaves the prompt.
func clipOldToolOutput(messages []Message, recentTurns int) ([]Message, bool) {
	start := recentTurnStart(messages, recentTurns)
	if start <= 0 {
		return messages, false
	}
	out := slices.Clone(messages)
	changed := false
	for i := 0; i < start; i++ {
		if out[i].Role != "tool" || out[i].Content == compactedToolText {
			continue
		}
		out[i].Content = compactedToolText
		changed = true
	}
	return out, changed
}

// recentTurnStart returns the index of the assistant message that opens the
// newest recentTurns turns, or 0 when the history holds fewer turns than that.
func recentTurnStart(messages []Message, recentTurns int) int {
	if recentTurns <= 0 {
		return len(messages)
	}
	turns := 0
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role != "assistant" {
			continue
		}
		turns++
		if turns >= recentTurns {
			return i
		}
	}
	return 0
}

// dropOldTurns removes the oldest complete turn groups until the prompt fits the
// budget. The leading system prompt and initial task are pinned, and an
// assistant message that requests tools is only dropped together with the tool
// results that answer it, so no tool_call_id is left orphaned.
func dropOldTurns(messages []Message, budget int) ([]Message, bool) {
	head := leadingPrompt(messages)
	if head >= len(messages) {
		return messages, false
	}
	groups := turnGroups(messages[head:])
	remaining := messageBytes(messages)
	dropped := 0
	// The last group is retained: a turn that is alone over budget is clipped
	// afterwards rather than dropped, so the model still sees what it just asked
	// and answered.
	for g := 0; g < len(groups)-1 && remaining > budget; g++ {
		remaining -= messageBytes(messages[head+dropped : head+dropped+groups[g]])
		dropped += groups[g]
	}
	if dropped == 0 {
		return messages, false
	}
	out := make([]Message, 0, len(messages)-dropped)
	out = append(out, messages[:head]...)
	out = append(out, messages[head+dropped:]...)
	return out, true
}

// leadingPrompt counts the messages that compaction never drops: the system
// prompt and the initial task that opened the run.
func leadingPrompt(messages []Message) int {
	head := 0
	if len(messages) > 0 && messages[0].Role == "system" {
		head = 1
	}
	if head < len(messages) && messages[head].Role == "user" {
		head++
	}
	return head
}

// turnGroups returns the length in messages of each turn group. An assistant
// message that requests tools owns the tool results that follow it.
func turnGroups(messages []Message) []int {
	groups := make([]int, 0, len(messages))
	for i := 0; i < len(messages); {
		size := 1
		if len(messages[i].ToolCalls) > 0 {
			for i+size < len(messages) && messages[i+size].Role == "tool" {
				size++
			}
		}
		groups = append(groups, size)
		i += size
	}
	return groups
}

// clipOversizedMessages shrinks the largest message contents when a single turn
// alone exceeds the budget. Without it a run whose last tool result is huge
// would stay over budget forever. The loop is bounded so a pathological history
// cannot spin.
func clipOversizedMessages(messages []Message, budget int) []Message {
	out := messages
	for range clipIterations {
		total := messageBytes(out)
		if total <= budget {
			return out
		}
		index := largestContent(out)
		if index < 0 {
			return out
		}
		excess := total - budget
		if len(out[index].Content) <= excess {
			return out
		}
		next := slices.Clone(out)
		next[index].Content = clipToolText(next[index].Content, len(next[index].Content)-excess)
		out = next
	}
	return out
}

// largestContent returns the index of the message carrying the most content
// bytes, or -1 when no message has content to clip.
func largestContent(messages []Message) int {
	index, size := -1, 0
	for i, message := range messages {
		if len(message.Content) > size {
			index, size = i, len(message.Content)
		}
	}
	return index
}

// messageBytes returns the raw byte footprint of a message list, the unit the
// compaction helpers subtract in.
func messageBytes(messages []Message) int {
	total := 0
	for _, message := range messages {
		total += len(message.Role) + len(message.Content) + len(message.ToolCallID) + len(message.Name)
		for _, call := range message.ToolCalls {
			total += len(call.ID) + len(call.Name) + len(call.Arguments)
		}
	}
	return total
}

func gatedTool(name string) bool {
	return name == WriteToolName || name == EditToolName || name == EditFileToolName || name == BashToolName || name == GoCheckToolName
}

func toolText(err error) string {
	if err == nil {
		return "error: the tool failed"
	}
	return "error: " + err.Error()
}

func ClipToolText(text string) string {
	return clipToolText(text, maxToolTextBytes)
}

// clipToolText truncates text to limit bytes while keeping both ends: the head
// carries the opening context and the tail carries the error or the summary.
// Slice indices are moved onto UTF-8 rune boundaries so a multi-byte rune is
// never split in half.
func clipToolText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	if limit <= 0 {
		return ""
	}
	// The marker counts against the limit, otherwise the clipped output would be
	// longer than the cap it was supposed to enforce.
	budget := limit - len(truncatedMark)
	if budget <= 0 {
		return truncatedMark[:min(len(truncatedMark), limit)]
	}
	head := budget * clipHeadShare / clipHeadParts
	head = runeBoundaryFloor(text, head)
	// tailStart only ever moves forward onto a rune boundary, so the kept tail
	// shrinks and head+marker+tail stays inside the limit.
	tailStart := runeBoundaryCeil(text, len(text)-(budget-head))
	return text[:head] + truncatedMark + text[tailStart:]
}

// runeBoundaryFloor moves index back onto the first byte of a rune.
func runeBoundaryFloor(text string, index int) int {
	if index >= len(text) {
		return len(text)
	}
	for index > 0 && text[index]&0xC0 == 0x80 {
		index--
	}
	return index
}

// runeBoundaryCeil moves index forward onto the first byte of a rune.
func runeBoundaryCeil(text string, index int) int {
	if index <= 0 {
		return 0
	}
	for index < len(text) && text[index]&0xC0 == 0x80 {
		index++
	}
	return index
}

const (
	defaultListingOKTTL   = 10 * time.Minute
	defaultListingErrTTL  = time.Minute
	defaultListingTimeout = 5 * time.Second

	listingWait        = 6 * time.Second
	listingMaxBody     = 1 << 20
	listingModelLimit  = 1000
	listingTimeoutText = "listing timed out"
	listingFailedText  = "request failed"
)

type ProviderListing struct {
	Provider string
	Models   []string
	Err      string
	Fetched  time.Time
}

type listingEntry struct {
	models  []string
	err     string
	fetched time.Time
	expires time.Time
}

type listingCall struct {
	done    chan struct{}
	models  []string
	err     string
	fetched time.Time
}

type ProviderLister struct {
	Now     func() time.Time
	OKTTL   time.Duration
	ErrTTL  time.Duration
	Timeout time.Duration

	mu       sync.Mutex
	cache    map[string]listingEntry
	inflight map[string]*listingCall
}

func NewProviderLister() *ProviderLister {
	return &ProviderLister{
		Now:      time.Now,
		OKTTL:    defaultListingOKTTL,
		ErrTTL:   defaultListingErrTTL,
		Timeout:  defaultListingTimeout,
		cache:    map[string]listingEntry{},
		inflight: map[string]*listingCall{},
	}
}

func (l *ProviderLister) Invalidate() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.cache = map[string]listingEntry{}
	l.mu.Unlock()
}

func (l *ProviderLister) Models(ctx context.Context, doer Doer, cfg spec.ModelConfig, keys KeySource) []ProviderListing {
	if l == nil || ctx == nil {
		return nil
	}
	if doer == nil {
		doer = DefaultDoer()
	}
	if keys == nil {
		keys = KeyResolver{Providers: cfg.Providers}
	}
	providers := listingProviders(cfg)
	if len(providers) == 0 {
		return nil
	}
	type outcome struct {
		provider string
		listing  ProviderListing
	}
	var mu sync.Mutex
	outcomes := make([]outcome, 0, len(providers))
	var wg sync.WaitGroup
	for _, provider := range providers {
		wg.Go(func() {
			listing := l.list(ctx, doer, cfg, keys, provider)
			mu.Lock()
			outcomes = append(outcomes, outcome{provider: provider, listing: listing})
			mu.Unlock()
		})
	}
	done := make(chan struct{})
	var waiter sync.WaitGroup
	waiter.Go(func() {
		wg.Wait()
		close(done)
	})
	timer := time.NewTimer(listingWait)
	defer timer.Stop()
	timedOut := false
	select {
	case <-done:
	case <-timer.C:
		timedOut = true
	}
	mu.Lock()
	seen := make(map[string]bool, len(outcomes))
	listings := make([]ProviderListing, 0, len(providers))
	for _, item := range outcomes {
		seen[item.provider] = true
		if item.listing.Provider != "" {
			listings = append(listings, item.listing)
		}
	}
	mu.Unlock()
	if timedOut {
		for _, provider := range providers {
			if seen[provider] {
				continue
			}
			listings = append(listings, ProviderListing{Provider: provider, Err: listingTimeoutText})
		}
	}
	waiter.Wait()
	slices.SortFunc(listings, func(a, b ProviderListing) int {
		return strings.Compare(a.Provider, b.Provider)
	})
	return listings
}

func listingProviders(cfg spec.ModelConfig) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(cfg.Providers)+8)
	for name := range spec.BuiltinProviders() {
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	for name := range cfg.Providers {
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func (l *ProviderLister) list(ctx context.Context, doer Doer, cfg spec.ModelConfig, keys KeySource, provider string) ProviderListing {
	provider = strings.TrimSpace(provider)
	if provider == "" || cfg.Excluded(provider) {
		return ProviderListing{}
	}
	providerConfig, ok := spec.LookupProvider(cfg.Providers, provider)
	base := strings.TrimSpace(providerConfig.BaseURL)
	if !ok || base == "" {
		return ProviderListing{}
	}
	key, err := keys.APIKey(ctx, provider)
	key = strings.TrimSpace(key)
	if err != nil || key == "" {
		return ProviderListing{}
	}
	cacheKey := listingCacheKey(provider, base, key)
	now := l.Now()
	l.mu.Lock()
	if entry, ok := l.cache[cacheKey]; ok && now.Before(entry.expires) {
		l.mu.Unlock()
		return ProviderListing{Provider: provider, Models: slices.Clone(entry.models), Err: entry.err, Fetched: entry.fetched}
	}
	if call, ok := l.inflight[cacheKey]; ok {
		l.mu.Unlock()
		select {
		case <-call.done:
		case <-ctx.Done():
		}
		l.mu.Lock()
		entry, ok := l.cache[cacheKey]
		l.mu.Unlock()
		if ok {
			return ProviderListing{Provider: provider, Models: slices.Clone(entry.models), Err: entry.err, Fetched: entry.fetched}
		}
		return ProviderListing{Provider: provider}
	}
	call := &listingCall{done: make(chan struct{})}
	l.inflight[cacheKey] = call
	l.mu.Unlock()
	auth := func(h http.Header) { h.Set("Authorization", "Bearer "+key) }
	if providerConfig.API == spec.DialectAnthropicMessages {
		if anthropic.IsOAuthToken(key) {
			auth = func(h http.Header) {
				anthropic.ApplyOAuthHeaders(h, key, anthropic.ClaudeCodeVersion(), false)
			}
		} else {
			auth = func(h http.Header) {
				h.Set("x-api-key", key)
				h.Set("anthropic-version", anthropicVersion)
			}
		}
	}
	models, errText := l.fetch(ctx, doer, base, auth)
	fetched := l.Now()
	entry := listingEntry{models: slices.Clone(models), err: errText, fetched: fetched}
	if errText == "" {
		entry.expires = fetched.Add(l.OKTTL)
	} else {
		entry.expires = fetched.Add(l.ErrTTL)
	}
	l.mu.Lock()
	l.cache[cacheKey] = entry
	call.models, call.err, call.fetched = models, errText, fetched
	delete(l.inflight, cacheKey)
	l.mu.Unlock()
	close(call.done)
	return ProviderListing{Provider: provider, Models: slices.Clone(models), Err: errText, Fetched: fetched}
}

func (l *ProviderLister) fetch(ctx context.Context, doer Doer, base string, key func(http.Header)) ([]string, string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), l.Timeout)
	defer cancel()
	target := strings.TrimRight(base, "/")
	if list, ok := cloudflare.ListURL(target); ok {
		models, status, err := fetchModelList(ctx, doer, list, key)
		switch {
		case err != nil:
			return nil, listingErrorText(err)
		case status < 200 || status > 299:
			return nil, httpStatusText(status)
		}
		return models, ""
	}
	models, status, err := fetchModelList(ctx, doer, target+"/models", key)
	switch {
	case err != nil:
		return nil, listingErrorText(err)
	case status >= 200 && status <= 299 && len(models) > 0:
		return models, ""
	}
	retry := status == http.StatusNotFound || status == http.StatusMethodNotAllowed || (status >= 200 && status <= 299)
	if !retry || !strings.HasSuffix(target, "/v1") {
		if status < 200 || status > 299 {
			return nil, httpStatusText(status)
		}
		return nil, ""
	}
	fallback := strings.TrimSuffix(target, "/v1") + "/api/tags"
	models, status, err = fetchModelList(ctx, doer, fallback, key)
	switch {
	case err != nil:
		return nil, listingErrorText(err)
	case status < 200 || status > 299:
		return nil, httpStatusText(status)
	}
	return models, ""
}

func fetchModelList(ctx context.Context, doer Doer, target string, auth func(http.Header)) (models []string, status int, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, err
	}
	auth(req.Header)
	req.Header.Set("Accept", "application/json")
	resp, err := doer.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer base.JoinErr(&err, resp.Body.Close)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, resp.StatusCode, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, listingMaxBody))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return ParseModelIDs(body, listingModelLimit), resp.StatusCode, nil
}

func listingCacheKey(provider, base, key string) string {
	sum := sha256.Sum256([]byte(key))
	return provider + "|" + base + "|" + hex.EncodeToString(sum[:])[:16]
}

func httpStatusText(status int) string {
	return "HTTP " + strconv.Itoa(status)
}

func listingErrorText(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return listingTimeoutText
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return listingTimeoutText
	}
	return listingFailedText
}

func ParseModelIDs(body []byte, limit int) []string {
	if limit <= 0 {
		limit = listingModelLimit
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		} `json:"models"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return nil
	}
	for _, name := range cloudflare.TextModels(body) {
		payload.Data = append(payload.Data, struct {
			ID string `json:"id"`
		}{name})
	}
	seen := make(map[string]bool, len(payload.Data)+len(payload.Models))
	out := make([]string, 0, len(payload.Data)+len(payload.Models))
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, item := range payload.Data {
		add(item.ID)
	}
	for _, item := range payload.Models {
		if strings.TrimSpace(item.Name) != "" {
			add(item.Name)
			continue
		}
		add(item.Model)
	}
	slices.Sort(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
