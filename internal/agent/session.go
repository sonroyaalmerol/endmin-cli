package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

type State int

const (
	StateIdle State = iota + 1
	StateRunning
	StateCancelling
	StateClosed
	StateFailed
)

func (s State) String() string {
	switch s {
	case StateIdle:
		return "idle"
	case StateRunning:
		return "running"
	case StateCancelling:
		return "cancelling"
	case StateClosed:
		return "closed"
	case StateFailed:
		return "failed"
	default:
		return "unknown"
	}
}

type SessionOptions struct {
	Cwd            string
	ResumeID       string
	AddDirs        []string
	McpServers     []acp.McpServer
	SystemPrompt   prompt.Text
	Mode           string
	Model          string
	Effort         string
	CacheRetention string
}

type Session struct {
	rt      *Runtime
	id      string
	cwd     string
	addDirs []string
	// files is what the agent saw of them through this program.
	files *edit.Ledger

	mu           sync.Mutex
	state        State
	models       *acp.SessionModels
	modes        *acp.SessionModes
	configs      []acp.ConfigOption
	mode         string
	model        string
	effort       string
	lastStop     acp.StopReason
	errorMessage string
	failErr      error
	assistant    strings.Builder
	notice       string
	turnDone     chan struct{}
	dead         chan struct{}
	deadOnce     sync.Once

	// compaction counts the history compactions the agent reported over ACP.
	// It lives here, not in the subprocess, so a host can ask any Session.
	compaction atomic.Uint64

	// cacheSeen is set once a turn reported prompt-cache reads or writes.
	cacheSeen bool
}

type promptResult struct {
	result acp.PromptResult
	err    error
}

func (r *Runtime) NewSession(ctx context.Context, opts SessionOptions) (*Session, error) {
	// Reject an unsupported resume before filtering a system prompt that
	// would be discarded and filtered again for the replacement session.
	if opts.ResumeID != "" && !r.Info().AgentCapabilities.CanResume() {
		return nil, ErrResumeUnsupported
	}
	cwd, err := fspath.Cwd(opts.Cwd)
	if err != nil {
		return nil, err
	}
	params := acp.NewSessionParams{
		Cwd:                   cwd,
		AdditionalDirectories: opts.AddDirs,
		McpServers:            opts.McpServers,
	}
	if system := r.modelGate().ToModel(ctx, modelio.Input{Source: "the system prompt", Text: opts.SystemPrompt.String(), Urgent: true}); system != "" {
		params.Meta = &acp.SessionMeta{Antigravity: &acp.AntigravityMeta{SystemPrompt: &acp.SystemPromptMeta{Append: system}}}
	}
	if opts.CacheRetention != "" {
		if params.Meta == nil {
			params.Meta = &acp.SessionMeta{}
		}
		params.Meta.CacheRetention = opts.CacheRetention
	}
	var result acp.NewSessionResult
	if opts.ResumeID != "" {
		if r.resumed != nil {
			r.resumed(opts.ResumeID)
		}
		resumed, err := r.proc.Agent.ResumeSession(ctx, acp.ResumeSessionParams{
			SessionID:             opts.ResumeID,
			Cwd:                   cwd,
			AdditionalDirectories: opts.AddDirs,
			McpServers:            opts.McpServers,
			Meta:                  params.Meta,
		})
		if err != nil {
			return nil, err
		}
		result = acp.NewSessionResult{
			SessionID:     opts.ResumeID,
			Models:        resumed.Models,
			Modes:         resumed.Modes,
			ConfigOptions: resumed.ConfigOptions,
		}
	} else {
		result, err = r.proc.Agent.NewSession(ctx, params)
		if err != nil {
			return nil, err
		}
	}
	return r.registerSession(ctx, cwd, opts, result)
}

