package toolloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/gorun"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/program"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	roleUser = "user"
	roleTool = "tool"
	// minWrapUpTurns is the smallest warning a worker gets before its turns
	// run out; longer budgets warn a tenth of the way from the end.
	minWrapUpTurns = 5
	wrapUpDivisor  = 10
	// MaxToolTextBytes is how much of one tool result the prompt shows; the
	// rest is saved for the model to read. 32 KiB keeps a full file read
	// useful while leaving room for the rest of the turn.
	MaxToolTextBytes = 32 << 10
	MaxTurnToolBytes = 64 << 10
	StallNotice      = "Every call in that turn repeated a tool call whose result you already have. Stop repeating work and use what you have now; note anything left unverified."

	// defaultPromptByteBudget bounds the whole message history of one loop run.
	// 512 KiB is roughly 128k tokens, the window most current models publish.
	defaultPromptByteBudget = 512 << 10
	// compactRecentTurns is how many of the newest turns stay verbatim when the
	// history is compacted.
	compactRecentTurns = 4
	// compactedToolText replaces tool output outside the recent window.
	compactedToolText    = "[earlier tool output compacted]"
	compactTargetPercent = 80
	percentWhole         = 100
	// clipIterations bounds the final oversized-message clip so a pathological
	// history cannot spin.
	clipIterations = 64
)

var (
	ErrNoClient         = errors.New("toolloop: the loop has no client")
	ErrUnknownStage     = errors.New("toolloop: unknown pipeline stage")
	ErrUnknownTool      = errors.New("toolloop: the model called an unknown tool")
	ErrNoSubmission     = errors.New("toolloop: the model returned no submission")
	ErrMaxTurns         = errors.New("toolloop: the model stopped without a submission")
	ErrPathEscape       = errors.New("toolloop: the path escapes the workspace")
	ErrNoWorkspace      = errors.New("toolloop: the workspace directory does not exist")
	ErrUnknownBuiltin   = errors.New("toolloop: unknown built-in tool")
	ErrToolNotPermitted = errors.New("tool not permitted in this stage")
)

type Tool struct {
	llm.ToolSpec
	Run func(ctx context.Context, args json.RawMessage) (string, error)
	// RunImages, when set, runs the tool for callers that can show the model
	// images, such as read_file on a picture; Run serves the rest.
	RunImages func(ctx context.Context, args json.RawMessage) (string, []llm.Image, error)
	// Parallel is for a tool that only reads: its calls may overlap.
	Parallel bool
	Deferred bool
	Prompt   prompt.Text
}

// Call runs the tool, with the images it returns when it can return some.
func (t Tool) Call(ctx context.Context, args json.RawMessage) (string, []llm.Image, error) {
	args = edit.Fit(args, t.Parameters)
	if t.RunImages != nil {
		return t.RunImages(ctx, args)
	}
	text, err := t.Run(ctx, args)
	return text, nil, err
}

type Gate func(ctx context.Context, call llm.ToolCall) error

