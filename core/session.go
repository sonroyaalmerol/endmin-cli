package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/policy"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/toolbridge"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/hindsight"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

type stageData struct {
	Stage    int    `json:"stage"`
	Name     string `json:"name,omitempty"`
	Live     bool   `json:"live"`
	Provider string `json:"provider,omitempty"`
}

func (h *Host) SessionID() string {
	return h.sess.id()
}

func (h *Host) Cwd() string {
	return h.opts.Cwd
}

func (h *Host) AddDirs() []string {
	return h.workDirs()
}

func (h *Host) IsIdle() bool {
	return h.queue.IsIdle()
}

func (h *Host) WaitForIdle(ctx context.Context) error {
	for {
		prompting, idle := h.queue.IdleState()
		if !prompting {
			return nil
		}
		select {
		case <-idle:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// CustomEntries are the data of the session's entries of one type. They are
// shared, not copied, and must not be changed.
func (h *Host) CustomEntries(customType string) []json.RawMessage {
	return h.sess.customEntries(customType)
}

// StageMarker is the session's stage marker; see workflow.MarkerSource.
func (h *Host) StageMarker() (spec.Marker, bool) {
	return h.sess.stageMarker()
}

func (h *Host) LastAssistantStop() string {
	return h.queue.LastStopValue()
}

func (h *Host) AppendEntry(customType string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		h.log.Warn("workflow: append entry", "error", err)
		raw = []byte("null")
	}
	h.sess.appendEntry(spec.Entry{Type: customType, Data: raw})
}

func (h *Host) SendUserMessage(text string, opts spec.SendOpts) {
	h.sendInput(text, opts, false)
}

func (h *Host) DropSteering() {
	h.queue.DropHarnessSteer()
}

func (h *Host) NewSession(ctx context.Context, sessionSpec spec.NewSessionSpec) (bool, error) {
	if ctx == nil {
		return false, ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	entries := slices.Clone(sessionSpec.Entries)
	stage, live := stageOf(entries)
	toolStage := -1
	if live && !h.homeInFront() {
		toolStage = stage
	}
	h.resetMemory()
	h.noteAway()
	carried, offer := h.handoverFor()
	options := agent.SessionOptions{
		Cwd:          h.opts.Cwd,
		AddDirs:      h.sessionDirs(),
		McpServers:   []acp.McpServer{h.bridge.StageServer(toolStage)},
		SystemPrompt: h.withMemory(prompt.Join(h.driver.SystemPrompt(), h.toolInstructions(toolStage), bridgeGuidance.Text(), h.guide.Lead(h.leadRole()), prompt.Content(h.conversationFor()), carried), nil),
		Mode:         ModeDefault,
		Effort:       h.sess.desiredEffort(),
	}
	if live && !h.homeInFront() && stage == workflow.StageExecute {
		options.CacheRetention = spec.CacheRetentionLong
	}
	offsets := make(map[*hostRuntime]int64, len(h.runtimeOrder))
	for _, hr := range h.allRuntimes() {
		if profile := hr.profileOf(); profile != nil {
			offsets[hr] = h.logSize(profile.LogFile)
		}
	}
	list := h.leadList()
	if first := h.sess.takeForceFirst(); first != "" {
		list = leadModel(list, first)
	}
	var session *agent.Session
	var chosen string
	var hr *hostRuntime
	var err error
	switch {
	case len(list) > 0 && sessionSpec.ResumeID == "":
		chosen, session, hr, err = h.startStage(ctx, options, list, stageTitle(stage, live), toolStage)
	default:
		options.ResumeID = sessionSpec.ResumeID
		hr, session, err = h.openSession(ctx, options, h.sess.desiredModel(), toolStage)
	}
	if err != nil {
		return false, err
	}
	if chosen != "" {
		h.configureFallbacks(ctx, session, list, chosen)
	}
	h.sess.setPool(h.leadList())
	profile := hr.profileOf()
	if profile != nil {
		if err := h.checkFallback(ctx, profile, offsets[hr]); err != nil {
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultTimeout)
			closeErr := session.Close(closeCtx)
			cancel()
			if closeErr != nil {
				h.log.Warn("workflow: close session", "error", closeErr)
			}
			return false, err
		}
	}
	if chosen != "" {
		if wire, ok := h.normalizeModel(chosen); ok {
			h.sess.setModel(wire)
		}
	}
	if options.ResumeID != "" {
		// It had its tools before; see missedBridge.
		h.bridgeReached.Store(session.ID())
	}
	previous := h.sess.swap(session, hr)
	h.handedOver(offer)
	if !h.refreshModel() {
		if model := h.announcedModel(session, chosen); model != "" {
			h.emit(EventModelUpdate, session.ID(), map[string]any{"model": model})
		}
	}
	h.setEntries(entries)
	h.resetStanding()
	if previous != nil {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultTimeout)
		if err := previous.Close(closeCtx); err != nil {
			h.log.Warn("workflow: close session", "error", err)
		}
		cancel()
	}
	if sessionSpec.Setup != nil {
		if err := sessionSpec.Setup(session.ID()); err != nil {
			return false, err
		}
	}
	if sessionSpec.Send != nil {
		h.sess.setKickoff(sessionSpec.Send.Text)
		h.SendUserMessage(sessionSpec.Send.Text, sessionSpec.Send.Opts)
	}
	h.emit(EventSessionStart, session.ID(), stageData{Stage: stage, Name: stageLabel(stage, live), Live: live, Provider: runtimeProvider(hr)})
	return false, nil
}

func (h *Host) announcedModel(session *agent.Session, chosen string) string {
	if models := session.Models(); models != nil && models.CurrentModelID != "" {
		return models.CurrentModelID
	}
	if chosen != "" {
		return chosen
	}
	return h.sess.desiredModel()
}

func stageTitle(stage int, live bool) string {
	label := stageLabel(stage, live)
	if label == "" {
		return "Primary"
	}
	return strings.ToUpper(label[:1]) + label[1:]
}

// AGY caches tool schemas by server name. Give each stage its own catalog
// without changing the server seen by other providers during failover.
func (h *Host) sessionAttempt(options agent.SessionOptions, hr *hostRuntime, model, wire string, stage int) agent.SessionOptions {
	options.Model = wire
	if _, effort := splitEntry(wire); effort != "" && h.sess.ownEffort() == "" {
		options.Effort = effort
	}
	if !isAgyRuntime(hr, model) {
		return options
	}
	options.McpServers = slices.Clone(options.McpServers)
	for i := range options.McpServers {
		if options.McpServers[i].Name == BridgeServerURL {
			options.McpServers[i].Name = policy.AgyServerName(stage)
		}
	}
	options.SystemPrompt = prompt.Join(options.SystemPrompt, h.agyNotesFor(hr, model, stage))
	return options
}

func (h *Host) startStage(ctx context.Context, options agent.SessionOptions, list []string, slot string, toolStage int) (string, *agent.Session, *hostRuntime, error) {
	var started *agent.Session
	var runtime *hostRuntime
	chosen, err := failover.Walk(ctx, failover.WalkOptions{
		Slot:     slot,
		List:     list,
		Runnable: h.opts.Runnable,
		Ledger:   h.ledger,
		Try: func(model string) error {
			hr, wire, err := h.runtimeForModel(ctx, model)
			if err != nil {
				return failover.With(failover.StartFailed, err)
			}
			attempt := h.sessionAttempt(options, hr, model, wire, toolStage)
			session, err := hr.newSession(ctx, attempt)
			if err != nil {
				return failover.With(failover.StartFailed, err)
			}
			if err := h.confirmModel(ctx, hr, session, wire); err != nil {
				h.closeSession(ctx, session)
				return err
			}
			started = session
			runtime = hr
			return nil
		},
		OnSkip: func(model, reason string) {
			h.Notify(LevelWarning, fmt.Sprintf("%s: skipped %s — %s", slot, model, reason))
		},
	})
	if err != nil {
		return "", nil, nil, err
	}
	return chosen, started, runtime, nil
}

// openSession opens a session, or resumes one, on the model with the key
// model: the runtime gets the model by its own name, not by endmin's.
func (h *Host) openSession(ctx context.Context, options agent.SessionOptions, model string, toolStage int) (*hostRuntime, *agent.Session, error) {
	hr, wire, err := h.runtimeForModel(ctx, model)
	if err != nil {
		return nil, nil, err
	}
	attempt := h.sessionAttempt(options, hr, model, wire, toolStage)
	session, err := hr.newSession(ctx, attempt)
	return hr, session, err
}

func (h *Host) confirmModel(ctx context.Context, hr *hostRuntime, session *agent.Session, model string) error {
	models := session.Models()
	if base, _ := splitEntry(model); models == nil || models.CurrentModelID == model || models.CurrentModelID == base {
		return nil
	}
	if !session.Offers(model) {
		return failover.With(failover.Rejected, fmt.Errorf("model %q is not offered by the runtime", model))
	}
	if err := session.SetModel(ctx, model); err != nil {
		return failover.With(failover.Rejected, err)
	}
	return nil
}

func (h *Host) closeSession(ctx context.Context, session *agent.Session) {
	if session == nil {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultTimeout)
	defer cancel()
	if err := session.Close(closeCtx); err != nil {
		h.log.Debug("workflow: close session", "error", err)
	}
}

func (h *Host) configureFallbacks(ctx context.Context, session *agent.Session, list []string, chosen string) {
	if !advertisesFallbacks(session) {
		return
	}
	chosenKey, chosenOK := h.runtimeKeyFor(chosen)
	candidates := make([]string, 0, len(list))
	for _, model := range h.usableAfter(list, chosen) {
		if key, ok := h.runtimeKeyFor(model); ok && chosenOK && key == chosenKey {
			candidates = append(candidates, model)
		}
	}
	data, err := json.Marshal(candidates)
	if err != nil {
		h.log.Debug("workflow: encode model fallbacks", "error", err)
		return
	}
	setCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultTimeout)
	defer cancel()
	if err := session.SetConfig(setCtx, ModelConfigFallbacks, string(data)); err != nil {
		h.log.Debug("workflow: set model fallbacks", "error", err)
	}
}