func (r *Runtime) registerSession(ctx context.Context, cwd string, opts SessionOptions, result acp.NewSessionResult) (*Session, error) {
	session := &Session{
		rt:      r,
		id:      result.SessionID,
		cwd:     cwd,
		addDirs: append([]string(nil), opts.AddDirs...),
		state:   StateIdle,
		models:  result.Models,
		modes:   result.Modes,
		configs: result.ConfigOptions,
		mode:    currentMode(result.Modes),
		model:   currentModel(result.Models),
		dead:    make(chan struct{}),
		files:   edit.New(glossary.Names{Root: cwd}),
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, ErrClosed
	}
	r.sessions[session.id] = session
	if opts.ResumeID == "" {
		r.blank[session.id] = struct{}{}
	}
	r.mu.Unlock()
	if opts.ResumeID == "" && r.created != nil {
		r.created(session.id)
	}
	if opts.Mode != "" {
		if err := session.SetMode(ctx, opts.Mode); err != nil {
			session.release()
			return nil, err
		}
	}
	if opts.Model != "" {
		if err := session.SetModel(ctx, opts.Model); err != nil {
			session.release()
			return nil, err
		}
	}
	if opts.Effort != "" {
		if err := session.SetEffort(ctx, opts.Effort); err != nil {
			session.release()
			return nil, err
		}
	}
	return session, nil
}

func currentMode(modes *acp.SessionModes) string {
	if modes == nil {
		return ""
	}
	return modes.CurrentModeID
}

func currentModel(models *acp.SessionModels) string {
	if models == nil {
		return ""
	}
	return models.CurrentModelID
}

func (s *Session) ID() string {
	return s.id
}

func (s *Session) Cwd() string {
	return s.cwd
}

func (s *Session) AddDirs() []string {
	return append([]string(nil), s.addDirs...)
}

func (s *Session) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (s *Session) Mode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mode
}

func (s *Session) Model() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.model
}

func (s *Session) Effort() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.effort
}

func (s *Session) Models() *acp.SessionModels {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.models == nil {
		return nil
	}
	models := *s.models
	models.AvailableModels = append([]acp.SessionModel(nil), s.models.AvailableModels...)
	return &models
}

func (s *Session) Modes() *acp.SessionModes {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.modes == nil {
		return nil
	}
	modes := *s.modes
	modes.AvailableModes = append([]acp.SessionMode(nil), s.modes.AvailableModes...)
	return &modes
}

func (s *Session) ConfigOptions() []acp.ConfigOption {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]acp.ConfigOption(nil), s.configs...)
}

func (s *Session) LastStopReason() acp.StopReason {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastStop
}

// CompactionGen is the number of history compactions this session's agent has
// performed. A zero value means the backend cannot report compactions (agy and
// ACP backends do not expose their history), so callers treat 0 as unknown and
// fall back to prompt, kickoff and tool-result reminders.
func (s *Session) CompactionGen() uint64 {
	return s.compaction.Load()
}

func (s *Session) ErrorMessage() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.errorMessage
}

func (s *Session) LastAssistantText() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.assistant.String()
}

func sentOf(blocks []acp.ContentBlock) PromptSent {
	var sent PromptSent
	var texts []string
	for _, block := range blocks {
		switch block.Type {
		case "text":
			texts = append(texts, block.Text)
		case "image":
			sent.Images++
		}
	}
	sent.Text = strings.Join(texts, "\n\n")
	return sent
}