func AllowAll(context.Context, llm.ToolCall) error {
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
func (l *Loop) emitResponse(response llm.ChatResponse) {
	if text := strings.TrimSpace(response.Reasoning); text != "" {
		l.emit(LoopEvent{Kind: LoopThinking, Text: text})
	}
	if text := strings.TrimSpace(response.Content); text != "" {
		l.emit(LoopEvent{Kind: LoopText, Text: text})
	}
}

// unsettledFmt ends the report of a worker that could no longer act on what
// the review of its submission asked.
const unsettledFmt = "\n\nNOT VERIFIED. The worker ran out of its budget before it settled this, so check it before you rely on the work above: %v"

type Loop struct {
	// spent says only a submission is still possible, so asking for more work
	// would lose the report.
	spent        bool
	Client       *llm.Client
	Model        spec.ModelRef
	Stage        spec.StageID
	SystemPrompt prompt.Text
	Prompt       string
	Workspace    string
	AddDirs      []string
	AgentDir     string
	Mount        *Mount
	Tools        []Tool
	Builtins     []string
	Env          []string
	Gate         Gate
	ShellGuard   string
	// ShellApproval decides about commands of high risk; nil refuses them.
	ShellApproval guard.Approval
	// OnEvent receives each step of the run as it happens, for live display.
	OnEvent   func(LoopEvent)
	OnAccount func(provider, from, to, reason string)
	account   string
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
	// run. A zero value inherits the provider's setting.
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
	ledger *edit.Ledger
	// noForcedChoice is set once the model refused a forced tool_choice.
	noForcedChoice atomic.Bool
	background     *Background
	deferred       mcp.DeferredSet
	runSchema      json.RawMessage
}

// prepare builds the tools of the loop, each behind the gate, and the one that
// submits the report.
func (l *Loop) prepare() (spec.Schema, map[string]Tool, []llm.ToolSpec, error) {
	l.ledger = edit.New(glossary.Names{Root: l.Workspace})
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
	WithAddDirs(l.AddDirs)(&workspace)
	if l.AgentDir != "" {
		workspace.agentDir = fspath.ResolveLenient(l.AgentDir)
	}
	workspace.guard = l.ShellGuard
	workspace.approve = l.ShellApproval
	workspace.env = l.Env
	if l.background == nil {
		l.background = NewBackground()
	}
	workspace.background = l.background
	tools, err := l.assemble(workspace)
	if err != nil {
		return spec.Schema{}, nil, nil, err
	}
	for i, tool := range tools {
		tools[i] = Gated(l.Client.Gate, workspace.root, tool)
	}
	tools = l.withLoaders(tools, schema)
	index := make(map[string]Tool, len(tools))
	specs := make([]llm.ToolSpec, 0, len(tools))
	for _, tool := range tools {
		index[tool.Name] = tool
		if !tool.Deferred {
			specs = append(specs, tool.ToolSpec)
		}
	}
	return schema, index, specs, nil
}

func (l *Loop) withLoaders(tools []Tool, schema spec.Schema) []Tool {
	return append(append(tools, l.deferTools(tools)...), submitTool(schema))
}

func (l *Loop) deferTools(tools []Tool) []Tool {
	var deferred []mcp.DeferredTool
	for _, tool := range tools {
		if tool.Deferred {
			deferred = append(deferred, mcp.DeferredTool{Tool: mcp.Tool{Name: tool.Name, Description: tool.Description.String(), InputSchema: tool.Parameters}, Prompt: tool.Prompt})
		}
	}
	set, err := mcp.NewDeferredSet(deferred)
	if err != nil {
		slog.Warn("toolloop: deferred tools", "error", err)
	}
	l.deferred = set
	var loaders []Tool
	for _, offered := range set.Tools() {
		loader := Tool{ToolSpec: llm.ToolSpec{Name: offered.Name, Description: set.Description(offered.Name), Parameters: offered.InputSchema}}
		switch offered.Name {
		case mcp.LoadToolName:
			loader.Parallel = true
			loader.Run = func(_ context.Context, args json.RawMessage) (string, error) {
				_, result := set.Load(args)
				if result.IsError {
					return "", errors.New(result.Text)
				}
				return result.Text, nil
			}
		case mcp.RunToolName:
			l.runSchema = loader.Parameters
			loader.Run = func(_ context.Context, args json.RawMessage) (string, error) {
				_, _, refusal := set.Unwrap(args)
				if refusal == nil {
					return "", ErrToolNotPermitted
				}
				return "", errors.New(refusal.Text)
			}
		}
		loaders = append(loaders, loader)
	}
	return loaders
}

func (l *Loop) unwrap(call llm.ToolCall) llm.ToolCall {
	if call.Name != mcp.RunToolName {
		return call
	}
	name, args, refusal := l.deferred.Unwrap(edit.Fit(json.RawMessage(call.Arguments), l.runSchema))
	if refusal != nil {
		return call
	}
	call.Name, call.Arguments = name, string(args)
	return call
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

func (l *Loop) Run(ctx context.Context) (_ spec.StageOutput, err error) {
	if ctx == nil {
		return spec.StageOutput{}, llm.ErrNilContext
	}
	ctx = metrics.WithScope(ctx, metrics.CallScope{Stage: string(l.Stage), Operation: "worker_loop"})
	if err := ctx.Err(); err != nil {
		return spec.StageOutput{}, err
	}
	if l.Client == nil {
		return spec.StageOutput{}, ErrNoClient
	}
	if strings.TrimSpace(l.Model.Provider) == "" || strings.TrimSpace(l.Model.ID) == "" {
		return spec.StageOutput{}, fmt.Errorf("%w: the model reference is incomplete", llm.ErrInvalidRequest)
	}
	if l.Deadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = base.WithPatience(ctx, l.Deadline)
		defer cancel()
	}
	schema, index, specs, err := l.prepare()
	defer func() { err = errors.Join(err, l.background.Close()) }()
	if err != nil {
		return spec.StageOutput{}, err
	}
	l.spent = false
	l.account = ""
	maxTurns := l.MaxTurns
	messages := make([]llm.Message, 0, 8)
	if system := l.SystemPrompt.String(); system != "" {
		messages = append(messages, llm.Message{Role: "system", Content: system})
	}
	messages = append(messages, llm.Message{Role: roleUser, Content: l.Client.Gate.ToModel(ctx, modelio.Input{Source: fmt.Sprintf("the task for the %s worker", l.Stage), Text: l.Prompt})})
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
	var rejections progress.Trail
	cacheKey := func() string {
		return fmt.Sprintf("%s:%s", runID, l.Model.Provider)
	}
	wrapUpAt := 0
	if maxTurns > 0 {
		wrapUpAt = maxTurns - max(minWrapUpTurns, maxTurns/wrapUpDivisor)
	}
	// A worker out of time has its findings asked for before the deadline
	// cuts it off, so its work is not lost.
	timeNoticed := false
	exhausted := ErrMaxTurns
	stalls := progress.NewStall()
	staleTurns := 0
	for turn := 0; maxTurns <= 0 || turn < maxTurns; turn++ {
		if turn == wrapUpAt && turn > 0 {
			messages = append(messages, wrapUpNotice(maxTurns-turn))
		}
		if l.Deadline > 0 {
			left, _ := base.TimeLeft(ctx)
			if left < l.Deadline/10 {
				exhausted = ErrNoSubmission
				break
			}
			if !timeNoticed && left < l.Deadline/4 {
				messages = append(messages, timeUpNotice())
				timeNoticed = true
			}
		}
		var changed bool
		messages, changed = l.compact(ctx, messages, budget)
		if changed {
			stalls.Clear()
			staleTurns = 0
		}
		response, err := l.call(ctx, messages, specs, nil, cacheKey())
		if err != nil {
			return spec.StageOutput{}, err
		}
		ids.normalize(response.ToolCalls)
		l.emitResponse(response)
		messages = append(messages, assistantMessage(response))
		if len(response.ToolCalls) == 0 {
			messages = append(messages, submitNudge())
			nudged, err := l.call(ctx, messages, specs, nil, cacheKey())
			if err != nil {
				return spec.StageOutput{}, err
			}
			ids.normalize(nudged.ToolCalls)
			messages = append(messages, assistantMessage(nudged))
			if len(nudged.ToolCalls) > 0 {
				l.emitResponse(nudged)
				response = nudged
			} else {
				messages = append(messages, submitNudge())
				forced, err := l.call(ctx, messages, specs, forcedSubmitChoice(), cacheKey())
				if err != nil {
					return spec.StageOutput{}, err
				}
				if len(forced.ToolCalls) == 0 {
					messages = append(messages, assistantMessage(forced))
					exhausted = ErrNoSubmission
					break
				}
				ids.normalize(forced.ToolCalls)
				l.emitResponse(forced)
				response = forced
				messages = append(messages, assistantMessage(response))
			}
		}
		calls := response.ToolCalls
		for i := range calls {
			calls[i] = l.unwrap(calls[i])
		}
		from := len(messages)
		messages = slices.Grow(messages, len(calls))[:from+len(calls)]
		results := messages[from:]
		rawTexts := make([]string, len(calls))
		var (
			output spec.StageOutput
			done   bool
			failed error
		)
		RunCalls(len(calls), func(i int) bool { return index[calls[i].Name].Parallel }, func(i int) bool {
			result := llm.Message{Role: roleTool, ToolCallID: calls[i].ID}
			// Only a submission, which runs alone, ends the run.
			out := l.runCall(ctx, index, schema, calls[i], &rejections)
			if out.accepted || out.err != nil {
				output, done, failed = out.output, out.accepted, out.err
				return false
			}
			rawTexts[i] = out.raw
			result.Content, result.Images = out.text, out.images
			results[i] = result
			return true
		})
		if failed != nil {
			return spec.StageOutput{}, failed
		}
		if done {
			return output, nil
		}
		clipTurnToolResults(results, rawTexts)
		if len(calls) == 0 || IsWaitOnly(calls) {
			continue
		}
		fresh := false
		for i, call := range calls {
			if stalls.Add(call.Name, call.Arguments, results[i].Content) {
				fresh = true
			}
		}
		if fresh {
			staleTurns = 0
			continue
		}
		staleTurns++
		if staleTurns > 1 {
			break
		}
		messages = append(messages, stallNotice())
	}
	// Out of turns: ask for the submission, feeding each rejection back so a
	// worker with useful findings is not discarded over one malformed answer.
	l.spent = true
	final := submitNudge()
	final.Content += " No further work is possible. Report what you completed and what remains unverified. " + submitDescription(schema).String()
	if slices.Contains(schema.Outcomes, spec.OutcomeBlocked) {
		final.Content += " Use blocked if unfinished."
	}
	refusal := fmt.Errorf("%w: only %s is permitted here", ErrToolNotPermitted, SubmitToolName)
	refusalText := toolText(refusal)
	for {
		messages, _ = l.compact(ctx, messages, budget)
		messages = append(messages, final)
		forced, err := l.call(ctx, messages, specs, forcedSubmitChoice(), cacheKey())
		if err != nil {
			return spec.StageOutput{}, err
		}
		l.emitResponse(forced)
		if len(forced.ToolCalls) == 0 && strings.HasPrefix(strings.TrimSpace(forced.Content), "{") && json.Valid([]byte(forced.Content)) {
			forced.ToolCalls = []llm.ToolCall{{Name: SubmitToolName, Arguments: forced.Content}}
			forced.Content = ""
		}
		ids.normalize(forced.ToolCalls)
		messages = append(messages, assistantMessage(forced))
		if len(forced.ToolCalls) == 0 {
			if !rejections.Add(progress.Key("forced", progress.Normalize(ErrNoSubmission.Error()))) {
				return spec.StageOutput{}, exhausted
			}
			continue
		}
		results := make([]string, len(forced.ToolCalls))
		submitted := false
		for i, call := range forced.ToolCalls {
			if call.Name != SubmitToolName {
				continue
			}
			submitted = true
			out := l.runCall(ctx, index, schema, call, &rejections)
			switch {
			case out.err != nil:
				return spec.StageOutput{}, out.err
			case out.accepted && l.Stage == spec.StageImplement && out.output.Outcome == spec.OutcomeBlocked:
				return out.output, exhausted
			case out.accepted:
				return out.output, nil
			default:
				results[i] = out.text
			}
		}
		refused := false
		for i, call := range forced.ToolCalls {
			if call.Name == SubmitToolName {
				continue
			}
			refused = true
			results[i] = refusalText
		}
		if refused && !rejections.Add(progress.Key("forced", progress.Normalize(refusal.Error()))) && !submitted {
			return spec.StageOutput{}, exhausted
		}
		for i, call := range forced.ToolCalls {
			messages = append(messages, llm.Message{Role: roleTool, ToolCallID: call.ID, Content: results[i]})
		}
	}
}

func IsWaitOnly(calls []llm.ToolCall) bool {
	if len(calls) == 0 {
		return false
	}
	for _, call := range calls {
		if call.Name != WaitUntilToolName && !strings.HasSuffix(call.Name, "wait") {
			return false
		}
	}
	return true
}

func stallNotice() llm.Message {
	return llm.Message{Role: roleUser, Content: StallNotice + fmt.Sprintf(" Call %s with your answer.", SubmitToolName)}
}

// wrapUpNotice tells a worker its turns are nearly spent, so it submits what
// it has instead of being cut off mid-investigation.
func wrapUpNotice(left int) llm.Message {
	return llm.Message{
		Role:    roleUser,
		Content: fmt.Sprintf("Turn budget: %d turns left. Stop exploring, finish the step in hand, and call %s with what you have; note anything left unverified.", left, SubmitToolName),
	}
}

func timeUpNotice() llm.Message {
	return llm.Message{
		Role:    roleUser,
		Content: fmt.Sprintf("Time budget: most of your time is spent. Stop exploring and call %s with what you have now; note anything left unverified.", SubmitToolName),
	}
}

// forcedSubmitChoice is the tool_choice that forces the submission tool.
func forcedSubmitChoice() *llm.ToolChoice {
	return &llm.ToolChoice{Type: "function", Name: SubmitToolName}
}

func submitNudge() llm.Message {
	return llm.Message{
		Role:    roleUser,
		Content: fmt.Sprintf("You must now call the %s tool with your final answer. Do not reply in prose.", SubmitToolName),
	}
}

func (l *Loop) Offered() ([]Tool, error) {
	workspace, err := newWorkspace(l.Workspace)
	if err != nil {
		return nil, err
	}
	workspace.background = NewBackground()
	tools, err := l.assemble(workspace)
	if err != nil {
		return nil, err
	}
	schema, ok := spec.LookupSchema(l.Stage)
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownStage, l.Stage)
	}
	return l.withLoaders(tools, schema), nil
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
	offered := func(name string) bool {
		return slices.Contains(l.Builtins, name) || slices.ContainsFunc(l.Tools, func(tool Tool) bool { return tool.Name == name })
	}
	for _, name := range l.Builtins {
		tool, ok := index[name]
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrUnknownBuiltin, name)
		}
		tools = append(tools, FitDescription(tool, offered))
	}
	return tools, nil
}