func advertisesFallbacks(session *agent.Session) bool {
	if session == nil {
		return false
	}
	for _, option := range session.ConfigOptions() {
		if option.ID == ModelConfigFallbacks {
			return true
		}
	}
	return false
}

func parseCommand(text string) (string, string, bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return "", "", false
	}
	name, args, _ := strings.Cut(strings.TrimPrefix(trimmed, "/"), " ")
	if !commandNames[name] {
		return "", "", false
	}
	return name, args, true
}

func (h *Host) cancelTurn() {
	if err := h.cancelActive(); err != nil {
		h.emitError(h.SessionID(), err.Error())
	}
}

const (
	defaultFallbackWait = 50 * time.Millisecond
	fallbackPolls       = 10
)

func (h *Host) logSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

func (h *Host) checkFallback(ctx context.Context, profile *agent.AgyProfile, offset int64) error {
	fell, err := h.pollFallback(ctx, profile, offset)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if errors.Is(err, fs.ErrNotExist) {
			h.unverifiedOnce.Do(func() {
				h.emit(EventAgentUnverified, h.SessionID(), AgentFallback{Agent: profile.Name, LogFile: profile.LogFile, Reason: "the agy log is missing; the custom agent is unverified"})
			})
			return nil
		}
		h.log.Debug("workflow: fallback check", "error", err)
		return nil
	}
	if !fell {
		return nil
	}
	h.emit(EventAgentFallback, h.SessionID(), AgentFallback{Agent: profile.Name, LogFile: profile.LogFile, Reason: "agy fell back to the default agent"})
	h.emitError(h.SessionID(), agent.ErrAgyAgentFallback.Error())
	return agent.ErrAgyAgentFallback
}