func (s *Session) Prompt(ctx context.Context, blocks []acp.ContentBlock) (acp.StopReason, error) {
	blocks = s.rt.gateBlocks(ctx, "your message", blocks)
	s.mu.Lock()
	switch s.state {
	case StateClosed, StateFailed:
		s.mu.Unlock()
		return "", ErrClosed
	case StateRunning, StateCancelling:
		s.mu.Unlock()
		return "", ErrBusy
	}
	s.state = StateRunning
	done := make(chan struct{})
	s.turnDone = done
	s.assistant.Reset()
	s.notice = ""
	s.errorMessage = ""
	s.lastStop = ""
	mode := s.mode
	model := s.model
	s.mu.Unlock()
	s.rt.used(s.id)
	s.rt.emit(Event{
		Type:      EventTurnStart,
		SessionID: s.id,
		Data:      TurnStart{Cwd: s.cwd, Mode: mode, Model: model},
	})
	s.rt.emit(Event{Type: EventPromptSent, SessionID: s.id, Data: sentOf(blocks)})
	results := make(chan promptResult, 1)
	s.rt.wg.Go(func() {
		var out promptResult
		defer func() {
			close(done)
			results <- out
		}()
		defer base.Recover(func(err error) { out = promptResult{err: err} })
		result, err := s.rt.proc.Agent.Prompt(s.rt.ctx, acp.PromptParams{SessionID: s.id, Prompt: blocks})
		out = promptResult{result: result, err: err}
	})
	var out promptResult
	select {
	case out = <-results:
	case <-ctx.Done():
		if err := s.Cancel(context.WithoutCancel(ctx)); err != nil {
			s.rt.log(ctx, slog.LevelWarn, "cancel after prompt timeout", "session", s.id, "error", err)
		}
		select {
		case out = <-results:
		case <-s.dead:
			out = promptResult{err: s.failure()}
		case <-s.rt.ctx.Done():
			out = promptResult{err: errors.Join(ErrClosed, s.rt.ctx.Err())}
		}
	case <-s.dead:
		out = promptResult{err: s.failure()}
	}
	return s.finish(out)
}

func (s *Session) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == StateClosed {
		return ErrClosed
	}
	if s.failErr != nil {
		return s.failErr
	}
	return ErrCancelTimeout
}

func (s *Session) markDead() {
	s.deadOnce.Do(func() {
		close(s.dead)
	})
}

func (s *Session) finish(out promptResult) (acp.StopReason, error) {
	s.mu.Lock()
	if out.err == nil {
		s.lastStop = out.result.StopReason
		s.errorMessage = s.notice
	}
	failed := s.state == StateFailed
	if s.state != StateClosed && s.state != StateFailed {
		s.state = StateIdle
	}
	stop := s.lastStop
	errorMessage := s.errorMessage
	s.turnDone = nil
	s.mu.Unlock()
	if out.err != nil {
		errorMessage = out.err.Error()
		if !failed {
			s.rt.emit(Event{Type: EventError, SessionID: s.id, Data: ErrorData{Message: errorMessage}})
		}
	} else if state, ok := s.turnCacheState(out.result, time.Now()); ok {
		s.rt.emit(Event{Type: EventCacheState, SessionID: s.id, Data: state})
	}
	s.rt.emit(Event{
		Type:      EventTurnEnd,
		SessionID: s.id,
		Data:      TurnEnd{StopReason: stop, ErrorMessage: errorMessage, Usage: out.result.Usage},
	})
	return stop, out.err
}

func (s *Session) Cancel(ctx context.Context) error {
	s.mu.Lock()
	if s.state != StateRunning && s.state != StateCancelling {
		s.mu.Unlock()
		return nil
	}
	s.state = StateCancelling
	done := s.turnDone
	s.mu.Unlock()
	s.rt.perms.resolveSession(s.id)
	if err := s.rt.proc.Agent.Cancel(s.id); err != nil {
		return err
	}
	if done == nil {
		return nil
	}
	timer := time.NewTimer(s.rt.cancelGrace())
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		cancelErr := s.rt.proc.Agent.Cancel(s.id)
		s.fail(ErrCancelTimeout)
		return errors.Join(ErrCancelTimeout, base.IgnoreClosed(cancelErr))
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Session) SetMode(ctx context.Context, mode string) error {
	if err := s.rt.proc.Agent.SetMode(ctx, s.id, mode); err != nil {
		return err
	}
	s.mu.Lock()
	s.mode = mode
	if s.modes != nil {
		s.modes.CurrentModeID = mode
	}
	s.mu.Unlock()
	return nil
}