func (l *Loop) call(ctx context.Context, messages []llm.Message, specs []llm.ToolSpec, choice *llm.ToolChoice, cacheKey string) (llm.ChatResponse, error) {
	if choice == nil || l.noForcedChoice.Load() {
		choice = &llm.ToolChoice{Type: "auto"}
	}
	request := llm.ChatRequest{
		Alive:          l.OnAlive,
		Provider:       l.Model.Provider,
		Model:          l.Model.ID,
		Messages:       messages,
		Tools:          specs,
		ToolChoice:     choice,
		MaxTokens:      l.MaxTokens,
		CacheKey:       cacheKey,
		CacheRetention: l.cacheRetention(),
	}
	response, err := l.stream(ctx, request)
	if err == nil || choice.Type == "auto" || !rejectsToolChoice(err) {
		return response, err
	}
	// Some models take no forced tool: the nudge before this call still asks
	// for the submission, so ask again with the model free to choose.
	l.noForcedChoice.Store(true)
	request.ToolChoice = &llm.ToolChoice{Type: "auto"}
	return l.stream(ctx, request)
}

func (l *Loop) stream(ctx context.Context, request llm.ChatRequest) (llm.ChatResponse, error) {
	if l.account != "" {
		ctx = llm.WithAccounts(ctx, func(string) string { return l.account })
	}
	var response llm.ChatResponse
	err := failover.WalkAccounts(ctx, failover.AccountWalkOptions{
		Provider: request.Provider,
		Model:    l.Model.Key(),
		Source:   l.Client.Accounts,
		Metrics:  l.metrics(),
		Try: func(attempt context.Context, _ string) error {
			var err error
			response, err = l.Client.Stream(attempt, request, nil)
			return err
		},
		OnSwitch: func(from, to, reason string) {
			l.account = to
			if l.OnAccount != nil {
				l.OnAccount(request.Provider, from, to, reason)
			}
		},
	})
	return response, err
}