func (h *Host) pollFallback(ctx context.Context, profile *agent.AgyProfile, offset int64) (bool, error) {
	wait := h.fallbackWait
	if wait <= 0 {
		wait = defaultFallbackWait
	}
	var lastErr error
	for attempt := range fallbackPolls {
		fell, _, err := agent.AgyFallbackSince(profile.LogFile, profile.Name, offset)
		switch {
		case err != nil:
			lastErr = err
		case fell:
			return true, nil
		default:
			lastErr = nil
		}
		if attempt == fallbackPolls-1 {
			break
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return false, ctx.Err()
		}
	}
	return false, lastErr
}

type runDefaults struct {
	model        string
	effort       string
	addDirs      []string
	workflowType string
}

type settingValues struct {
	addDirs []string
}

func resolveRunDefaults(task Task, opt options, values settingValues) runDefaults {
	return runDefaults{
		model:        firstNonEmpty(task.Model, opt.model),
		effort:       firstNonEmpty(task.Effort, opt.effort),
		addDirs:      fspath.NormalizeDirs(opt.addDirs, values.addDirs, task.AddDirs),
		workflowType: resolveWorkflowType(task),
	}
}

// resolveWorkflowType is the workflow a run starts in: the one its caller
// chose or was in front when it stopped, else home.
func resolveWorkflowType(task Task) string {
	if task.WorkflowType != "" {
		return NormalizeType(task.WorkflowType)
	}
	if task.Resume != nil {
		return NormalizeType(task.Resume.WorkflowType)
	}
	return DefaultType
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func (c *Core) settingValues() settingValues {
	if c.opts.settings == nil {
		return settingValues{}
	}
	return settingValues{addDirs: c.settingList("add_dirs")}
}

// cancelGraceNow and permissionTimeoutNow are read whenever a runtime needs
// them: a flag wins, then the setting as it is now; zero is the default.
func (c *Core) cancelGraceNow() time.Duration {
	if c.opts.cancelGrace > 0 || c.opts.settings == nil {
		return c.opts.cancelGrace
	}
	return c.settingDuration("cancel.grace")
}

func (c *Core) permissionTimeoutNow() time.Duration {
	if c.opts.permissionTimeout > 0 || c.opts.settings == nil {
		return c.opts.permissionTimeout
	}
	return c.settingDuration("permission.timeout")
}

// settingDirs are the directories of the add_dirs setting as it is now.
func (c *Core) settingDirs() []string {
	if c.opts.settings == nil {
		return nil
	}
	return c.settingList("add_dirs")
}

// defaultEffort is the default thinking level as the settings hold it now.
func (c *Core) defaultEffort() string {
	if c.opts.settings == nil {
		return ""
	}
	return c.settingString("default.effort")
}

// queueModes are the steering and follow-up modes as the settings hold them now.
func (c *Core) queueModes() (string, string) {
	if c.opts.settings == nil {
		return "", ""
	}
	return c.settingString("queue.steeringMode"), c.settingString("queue.followUpMode")
}

func (c *Core) settingString(key string) string {
	value, err := c.opts.settings.String(key)
	if err != nil {
		c.opts.logger.Warn("core: read setting", "key", key, "error", err)
		return ""
	}
	return value
}

func (c *Core) settingDuration(key string) time.Duration {
	value, err := c.opts.settings.Duration(key)
	if err != nil {
		c.opts.logger.Warn("core: read setting", "key", key, "error", err)
		return 0
	}
	return value
}

// fileSystem says whether a runtime starting now offers the agent file reads
// and writes: when the run was made to, or the fs.advertise setting says so.
func (c *Core) fileSystem() bool {
	if c.opts.fileSystem || c.opts.settings == nil {
		return c.opts.fileSystem
	}
	on, err := c.opts.settings.Bool("fs.advertise")
	if err != nil {
		c.opts.logger.Warn("core: read setting", "key", "fs.advertise", "error", err)
		return false
	}
	return on
}

func (c *Core) settingList(key string) []string {
	value, err := c.opts.settings.List(key)
	if err != nil {
		c.opts.logger.Warn("core: read setting", "key", key, "error", err)
		return nil
	}
	return value
}

func (c *Core) modelConfig() (spec.ModelConfig, error) {
	return c.opts.settings.ModelConfig()
}

func (c *Core) modelConfigLoader() func() (spec.ModelConfig, error) {
	if c.opts.settings == nil {
		return nil
	}
	return c.modelConfig
}

// Only AGY needs signatures for tools it loads on demand.
func (h *Host) agyNotesFor(hr *hostRuntime, model string, stage int) prompt.Text {
	if !isAgyRuntime(hr, model) {
		return prompt.Text{}
	}
	return toolbridge.Signatures(policy.AgyServerName(stage), h.bridge.ForStage(stage).Tools())
}

// isAgyRuntime reports whether a session on model served by hr runs on agy. The
// model itself only names it while the session is still addressed by its key:
// the runtime that answers it knows, by its profile or by its provider.
func isAgyRuntime(hr *hostRuntime, model string) bool {
	if hr != nil && (hr.profileOf() != nil || runtimeProvider(hr) == spec.DriverProvider) {
		return true
	}
	return spec.IsAntigravity(model)
}

func isCommandText(text string) bool {
	_, _, ok := parseCommand(text)
	return ok
}

func (h *Host) completeWithAgent(ctx context.Context, key string, req spec.CompleteRequest) (spec.CompleteResponse, error) {
	var prompt base.TextBuffer
	for i, message := range req.Messages {
		if i > 0 {
			prompt.Add("\n\n")
		}
		if message.Role == "assistant" {
			prompt.Add("You answered before:\n")
		}
		prompt.Add(message.Content)
	}
	if req.ResponseFormat != nil && len(req.ResponseFormat.Schema) > 0 {
		prompt.Add("\n\nThe answer is only one JSON object of this schema, without code fences:\n")
		prompt.Add(string(req.ResponseFormat.Schema))
	}
	text, err := h.askAgent(ctx, key, req.Reasoning, req.SystemPrompt, prompt.String())
	if err != nil {
		return spec.CompleteResponse{}, err
	}
	return completionResponse(llm.ChatResponse{Content: strings.TrimSpace(text), FinishReason: "stop"}), nil
}

func (h *Host) askAgent(ctx context.Context, key, effort string, system prompt.Text, prompt string) (string, error) {
	if spec.IsAntigravity(key) {
		output, err := h.runAgentLoop(ctx, key, &toolloop.Loop{
			Client: h.client(), Stage: spec.StageBrief, SystemPrompt: system,
			Prompt:    prompt + "\n\nHand the answer in as the markdown of the report, with outcome advance, and nothing else in it.",
			Workspace: os.TempDir(), Builtins: []string{}, Effort: effort,
		})
		return output.Markdown, err
	}
	if h.opts.Registry == nil {
		return "", fmt.Errorf("%w: %s", ErrUnsupported, key)
	}
	backend, ref, err := h.opts.Registry.Resolve(key)
	if err != nil {
		return "", err
	}
	if backend.Kind() != agent.KindACP {
		return "", fmt.Errorf("%w: %s", ErrUnsupported, key)
	}
	dir, err := os.MkdirTemp("", "endmin-ask-")
	if err != nil {
		return "", err
	}
	result, err := backend.ExecuteWorker(ctx, agent.WorkerRequest{Model: ref.ID, Prompt: system.String() + "\n\n" + prompt + "\n\nAnswer directly, without using any tool.", Cwd: dir, ReadOnly: true, Effort: effort, Gate: h.toModel})
	return result.Text, errors.Join(err, os.RemoveAll(dir))
}

func (h *Host) agentModel(ref spec.ModelRef) (string, bool) {
	key := ref.Provider + "/" + ref.ID
	if ref.Provider == spec.DriverProvider {
		if strings.Contains(ref.ID, "/") {
			key = ref.ID
		}
	}
	if spec.IsAntigravity(key) {
		return key, true
	}
	name, _, _ := strings.Cut(key, "/")
	provider, known := h.models().Provider(name)
	return key, known && provider.TransportKind() == spec.ProviderKindACP
}

func (h *Host) openHindsight(ctx context.Context) {
	if h.opts.AgentDir == "" {
		return
	}
	e, err := hindsight.Open(h.opts.AgentDir, h.memRepo.ID)
	if err != nil {
		h.log.Warn("workflow: open hindsight rules; learned tool-call rules are unavailable", "error", err)
		return
	}
	ctx = context.WithoutCancel(ctx)
	e.WorkspaceRevision = func() string {
		ctx, cancel := context.WithTimeout(ctx, defaultTimeout)
		defer cancel()
		return codegraph.Revision(ctx, h.Cwd(), h.opts.Env, func(string) bool { return true })
	}
	h.hind = e
}

func (h *Host) hindsightEngine() *hindsight.Engine {
	if h.hind == nil || h.models().HindsightConfig().Mode == spec.GateOff {
		return nil
	}
	return h.hind
}

type ToolImagesData = runs.ToolImagesData
type ImageData = runs.ImageData
type UserImagesData = runs.UserImagesData

func (h *Host) emitUserImages(images []llm.Image) {
	if len(images) > 0 {
		h.emit(EventUserImages, h.SessionID(), UserImagesData{Images: toolImages("", images).Images})
	}
}

func toolImages(tool string, images []llm.Image) ToolImagesData {
	out := ToolImagesData{Tool: tool, Images: make([]ImageData, len(images))}
	for i, img := range images {
		out.Images[i] = ImageData{MediaType: img.MediaType, Data: img.Base64()}
	}
	return out
}

func (h *Host) promptBlocks(ctx context.Context, text string, images []llm.Image) []acp.ContentBlock {
	blocks := []acp.ContentBlock{acp.TextBlock(text)}
	if len(images) == 0 {
		return blocks
	}
	if h.agentSeesImages() {
		for _, img := range images {
			blocks = append(blocks, acp.ContentBlock{Type: "image", MimeType: img.MediaType, Data: img.Base64()})
		}
		return blocks
	}
	client := h.client()
	notes := make([]string, 0, len(images))
	for i, img := range images {
		notes = append(notes, fmt.Sprintf("[Image %d: %s]", i+1, client.Describe(ctx, img, "The user's message: "+text)))
	}
	blocks[0] = acp.TextBlock(strings.TrimSpace(text + "\n" + strings.Join(notes, "\n")))
	return blocks
}

func (h *Host) agentSeesImages() bool {
	hr := h.activeRuntime()
	if hr == nil || hr.runtime() == nil {
		return false
	}
	return hr.runtime().Info().AgentCapabilities.PromptCapabilities.Image
}