func (s *Session) SetModel(ctx context.Context, model string) error {
	s.mu.Lock()
	configs := slices.Clone(s.configs)
	models := s.models
	s.mu.Unlock()
	model, effort := effortVariant(configs, model)
	if modelMethod(configs, models, model) == acp.MethodSessionSetModel {
		if err := s.rt.proc.Agent.SetModel(ctx, s.id, model); err != nil {
			return err
		}
	} else {
		result, err := s.rt.proc.Agent.SetConfigOption(ctx, s.id, "model", model)
		if err != nil {
			if err := s.rt.proc.Agent.SetModel(ctx, s.id, model); err != nil {
				return err
			}
		} else {
			s.setConfigs(result.ConfigOptions)
		}
	}
	s.mu.Lock()
	s.model = model
	if s.models != nil {
		s.models.CurrentModelID = model
	}
	s.mu.Unlock()
	if effort != "" {
		return s.SetEffort(ctx, effort)
	}
	return nil
}

// effortVariant splits a model entry such as gemini-4-neon:high into the base
// model and its effort. An id such as gemini-4-neon-high is split the same
// way when the agent offers them as two settings, as agy does with its model
// and thought_level options; an agent that offers the variant id keeps it.
func effortVariant(configs []acp.ConfigOption, model string) (string, string) {
	if base, effort := spec.SplitEffort(model); effort != "" {
		return base, effort
	}
	base, effort := spec.SplitAgyEffort(model)
	if effort == "" || configOffers(configs, "model", model) || !configOffers(configs, "model", base) || !configOffers(configs, "thought_level", effort) {
		return model, ""
	}
	return base, effort
}

// Runs reports whether the session already runs model, an entry such as
// gemini-4-neon:medium matching the base model at that effort.
func (s *Session) Runs(model string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if model == s.model {
		return true
	}
	base, effort := effortVariant(s.configs, model)
	return base == s.model && effort != "" && effort == s.effort
}

// Offers reports whether the agent can run model: as listed in its model
// config option or its model list, or as an effort variant of a listed base.
// An agent that lists no models offers whatever it is asked for.
func (s *Session) Offers(model string) bool {
	s.mu.Lock()
	configs := slices.Clone(s.configs)
	models := s.models
	s.mu.Unlock()
	listed := false
	for _, config := range configs {
		listed = listed || config.ID == "model" && len(config.Options) > 0
	}
	if models != nil && len(models.AvailableModels) > 0 {
		listed = true
		if slices.ContainsFunc(models.AvailableModels, func(m acp.SessionModel) bool { return m.ModelID == model }) {
			return true
		}
	}
	base, _ := effortVariant(configs, model)
	return !listed || configOffers(configs, "model", base)
}

// configOffers reports whether the agent's config option id offers value.
func configOffers(configs []acp.ConfigOption, id, value string) bool {
	for _, config := range configs {
		if config.ID == id && slices.ContainsFunc(config.Options, func(option acp.ConfigOptionValue) bool { return option.Value == value }) {
			return true
		}
	}
	return false
}

func modelMethod(configs []acp.ConfigOption, models *acp.SessionModels, model string) string {
	for _, config := range configs {
		if config.ID != "model" {
			continue
		}
		for _, option := range config.Options {
			if option.Value == model {
				return acp.MethodSessionSetConfig
			}
		}
	}
	if models != nil {
		for _, available := range models.AvailableModels {
			if available.ModelID == model {
				return acp.MethodSessionSetModel
			}
		}
	}
	return ""
}

func (s *Session) SetConfig(ctx context.Context, id, value string) error {
	result, err := s.rt.proc.Agent.SetConfigOption(ctx, s.id, id, value)
	if err != nil {
		return err
	}
	s.setConfigs(result.ConfigOptions)
	return nil
}

// least is the lowest effort the agent offers; empty when it offers none.
func (s *Session) least() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, effort := range append([]string{"none", "minimal"}, spec.Efforts...) {
		if configOffers(s.configs, "thought_level", effort) {
			return effort
		}
	}
	return ""
}

// efforts are the levels of Efforts the agent offers, lowest first.
func (s *Session) efforts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, effort := range spec.Efforts {
		if configOffers(s.configs, "thought_level", effort) {
			out = append(out, effort)
		}
	}
	return out
}