// rejectsToolChoice says the provider refused the request for its tool_choice.
func rejectsToolChoice(err error) bool {
	httpErr, ok := errors.AsType[*llm.HTTPError](err)
	return ok && httpErr.Status == http.StatusBadRequest && strings.Contains(httpErr.Body, "tool_choice")
}

// cacheRetention resolves the configured retention, defaulting to the
// short-lived cache the loop has always asked for.
func (l *Loop) cacheRetention() string {
	if strings.TrimSpace(l.CacheRetention) != "" {
		return l.CacheRetention
	}
	if l.Client == nil {
		return spec.CacheRetentionShort
	}
	return (spec.ModelConfig{Providers: l.Client.Providers}).CacheRetentionFor(l.Model.Key())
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

type callOutcome struct {
	output   spec.StageOutput
	accepted bool
	text     string
	raw      string
	images   []llm.Image
	err      error
}

func (l *Loop) runCall(ctx context.Context, index map[string]Tool, schema spec.Schema, call llm.ToolCall, rejections *progress.Trail) callOutcome {
	ctx = edit.With(ctx, l.ledger)
	started := time.Now()
	record := func(status, text string) {
		l.metrics().RecordToolCall(ctx, metrics.ToolRecord{
			Name: call.Name, Status: status, Duration: time.Since(started), ResultBytes: int64(len(text)),
			Provider: l.Model.Provider, Model: l.Model.ID, Skill: SkillOf(call.Name, []byte(call.Arguments)),
		})
	}
	if call.Name == SubmitToolName {
		output, done, text, err := l.submit(schema, call, rejections)
		status := "ok"
		if err != nil || !done {
			status = "error"
		}
		record(status, text)
		return callOutcome{output: output, accepted: done, text: text, raw: text, err: err}
	}
	tool, ok := index[call.Name]
	if !ok {
		text := toolText(fmt.Errorf("%w: %s", ErrUnknownTool, call.Name))
		record("error", text)
		return callOutcome{text: text, raw: text}
	}
	l.emit(LoopEvent{Kind: LoopToolStart, ID: call.ID, Name: call.Name, Text: call.Arguments})
	if call.Name == RunScriptToolName {
		ctx = WithScriptHost(ctx, l.scriptHost(index))
	}
	raw, images, err := l.execTool(ctx, tool, call)
	status := "ok"
	if err != nil {
		status = "error"
		var denied *toolDeniedError
		if errors.As(err, &denied) {
			status = "denied"
		}
		raw = toolText(err)
	}
	text := spill.Clip(raw, MaxToolTextBytes)
	l.emit(LoopEvent{Kind: LoopToolResult, ID: call.ID, Name: call.Name, Text: text, Failed: err != nil})
	record(status, text)
	return callOutcome{text: text, raw: raw, images: images}
}

func (l *Loop) scriptHost(index map[string]Tool) gorun.Dispatcher {
	return func(ctx context.Context, name string, args json.RawMessage) (string, int, error) {
		tool, ok := index[name]
		if !ok {
			return "", 1, fmt.Errorf("%w: %s", ErrUnknownTool, name)
		}
		text, _, err := l.execTool(ctx, tool, llm.ToolCall{Name: name, Arguments: string(args)})
		if err != nil {
			return "", 1, err
		}
		return text, 0, nil
	}
}

func clipTurnToolResults(messages []llm.Message, rawTexts []string) {
	total := 0
	for _, message := range messages {
		total += len(message.Content)
	}
	if total <= MaxTurnToolBytes {
		return
	}
	allowances := make([]int, len(messages))
	for i := range messages {
		allowances[i] = len(messages[i].Content)
	}
	level := largestTurnAllowance(allowances, MaxTurnToolBytes)
	for i := range messages {
		messages[i].Content = spill.Clip(rawTexts[i], min(allowances[i], level))
	}
}

func largestTurnAllowance(allowances []int, budget int) int {
	sorted := slices.Clone(allowances)
	slices.Sort(sorted)
	remaining := budget
	for i, allowance := range sorted {
		share := remaining / (len(sorted) - i)
		if allowance <= share {
			remaining -= allowance
			continue
		}
		return share
	}
	return sorted[len(sorted)-1]
}

// toolDeniedError marks a tool call refused by the shell guard or the gate, so
// the metrics keep policy refusals apart from tool failures.
type toolDeniedError struct{ err error }

func (e *toolDeniedError) Error() string { return e.err.Error() }
func (e *toolDeniedError) Unwrap() error { return e.err }

// execTool runs one call past the shell guard and the gate; every refusal
// comes back as an error the model reads as the tool's result.
func (l *Loop) execTool(ctx context.Context, tool Tool, call llm.ToolCall) (string, []llm.Image, error) {
	call.Arguments = string(edit.Fit(json.RawMessage(call.Arguments), tool.Parameters))
	if call.Name == RunProgramToolName {
		if notices, deny := guard.Check(l.ShellGuard, program.Line([]byte(call.Arguments))); deny {
			return "", nil, &toolDeniedError{err: errors.New(strings.Join(notices, "\n"))}
		}
	}
	if gatedTool(call.Name, json.RawMessage(call.Arguments)) {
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

func (l *Loop) submit(schema spec.Schema, call llm.ToolCall, rejections *progress.Trail) (spec.StageOutput, bool, string, error) {
	submission, err := decodeSubmission(json.RawMessage(call.Arguments))
	if err == nil {
		output := spec.StageOutput{
			Stage:    l.Stage,
			Outcome:  spec.Outcome(strings.TrimSpace(submission.Outcome)),
			Markdown: submission.Markdown,
			Value:    submission.Value,
		}
		violations := append(schema.Validate(output), schema.ValidateValue(output)...)
		if len(violations) > 0 {
			err = &ViolationError{Violations: violations}
		} else {
			if l.Review != nil {
				if err := l.Review(output); err != nil {
					if l.spent {
						output.Markdown += fmt.Sprintf(unsettledFmt, err)
						return output, true, "", nil
					}
					return spec.StageOutput{}, false, toolText(err), nil
				}
			}
			return output, true, "", nil
		}
	}
	if !rejections.Add(progress.Key("submit", progress.Normalize(err.Error()))) {
		return spec.StageOutput{}, false, "", fmt.Errorf("%w: %w", spec.ErrInvalidOutput, err)
	}
	return spec.StageOutput{}, false, toolText(err) + " " + submitRepairHint(schema), nil
}

func assistantMessage(response llm.ChatResponse) llm.Message {
	return llm.Message{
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
func (ids *toolCallIDs) normalize(calls []llm.ToolCall) {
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
func (l *Loop) compact(ctx context.Context, messages []llm.Message, budget int) ([]llm.Message, bool) {
	beforeBytes := messageBytes(messages)
	if budget <= 0 || beforeBytes <= budget {
		return messages, false
	}
	compacted := compactHistory(messages, budget)
	afterBytes := messageBytes(compacted)
	if len(compacted) == len(messages) && afterBytes == beforeBytes {
		return compacted, false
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
	return compacted, true
}

// compactHistory keeps the prompt of a long run under budget. It first replaces
// the tool output of the older turns with a placeholder, which leaves every role
// and every tool_call_id pair intact, and then drops the oldest complete turn
// groups when the prompt is still too large. The system prompt, the initial task
// and the newest turns are always retained. A single turn still over budget
// after both passes has its largest message clipped.
func compactHistory(messages []llm.Message, budget int) []llm.Message {
	if budget <= 0 || len(messages) == 0 || messageBytes(messages) <= budget {
		return messages
	}
	target := compactTarget(budget)
	out := messages
	start := recentTurnStart(messages, compactRecentTurns)
	if messageBytes(messages[start:]) < target {
		out = clipOldToolOutput(messages, start, target)
	}
	if messageBytes(out) > target {
		if trimmed, dropped := dropOldTurns(out, target); dropped {
			out = trimmed
		}
	}
	return clipOversizedMessages(out, target)
}

func compactTarget(budget int) int {
	return budget * compactTargetPercent / percentWhole
}

func clipOldToolOutput(messages []llm.Message, start, target int) []llm.Message {
	remaining := messageBytes(messages)
	var out []llm.Message
	var calls []llm.ToolCall
	for i := 0; i < start && remaining > target; i++ {
		m := &messages[i]
		if m.Role == "assistant" {
			calls = m.ToolCalls
		}
		if m.Role != roleTool {
			continue
		}
		size := len(m.Content) + len(m.Images)*llm.ImagePromptBytes
		if size <= len(compactedToolText) {
			continue
		}
		placeholder := compactedToolText
		for _, call := range calls {
			if call.ID == m.ToolCallID {
				placeholder += " " + base.ClipBytes(CallSource(call.Name, json.RawMessage(call.Arguments)), 160)
				break
			}
		}
		if size <= len(placeholder) {
			continue
		}
		if out == nil {
			out = slices.Clone(messages)
		}
		out[i].Content = placeholder
		out[i].Images = nil
		remaining -= size - len(placeholder)
	}
	if out == nil {
		return messages
	}
	return out
}

// recentTurnStart returns the index of the assistant message that opens the
// newest recentTurns turns, or 0 when the history holds fewer turns than that.
func recentTurnStart(messages []llm.Message, recentTurns int) int {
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
func dropOldTurns(messages []llm.Message, budget int) ([]llm.Message, bool) {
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
	out := make([]llm.Message, 0, len(messages)-dropped)
	out = append(out, messages[:head]...)
	out = append(out, messages[head+dropped:]...)
	return out, true
}

// leadingPrompt counts the messages that compaction never drops: the system
// prompt and the initial task that opened the run.
func leadingPrompt(messages []llm.Message) int {
	head := 0
	if len(messages) > 0 && messages[0].Role == "system" {
		head = 1
	}
	if head < len(messages) && messages[head].Role == roleUser {
		head++
	}
	return head
}

// turnGroups returns the length in messages of each turn group. An assistant
// message that requests tools owns the tool results that follow it.
func turnGroups(messages []llm.Message) []int {
	groups := make([]int, 0, len(messages))
	for i := 0; i < len(messages); {
		size := 1
		if len(messages[i].ToolCalls) > 0 {
			for i+size < len(messages) && messages[i+size].Role == roleTool {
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
func clipOversizedMessages(messages []llm.Message, budget int) []llm.Message {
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
		size := len(out[index].Content)
		if size <= excess {
			excess = size / 2
		}
		clipped := spill.Clip(out[index].Content, size-excess)
		if len(clipped) >= size {
			return out
		}
		if &out[0] == &messages[0] {
			out = slices.Clone(messages)
		}
		out[index].Content = clipped
	}
	return out
}

// largestContent returns the index of the message carrying the most content
// bytes, or -1 when no message has content to clip.
func largestContent(messages []llm.Message) int {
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
func messageBytes(messages []llm.Message) int {
	total := 0
	for _, message := range messages {
		total += len(message.Images)*llm.ImagePromptBytes + len(message.Role) + len(message.Content) + len(message.ToolCallID) + len(message.Name)
		for _, call := range message.ToolCalls {
			total += len(call.ID) + len(call.Name) + len(call.Arguments)
		}
	}
	return total
}

func gatedTool(name string, args json.RawMessage) bool {
	if name == RunScriptToolName {
		var parsed runScriptArgs
		return DecodeArgs(args, &parsed) == nil && parsed.Write
	}
	return name == WriteToolName || name == EditToolName || name == EditFileToolName || name == RunProgramToolName || name == BackgroundToolName || name == ProjectCheckToolName || name == BreakCheckToolName
}

func toolText(err error) string {
	if err == nil {
		return "error: the tool failed"
	}
	return "error: " + err.Error()
}