// SetEffort sets how hard the model thinks; a level the agent does not offer
// becomes the nearest one below it that it does; spec.LeastEffort is the lowest
// level there is, or nothing to set when there are none.
func (s *Session) SetEffort(ctx context.Context, effort string) error {
	if effort == spec.LeastEffort {
		if effort = s.least(); effort == "" {
			return nil
		}
	}
	if offered := s.efforts(); len(offered) > 0 && !slices.Contains(offered, effort) && slices.Contains(spec.Efforts, effort) {
		effort = spec.EffortFor(offered, effort)
	}
	result, err := s.rt.proc.Agent.SetConfigOption(ctx, s.id, "thought_level", effort)
	if err != nil {
		return err
	}
	s.setConfigs(result.ConfigOptions)
	s.mu.Lock()
	s.effort = effort
	s.mu.Unlock()
	return nil
}

func (s *Session) setConfigs(options []acp.ConfigOption) {
	if len(options) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, update := range options {
		found := false
		for i := range s.configs {
			if s.configs[i].ID != update.ID {
				continue
			}
			// An update that only moves the current value keeps the
			// choices already known.
			if len(update.Options) == 0 {
				update.Options = s.configs[i].Options
			}
			s.configs[i] = update
			found = true
		}
		if !found {
			s.configs = append(s.configs, update)
		}
		if update.ID == "model" && update.CurrentValue != "" {
			s.model = update.CurrentValue
		}
		if update.ID == "thought_level" && update.CurrentValue != "" {
			s.effort = update.CurrentValue
		}
		if update.ID == "mode" && update.CurrentValue != "" {
			s.mode = update.CurrentValue
			if s.modes != nil {
				s.modes.CurrentModeID = update.CurrentValue
			}
		}
	}
}

func (s *Session) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.state == StateClosed {
		s.mu.Unlock()
		return nil
	}
	s.state = StateClosed
	s.mu.Unlock()
	s.markDead()
	s.rt.releaseSession(s.id)
	s.rt.perms.resolveSession(s.id)
	return s.rt.proc.Agent.CloseSession(ctx, s.id)
}

func (s *Session) release() {
	s.mu.Lock()
	s.state = StateClosed
	s.mu.Unlock()
	s.markDead()
	s.rt.releaseSession(s.id)
}

func (r *Runtime) used(id string) {
	r.mu.Lock()
	delete(r.blank, id)
	r.mu.Unlock()
}

func (r *Runtime) releaseSession(id string) {
	r.mu.Lock()
	delete(r.sessions, id)
	r.mu.Unlock()
}

func (s *Session) fail(err error) {
	s.mu.Lock()
	if s.state == StateClosed || s.state == StateFailed {
		s.mu.Unlock()
		return
	}
	s.state = StateFailed
	s.errorMessage = err.Error()
	s.failErr = err
	s.mu.Unlock()
	s.markDead()
	s.rt.emit(Event{Type: EventError, SessionID: s.id, Data: ErrorData{Message: err.Error()}})
}

func (s *Session) applyUpdate(update acp.SessionUpdate) {
	switch update.Kind {
	case acp.UpdateAgentMessageChunk:
		chunk, ok := update.AgentMessageChunk()
		if !ok {
			s.emitRaw(update)
			return
		}
		s.mu.Lock()
		if _, writeErr := s.assistant.WriteString(chunk.Content.Text); writeErr != nil {
			s.mu.Unlock()
			s.fail(writeErr)
			return
		}
		s.notice = nextNotice(s.notice, chunk.Content.Text)
		s.mu.Unlock()
		s.rt.emit(Event{Type: EventMessageChunk, SessionID: s.id, Data: TextChunk{Content: chunk.Content}})
	case acp.UpdateAgentThoughtChunk:
		chunk, ok := update.AgentThoughtChunk()
		if !ok {
			s.emitRaw(update)
			return
		}
		s.rt.emit(Event{Type: EventThoughtChunk, SessionID: s.id, Data: TextChunk{Content: chunk.Content}})
	case acp.UpdateToolCall:
		call, ok := update.ToolCallStarted()
		if !ok {
			s.emitRaw(update)
			return
		}
		s.mu.Lock()
		s.notice = ""
		s.mu.Unlock()
		s.rt.emit(Event{Type: EventToolCall, SessionID: s.id, Data: call})
	case acp.UpdateToolCallUpdate:
		call, ok := update.ToolCallChanged()
		if !ok {
			s.emitRaw(update)
			return
		}
		s.rt.emit(Event{Type: EventToolCallUpdate, SessionID: s.id, Data: call})
	case acp.UpdatePlan:
		plan, ok := update.PlanDetail()
		if !ok {
			s.emitRaw(update)
			return
		}
		s.rt.emit(Event{Type: EventPlan, SessionID: s.id, Data: plan})
	case acp.UpdateCurrentMode:
		mode, ok := update.Mode()
		if !ok {
			s.emitRaw(update)
			return
		}
		s.mu.Lock()
		s.mode = mode.CurrentModeID
		if s.modes != nil {
			s.modes.CurrentModeID = mode.CurrentModeID
		}
		s.mu.Unlock()
		s.rt.emit(Event{Type: EventModeUpdate, SessionID: s.id, Data: ModeUpdate{ModeID: mode.CurrentModeID}})
	case acp.UpdateUsage:
		usage, ok := update.Usage()
		if !ok {
			s.emitRaw(update)
			return
		}
		s.rt.emit(Event{Type: EventUsage, SessionID: s.id, Data: usage})
		if state, ok := usageCacheState(usage); ok {
			s.rt.emit(Event{Type: EventCacheState, SessionID: s.id, Data: state})
		}
	case acp.UpdateConfigOption:
		options, ok := update.Config()
		if !ok {
			s.emitRaw(update)
			return
		}
		s.setConfigs(options.ConfigOptions)
		s.emitRaw(update)
	case acp.UpdateCompaction:
		compaction, ok := update.Compaction()
		if !ok {
			s.emitRaw(update)
			return
		}
		// Compaction drops everything the agent decided to drop, which may include
		// an injected memory block. Bumping the counter is what lets the host
		// re-prepend current memory on the next prompt or tool call.
		s.compaction.Store(compaction.Generation)
		s.rt.emit(Event{Type: EventCompaction, SessionID: s.id, Data: compaction})
	default:
		s.emitRaw(update)
	}
}

func (s *Session) emitRaw(update acp.SessionUpdate) {
	raw := update.Raw
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	s.rt.emit(Event{
		Type:      EventSessionUpdate,
		SessionID: s.id,
		Data:      SessionUpdateData{Kind: update.Kind, Update: raw},
	})
}

// legacyNoticeMarkers are what agy's notices said before they began with ⚠.
var legacyNoticeMarkers = []string{
	"resource_exhausted",
	"quota reached",
	"quota exceeded",
	"(429)",
}

// nextNotice keeps the agy notice that ends the turn so far. agy reports a
// failed turn, such as a usage limit, as a chunk of its own holding one line
// wrapped in newlines, and still ends the turn normally. Model text streams in
// pieces, so a chunk of that exact shape is agy's; any text after it means the
// turn went on and the notice did not end it.
func nextNotice(current, chunk string) string {
	if notice, ok := agyNotice(chunk); ok {
		if current == "" {
			return notice
		}
		return current + "\n" + notice
	}
	if strings.TrimSpace(chunk) == "" {
		return current
	}
	return ""
}

func agyNotice(chunk string) (string, bool) {
	if !strings.HasPrefix(chunk, "\n") || !strings.HasSuffix(chunk, "\n") {
		return "", false
	}
	line := strings.TrimSpace(chunk)
	if line == "" || strings.Contains(line, "\n") {
		return "", false
	}
	if strings.HasPrefix(line, "⚠") {
		return line, true
	}
	lower := strings.ToLower(line)
	for _, marker := range legacyNoticeMarkers {
		if strings.Contains(lower, marker) {
			return line, true
		}
	}
	return "", false
}

func (s *Session) String() string {
	return fmt.Sprintf("session %s (%s)", s.id, s.State())
}
