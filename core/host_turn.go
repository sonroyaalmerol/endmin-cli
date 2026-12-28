package core

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/learning"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/policy"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/standing"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/telemetry"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/toolbridge"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	endminworkflow "github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/working"
)

func (h *Host) AgentDir() string {
	return h.opts.AgentDir
}

func (h *Host) Now() time.Time {
	return h.now()
}

func (h *Host) NewID() string {
	id, err := base.RandomHex(8)
	if err != nil {
		return hex.EncodeToString([]byte(time.Now().String()))
	}
	return id
}

func (h *Host) drive(ctx context.Context) {
	defer close(h.driverDone)
	for {
		item, ok := h.queue.Next()
		if !ok {
			select {
			case <-h.queue.Wake():
				continue
			case <-ctx.Done():
				return
			}
		}
		h.vitals.Sign()
		err := h.run(ctx, item)
		h.queue.Release()
		if err != nil {
			h.log.Debug("workflow: driver", "error", err)
			h.emitError(h.SessionID(), err.Error())
		}
		if ctx.Err() != nil {
			return
		}
	}
}

func (h *Host) run(ctx context.Context, item conversation.Item) error {
	if item.Resume {
		return h.resumeRun(ctx)
	}
	if item.Start {
		return h.startTask(ctx, item.Text, item.Images)
	}
	if item.Do != nil {
		return item.Do(ctx)
	}
	if item.User {
		shown := h.attached.AsTyped(item.Text)
		if item.Shown != "" {
			shown = item.Shown
		}
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: shown, Kind: itemKind(item)})
		h.emitUserImages(item.Images)
		h.emitQueue()
	}
	if item.Command == "" {
		if name, args, ok := parseCommand(item.Text); ok {
			item.Command = name
			item.Args = args
		}
	}
	if item.Command != "" {
		return h.runCommand(ctx, item.Command, item.Args)
	}
	return h.turnWith(ctx, item.Text, item.Images)
}

// runCommand runs one of the current workflow type's slash commands.
func (h *Host) runCommand(ctx context.Context, name, args string) error {
	if !h.typeHasCommand(name) {
		return fmt.Errorf(foreignCommandFmt, name, h.titleOf(h.driver.TypeName()), CmdStop)
	}
	before := h.SessionID()
	if name == worker.LogsCommand {
		ctx = askUser(ctx)
	}
	err := h.driver.RunCommand(ctx, name, args)
	if after := h.SessionID(); after != before {
		h.driver.OnSessionStart(ctx)
	}
	return err
}

func (h *Host) turn(ctx context.Context, text string) error {
	return h.turnWith(ctx, text, nil)
}

func (h *Host) turnWith(ctx context.Context, text string, images []llm.Image) error {
	session, err := h.sess.currentSession()
	if err != nil {
		return err
	}
	if session.State() == agent.StateFailed {
		session, err = h.replaceFailedSession(ctx)
		if err != nil {
			return err
		}
	}
	if pending := h.sess.takePendingSwitch(); pending != "" && !h.serves(h.activeRuntime(), pending) {
		session, err = h.switchSession(ctx, pending, "model pin")
		if err != nil {
			h.Notify(LevelWarning, fmt.Sprintf("%s: %s", pending, err))
			return err
		}
		h.queue.SetActive(session)
	}
	if next := h.followSettings(ctx, session); next != session {
		session = next
		h.queue.SetActive(session)
	}
	stage, live := h.sess.stageInfo()
	list := h.leadList()
	original := text
	text = h.takeNotes() + h.guide.WithSkillHint(session.ID(), text)
	if h.nativeTools() {
		defer h.changes.Watch(ctx, "", nil)()
	} else {
		h.changes.Prepare(ctx)
	}
	h.beginPrompt(session)
	if h.queue.TakeAborted() {
		h.endPrompt()
		if ctx.Err() == nil {
			h.driver.OnAgentSettled(ctx, adapter.SettledEvent{Aborted: true})
		}
		return nil
	}
	stop, promptErr := session.Prompt(h.metricsCtx(h.accountCtx(ctx)), h.promptBlocks(ctx, text, images))
	terminate := h.queue.TakeTerminate()
	violation := h.queue.TakeViolation()
	aborted := h.queue.TakeAborted()
	message := session.ErrorMessage()
	reason := mapStop(stop, promptErr, message, terminate, violation)
	for range list {
		failure := promptErrorText(promptErr, message)
		current := session.Model()
		kind, why := failover.Unavailable, bridgeUnreached
		unreached := !turnFailoverReady(ctx, session, promptErr, reason, failure)
		if !unreached {
			kind = failover.ClassifyText(failure)
			why = failover.Label(kind)
		} else if ctx.Err() != nil || aborted || promptErr != nil || stop != acp.StopEndTurn || !live || !h.missedBridge(session) {
			break
		}
		if !unreached {
			h.ledger.Mark(current, kind, failover.Cooldown(errors.New(failure), kind))
		}
		active := h.activeRuntime()
		var next string
		var ok bool
		if unreached || advertisesFallbacks(session) {
			next, ok = h.nextModelWhere(list, current, func(model string) bool { return !h.serves(active, model) })
		} else {
			next, ok = h.nextModel(list, current)
		}
		if !ok {
			if unreached {
				h.Notify(LevelWarning, fmt.Sprintf(bridgeUnreachedFmt, stageTitle(stage, live), current))
			}
			break
		}
		if unreached {
			// Only now: a model with nothing to replace it must stay usable.
			h.ledger.Mark(current, kind, 0)
		}
		prompt := original
		if h.queue.ToolCount() > 0 {
			prompt = continuationPrompt
		}
		if !h.serves(active, next) {
			session, err = h.switchSession(ctx, next, why)
			if err != nil {
				h.Notify(LevelWarning, fmt.Sprintf("%s: %s", next, err))
				break
			}
			h.queue.SetActive(session)
			prompt = h.switchPrompt(original)
			if mid := h.queue.MidTurnTexts(); len(mid) > 0 {
				parts := append([]string{prompt}, mid...)
				prompt = strings.Join(parts, "\n\n")
			}
		} else {
			h.Notify(LevelWarning, fmt.Sprintf("%s: switching %s → %s (%s)", stageTitle(stage, live), current, next, why))
			if err := h.setTurnModel(ctx, session, next); err != nil {
				h.Notify(LevelWarning, fmt.Sprintf("%s: %s", next, err))
				break
			}
		}
		stop, promptErr = session.Prompt(h.metricsCtx(h.accountCtx(ctx)), h.promptBlocks(ctx, prompt, images))
		terminate = h.queue.TakeTerminate()
		violation = h.queue.TakeViolation()
		aborted = h.queue.TakeAborted() || aborted
		message = session.ErrorMessage()
		reason = mapStop(stop, promptErr, message, terminate, violation)
	}
	h.reviewGuard(violation)
	h.queue.SetLastStop(reason)
	h.endPrompt()
	h.enqueueNotice(ctx)
	awaiting := h.awaitingJobs()
	if ctx.Err() == nil && !h.hasPendingPrompt() && !awaiting {
		h.driver.OnAgentSettled(ctx, adapter.SettledEvent{Aborted: aborted})
	}
	if promptErr == nil && stop == acp.StopEndTurn && !aborted && !h.hasPendingPrompt() && !awaiting {
		reply := session.LastAssistantText()
		h.away.GoOnAlone(reply)
		h.keepSecretsOutOfChat(reply)
	}
	h.learnFromTurn()
	h.maybeConsolidateMemory()
	return nil
}

// followSettings brings the open session in line with settings changed since
// it started, before its next turn: a changed lead pool moves it to the
// pool's first usable model, and the thinking level follows the default
// unless the run chose its own. It returns the session to prompt.
func (h *Host) followSettings(ctx context.Context, session *agent.Session) *agent.Session {
	list := h.leadList()
	if h.sess.poolChanged(list) {
		if next, ok := h.firstUsable(list); ok && !session.Runs(next) {
			stage, live := h.sess.stageInfo()
			if h.serves(h.activeRuntime(), next) {
				h.Notify(LevelInfo, fmt.Sprintf("%s: switching %s → %s (the model settings changed)", stageTitle(stage, live), session.Model(), next))
				if err := h.setTurnModel(ctx, session, next); err != nil {
					h.Notify(LevelWarning, fmt.Sprintf("%s: %s", next, err))
				}
			} else if switched, err := h.switchSession(ctx, next, "the model settings changed"); err != nil {
				h.Notify(LevelWarning, fmt.Sprintf("%s: %s", next, err))
			} else {
				session = switched
			}
		}
	}
	if want := h.sess.desiredEffort(); want != "" && want != session.Effort() {
		setCtx, cancel := context.WithTimeout(ctx, defaultTimeout)
		err := session.SetEffort(setCtx, want)
		cancel()
		if err != nil {
			h.log.Debug("workflow: follow the effort setting", "effort", want, "error", err)
		} else if session.Effort() == want {
			h.emit(EventEffortUpdate, session.ID(), map[string]any{"effort": want})
		}
	}
	return session
}

func (h *Host) firstUsable(list []string) (string, bool) {
	for _, model := range list {
		if model != "" && h.usable(model) {
			return model, true
		}
	}
	return "", false
}

func promptErrorText(promptErr error, message string) string {
	if promptErr != nil {
		return promptErr.Error()
	}
	return message
}

// missedBridge says session's agent never called one of endmin's tools. No
// stage can end without one, so its driver did not give them to the model.
// An agent with tools of its own may work a turn before it needs ours.
func (h *Host) missedBridge(session *agent.Session) bool {
	if h.apiSession() || h.nativeTools() && h.queue.ToolCount() > 0 {
		return false
	}
	reached, _ := h.bridgeReached.Load().(string)
	return reached != session.ID()
}

func turnFailoverReady(ctx context.Context, session *agent.Session, promptErr error, reason, failure string) bool {
	if ctx.Err() != nil {
		return false
	}
	if promptErr == nil && reason != coding.StopReasonError {
		return false
	}
	if session.State() == agent.StateFailed {
		return false
	}
	return failover.ClassifyText(failure) != failover.None
}

func (h *Host) setTurnModel(ctx context.Context, session *agent.Session, model string) error {
	setCtx, cancel := context.WithTimeout(ctx, defaultTimeout)
	defer cancel()
	if err := session.SetModel(setCtx, model); err != nil {
		return err
	}
	h.sess.setModel(model)
	h.emit(EventModelUpdate, session.ID(), map[string]any{"model": model})
	return nil
}

func (h *Host) beginPrompt(session *agent.Session) {
	h.queue.BeginPrompt(session)
}

func (h *Host) switchSession(ctx context.Context, next, reason string) (*agent.Session, error) {
	current, err := h.sess.currentSession()
	if err != nil {
		return nil, err
	}
	stage, live := h.sess.stageInfo()
	from := current.Model()
	hr, _, err := h.runtimeForModel(ctx, next)
	if err != nil {
		return nil, err
	}
	h.Notify(LevelWarning, fmt.Sprintf("%s: switching %s → %s (%s; moving to the %s driver)", stageTitle(stage, live), from, next, reason, hr.label()))
	h.sess.setForceFirst(next)
	previous := current.ID()
	h.lost(previous)
	if _, err := h.NewSession(ctx, spec.NewSessionSpec{Entries: h.sess.entriesCopy()}); err != nil {
		return nil, err
	}
	h.sessionReplaced(ctx, previous)
	return h.sess.currentSession()
}

// switchPrompt rebuilds the prompt of a turn that was interrupted by a model or
// driver switch. A new session means the previous system prompt is gone, so the
// current persistent memory block is appended again: it is the one thing that
// must survive both a failover and compaction.
func (h *Host) switchPrompt(original string) string {
	kickoff := h.sess.kickoffText()
	parts := make([]string, 0, 4)
	if kickoff != "" {
		parts = append(parts, kickoff)
	}
	parts = append(parts, continuationPrompt)
	if original != "" && original != kickoff && original != continuationPrompt && !memory.HasBlock(original) {
		parts = append(parts, original)
	}
	if block := h.standingReminder(h.agentSession(), func(string) bool { return true }); block != "" {
		parts = append(parts, block)
	}
	h.resetMemory()
	return h.withMemory(prompt.Content(strings.Join(parts, "\n\n")), nil).String()
}

func (h *Host) replaceFailedSession(ctx context.Context) (*agent.Session, error) {
	previous := h.SessionID()
	h.emitError(previous, "previous session ended after cancel timeout; continuing in a new session")
	h.lost(previous)
	if _, err := h.NewSession(ctx, spec.NewSessionSpec{Entries: h.sess.entriesCopy()}); err != nil {
		return nil, fmt.Errorf("session ended after cancel timeout; start a new run: %w", err)
	}
	h.sessionReplaced(ctx, previous)
	return h.sess.currentSession()
}

func (h *Host) sessionReplaced(ctx context.Context, previous string) {
	if h.driver != nil {
		h.driver.OnSessionReplaced(ctx, previous)
	}
}

func (h *Host) endPrompt() {
	var scouts []string
	for _, job := range h.jobs.All() {
		toolbridge.Defer(bridgeHost{h: h}, job)
		if job.Tool == coding.ToolDiscoverWorkerName && h.jobs.Get(job.ID) != nil {
			scouts = append(scouts, job.ID)
		}
	}
	h.queue.GroupJobs(coding.ToolDiscoverWorkerName, scouts, toolloop.MaxToolTextBytes)
	h.queue.EndPrompt()
}

func (h *Host) finishJob(job, tool string, result mcp.Result) {
	session := h.SessionID()
	if shown := h.jobShown.Load(); shown != nil {
		(*shown)(job, session, result.IsError, result.Text)
	}
	result = h.fit(h.driverCtx, tool, result)
	h.enqueue(conversation.Item{Text: result.Text, Images: result.Images, Governance: true, Job: job, JobTool: tool, JobFailed: result.IsError})
}

func (h *Host) takeFinishedJob(job string) (mcp.Result, bool) {
	item, ok := h.queue.TakeJob(job)
	if ok {
		h.jobs.Remove(job)
	}
	return mcp.Result{Text: item.Text, Images: item.Images, IsError: item.JobFailed}, ok
}

func (h *Host) awaitingJobs() bool {
	return h.jobs.Pending() != nil
}

// backgroundJobs are the tools whose results the agent is still owed: those
// that run in the background now, and those that finished but whose result
// waits in the queue. A restart loses both.
func (h *Host) backgroundJobs() []string {
	var ids, tools []string
	for _, job := range h.jobs.All() {
		select {
		case <-job.Done:
			if !job.Deferred() {
				continue
			}
		default:
		}
		ids, tools = append(ids, job.ID), append(tools, job.Tool)
	}
	for _, item := range h.queue.JobResults() {
		if !slices.Contains(ids, item.Job) {
			ids, tools = append(ids, item.Job), append(tools, item.JobTool)
		}
	}
	return tools
}

func (h *Host) cancelActive() error {
	session, prompting := h.queue.ActiveState()
	if !prompting || session == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(h.driverCtx), defaultTimeout)
	defer cancel()
	return session.Cancel(ctx)
}

func mapStop(stop acp.StopReason, err error, message string, terminate, violation bool) string {
	switch {
	case err != nil:
		return coding.StopReasonError
	case violation:
		return coding.StopReasonError
	case message != "":
		return coding.StopReasonError
	}
	switch stop {
	case acp.StopCancelled:
		if terminate {
			return "stop"
		}
		return coding.StopReasonAborted
	case acp.StopMaxTokens, acp.StopMaxTurnRequests:
		return "length"
	case acp.StopRefusal:
		return coding.StopReasonError
	}
	return "stop"
}

func (h *Host) setEntries(entries []spec.Entry) (int, bool) {
	stage, live := stageOf(entries)
	h.sess.store(entries, stage, live)
	h.emit(EventStageUpdate, h.SessionID(), map[string]any{"stage": stage, "name": stageLabel(stage, live), "live": live})
	return stage, live
}

// workDirs are the run's directories besides its working directory: its own
// and those of the add_dirs setting as it is now.
func (h *Host) workDirs() []string {
	dirs := slices.Clone(h.opts.AddDirs)
	if h.opts.AddDirsNow != nil {
		dirs = append(dirs, h.opts.AddDirsNow()...)
	}
	return fspath.NormalizeDirs(dirs)
}

// sessionDirs are the directories an agent session may use besides the
// working directory: the work directories and the agent directory.
func (h *Host) sessionDirs() []string {
	return fspath.NormalizeDirs(append(h.workDirs(), h.opts.AgentDir))
}

// workspaceSets are the workspace tools for the directories and shell guard
// the settings hold now, built again only when either changed.
func (h *Host) workspaceSets() []workspaceSet {
	dirs := h.workDirs()
	guardMode := h.models().ShellGuardConfig().Mode
	key := guardMode + "\x00" + strings.Join(dirs, "\x00")
	h.dirsMu.Lock()
	defer h.dirsMu.Unlock()
	if h.workspaces != nil && key == h.dirsKey {
		return h.workspaces
	}
	h.workspaces = newWorkspaceSets(h.log, h.opts.Cwd, h.opts.AgentDir, dirs, guardMode, h.outsideGate, guard.Ask(h), h.background)
	h.dirsKey = key
	return h.workspaces
}

func (h *Host) markPermission(callID string) {
	if callID == "" {
		return
	}
	h.perms.mark(callID)
}

func (h *Host) permissionSeen(callID string) bool {
	return h.perms.has(callID)
}

func decodeInput(raw json.RawMessage) (map[string]any, error) {
	return policy.DecodeInput(raw)
}

func (h *Host) resumeRun(ctx context.Context) error {
	if h.resume == nil {
		return nil
	}
	h.leases.Settle(ctx, h.homeInFront())
	before := h.SessionID()
	// Without a session the driver starts its stage again and says so.
	if !h.resume.reattached && before != "" {
		if h.resume.recovered {
			h.Notify(LevelInfo, "Restored the conversation in a new agent session, with the record of the one before.")
		} else {
			h.Notify(LevelWarning, "could not reattach the agent session; continuing in a new one")
		}
	}
	// A workflow that lost its session carries on from what was kept, as
	// after a call, unless it starts its stage again itself; one that waited
	// for a call that never started is told so.
	if top := h.stack.top(); !h.resume.reattached && !top.isHome() {
		if lost := lostCall(h.resume.items, top.runID); lost != nil || !h.driver.RestoresSession() {
			return h.carryOn(ctx, top, lost, nil, true)
		}
	}
	cont := h.driver.OnResume(ctx, adapter.ResumeEvent{Reattached: h.resume.reattached, Interrupted: h.resume.interrupted})
	if h.SessionID() == "" {
		// The driver did not start its stage again after all.
		if _, err := h.NewSession(ctx, spec.NewSessionSpec{Entries: h.sess.snapshot().Entries}); err != nil {
			return err
		}
	}
	if len(h.resume.jobs) > 0 {
		h.SendUserMessage(lostJobs.With(map[string]any{"Jobs": strings.Join(h.resume.jobs, ", ")}).String(), spec.SendOpts{})
	} else if cont {
		if _, ok := endminworkflow.StageMarker(h); ok {
			h.SendUserMessage(continuationPrompt, spec.SendOpts{})
		} else {
			h.Notify(LevelInfo, "previous turn was interrupted; send a message to continue")
		}
	}
	if after := h.SessionID(); after != before {
		h.driver.OnSessionStart(ctx)
	}
	return nil
}

type Entry = runs.Entry

type Resume = runs.Resume

type Checkpoint = runs.Checkpoint

func (r *Run) Checkpoint() Checkpoint {
	if r.host == nil {
		return Checkpoint{}
	}
	snapshot := r.host.Snapshot()
	return Checkpoint{
		SessionID:     snapshot.SessionID,
		WorkflowRunID: markerRunID(snapshot.Entries),
		Stage:         snapshot.Stage,
		Live:          snapshot.Live,
		Model:         snapshot.Model,
		Effort:        snapshot.Effort,
		Entries:       fromEntries(snapshot.Entries),
		WorkflowType:  snapshot.WorkflowType,
	}
}

func fromResume(resume *Resume) *HostResume {
	if resume == nil {
		return nil
	}
	return &HostResume{
		SessionID:   resume.SessionID,
		Entries:     toEntries(resume.Entries),
		Interrupted: resume.Interrupted,
		Jobs:        resume.Jobs,
	}
}

func toEntries(entries []Entry) []spec.Entry {
	if entries == nil {
		return nil
	}
	out := make([]spec.Entry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, spec.Entry{Type: entry.Type, Data: entry.Data})
	}
	return out
}

func fromEntries(entries []spec.Entry) []Entry {
	if entries == nil {
		return nil
	}
	out := make([]Entry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, Entry{Type: entry.Type, Data: entry.Data})
	}
	return out
}

func markerRunID(entries []spec.Entry) string {
	type rawMarker struct {
		ID    *string `json:"id"`
		Stage *int    `json:"stage"`
	}
	for _, entry := range slices.Backward(entries) {
		if entry.Type != endminworkflow.MarkerType {
			continue
		}
		var marker rawMarker
		if err := json.Unmarshal(entry.Data, &marker); err != nil {
			continue
		}
		if marker.ID == nil || !endminworkflow.ValidRunID(*marker.ID) || marker.Stage == nil {
			continue
		}
		return *marker.ID
	}
	return ""
}

func (h *Host) bridgeToolCatalog() policy.Tools {
	types := h.Types()
	return policy.Tools{Bridge: append(bridgeToolNames(types), mcp.LoadToolName, mcp.RunToolName), Types: typeToolNames(types)}
}

func (h *Host) stagePolicy(profile *agent.AgyProfile) *policy.StagePolicy {
	return policy.New(policyHost{h: h}, profile)
}

func (h *Host) pathAllowed(ctx context.Context, path string, mode guard.Access) error {
	if path == "" {
		return nil
	}
	cwd, dirs := h.opts.Cwd, h.workDirs()
	candidate := fspath.ExpandHome(path)
	if !filepath.IsAbs(candidate) {
		if runtime.GOOS == "windows" && policy.RootedLikeUnix(candidate) {
			candidate = filepath.Join(filepath.VolumeName(cwd)+string(filepath.Separator), candidate)
		} else {
			candidate = filepath.Join(cwd, candidate)
		}
	}
	absolute, err := filepath.Abs(candidate)
	if err != nil {
		return err
	}
	resolved := fspath.ResolveLenient(absolute)
	for i := -1; i < len(dirs); i++ {
		root := cwd
		if i >= 0 {
			root = dirs[i]
		}
		rootResolved := fspath.ResolveLenient(root)
		if fspath.Within(rootResolved, resolved) {
			return nil
		}
	}
	if mode == guard.ReadAccess && (h.agyOwned(resolved) || h.Contains(resolved)) {
		return nil
	}
	return h.outsideGate(ctx, resolved, mode)
}

func (h *Host) watch(sub *agent.Subscription) {
	for {
		select {
		case event, ok := <-sub.Events():
			if !ok {
				return
			}
			h.observe(event)
		case <-h.driverCtx.Done():
			return
		}
	}
}

func (h *Host) observe(event agent.Event) {
	if event.SessionID != "" && event.SessionID != h.SessionID() {
		return
	}
	if h.meter.Observe(event, h.sess.desiredModel(), time.Now()) {
		h.statusChanged()
	}
	h.away.Observe(event)
	h.observeNativeCall(event)
	h.inTurnMu.Lock()
	if h.inTurn.FirstOut.IsZero() && !h.inTurn.Started.IsZero() && telemetry.AgentOutput(event.Type) {
		h.inTurn.FirstOut = time.Now()
	}
	h.inTurnMu.Unlock()
	if event.Type == agent.EventMessageChunk {
		if chunk, ok := event.Data.(agent.TextChunk); ok && chunk.Content.Type == "text" {
			h.recordReply(chunk.Content.Text)
		}
		return
	}
	switch event.Type {
	case agent.EventTurnStart:
		h.inTurnMu.Lock()
		h.inTurn = telemetry.Turn{Started: time.Now()}
		h.inTurnMu.Unlock()
	case agent.EventTurnEnd:
		// The reply ends with its turn's events, which come in order; the
		// prompt's call can return before the last of them.
		h.stack.log.EndReply()
		h.recordTurnEnd(event)
		end, ok := event.Data.(agent.TurnEnd)
		h.inTurnMu.Lock()
		turn := h.inTurn
		h.inTurn = telemetry.Turn{}
		h.inTurnMu.Unlock()
		if ok && end.Usage != nil && !turn.Metered && !h.apiSession() {
			h.recordTurnUsage(*end.Usage, turn)
		}
	case agent.EventUsage:
		usage, ok := event.Data.(acp.UsageUpdate)
		if !ok || usage.Meta == nil {
			return
		}
		h.driver.OnUsage(h.driverCtx, adapter.UsageEvent{PromptTokens: usage.Meta.PromptTokens, CompletionTokens: usage.Meta.CompletionTokens, ContextWindow: usage.Size})
		if usage.Meta.PromptTokens+usage.Meta.CompletionTokens > 0 && !h.apiSession() {
			h.inTurnMu.Lock()
			h.inTurn.Metered = true
			h.inTurnMu.Unlock()
			h.recordUsage(usage)
		}
		return
	}
	var call acp.ToolCallUpdate
	switch event.Type {
	case agent.EventToolCall, agent.EventToolCallUpdate:
		value, ok := event.Data.(acp.ToolCallUpdate)
		if !ok {
			return
		}
		call = value
		h.queue.CountTool()
		if call.Status == acp.ToolStatusCompleted {
			h.away.ToolRan()
		}
	default:
		return
	}
	if call.ToolCallID == "" || h.permissionSeen(call.ToolCallID) {
		return
	}
	if call.Status != acp.ToolStatusInProgress && call.Status != acp.ToolStatusCompleted {
		return
	}
	if call.Kind == acp.ToolKindThink {
		return
	}
	if _, bridge := policy.BridgeCall(call, h.bridgeToolCatalog()); bridge {
		return
	}
	profile := h.profileFor(event.SessionID)
	if profile != nil {
		if policy.ResidualAgyTool(call) != "" {
			return
		}
		name, native := policy.NativeAgyTool(call)
		if !native {
			h.log.Debug("workflow: unrecognised tool call", "name", call.Name, "title", call.Title, "kind", call.Kind)
			return
		}
		h.failFallback(event.SessionID, profile, name)
		return
	}
	stage := h.stagePolicy(profile)
	decision := stage.Check(h.driverCtx, call, nil, nil)
	if decision.Verdict != agent.VerdictReject {
		return
	}
	name, _ := policy.CanonicalCall(call)
	if !h.opts.BypassToolGuard {
		h.queue.SetViolation()
		h.blockNotice(event.SessionID, name, decision.Reason)
		h.spawn(h.cancelTurn)
	}
	h.emit(EventPolicyViolation, event.SessionID, PolicyViolation{ToolCall: call, Reason: decision.Reason})
	h.recordEvent(metrics.EventPolicyBlock, name, decision.Reason)
}

func (h *Host) apiSession() bool {
	if reg := h.opts.Registry; reg != nil {
		if backend, _, err := reg.Resolve(h.sess.desiredModel()); err == nil {
			return backend.Kind() == agent.KindAPI
		}
	}
	return h.activeRuntime().runtimeKey() == "api"
}

func (h *Host) recordUsage(usage acp.UsageUpdate) {
	ctx := metrics.WithScope(h.metricsCtx(h.driverCtx), metrics.CallScope{Operation: "chat"})
	provider, id := h.modelRef(h.sess.desiredModel())
	h.recorder().RecordCall(ctx, telemetry.UsageRecord(provider, id, usage))
}

func (h *Host) recordTurnUsage(usage acp.PromptUsage, turn telemetry.Turn) {
	ctx := metrics.WithScope(h.metricsCtx(h.driverCtx), metrics.CallScope{Operation: "chat"})
	provider, id := h.model()
	if record, ok := telemetry.TurnRecord(provider, id, usage, turn); ok {
		h.recorder().RecordCall(ctx, record)
	}
}

func (h *Host) failFallback(sessionID string, profile *agent.AgyProfile, tool string) {
	if profile == nil {
		return
	}
	reason := "native tool " + tool
	h.fallbackOnce.Do(func() {
		h.emit(EventAgentFallback, sessionID, AgentFallback{Agent: profile.Name, LogFile: profile.LogFile, Reason: reason})
		h.emitError(sessionID, fmt.Sprintf("%s: %s", agent.ErrAgyAgentFallback.Error(), reason))
		h.spawn(h.cancelTurn)
		if h.driverCancel != nil {
			h.driverCancel()
		}
	})
}

func (h *Host) blockNotice(sessionID, tool, reason string) {
	notice := fmt.Sprintf(governancePrefix, tool, h.driver.TypeName(), reason)
	if over := h.queue.GuardBlocked(notice); over {
		h.emitError(sessionID, fmt.Sprintf("workflow: tool guard stopped re-prompting after %s was blocked again", tool))
	}
}

func (h *Host) reviewGuard(violation bool) {
	h.queue.ReviewGuard(violation)
}

func (h *Host) enqueueNotice(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	notice := h.queue.TakeNotice()
	if notice == "" {
		return
	}
	h.enqueue(conversation.Item{Text: notice, Governance: true})
}

func (h *Host) hasPendingPrompt() bool {
	return h.queue.HasPendingPrompt()
}

func (h *Host) liveScope() metrics.CallScope { return h.insights.LiveScope() }

func (h *Host) metricsCtx(ctx context.Context) context.Context { return h.insights.MetricsCtx(ctx) }

func (h *Host) model() (string, string) { return h.insights.Model() }

func (h *Host) modelRef(model string) (string, string) { return h.insights.ModelRef(model) }

func (h *Host) recordEvent(kind, subject, detail string) {
	h.insights.RecordEvent(kind, subject, detail)
}

func (h *Host) recordTool(name string, args []byte, failed bool, started time.Time, resultBytes int) {
	h.bridgeReached.Store(h.SessionID())
	h.insights.RecordTool(name, args, failed, started, resultBytes)
}

func (h *Host) recordWorkflowEvent(data any) { h.insights.RecordWorkflowEvent(data) }

func (h *Host) observeNativeCall(event agent.Event) { h.insights.ObserveNativeCall(event) }

func (h *Host) recordTurnEnd(event agent.Event) { h.insights.RecordTurnEnd(event) }

func (h *Host) resetMemory() { h.learner.Reset() }

func (h *Host) withMemory(base prompt.Text, paths []string) prompt.Text {
	return h.learner.WithMemory(base, paths)
}

func (h *Host) memoryReminder(session *agent.Session, toolName string, args json.RawMessage) string {
	return h.learner.Reminder(session, toolName, args)
}

func (h *Host) resetStanding() {
	h.standing.Reset(len(h.CustomEntries(endminworkflow.StageStartedType)) > 0 || len(h.steeredInStage()) > 0)
}

func (h *Host) standingReminder(session *agent.Session, fits func(string) bool) string {
	marker, _ := endminworkflow.StageMarker(h)
	scope := standing.Scope{RunID: marker.ID, Stage: marker.Stage}
	if session != nil {
		scope.Compaction = session.CompactionGen()
	}
	return h.standing.Claim(scope, func() string {
		text, err := h.driver.WorkingContext(h.driverCtx, h.steeredInStage())
		if err != nil {
			h.log.Warn("workflow: read where the run stands", "error", err)
		}
		return text
	}, fits)
}

func (h *Host) steeredInStage() []working.Correction {
	marker, ok := endminworkflow.StageMarker(h)
	if !ok || h.homeInFront() {
		return nil
	}
	stage := stageLabel(marker.Stage, true)
	var said []working.Correction
	for _, item := range h.stack.log.Items() {
		if item.Kind == transcript.Steered && item.RunID == marker.ID && item.Stage == stage {
			said = append(said, working.Correction{At: item.Time, Attempt: item.Attempt, Text: item.Text})
		}
	}
	return said
}

func (h *Host) maybeConsolidateMemory() { h.learner.MaybeConsolidate() }

func (h *Host) requestMemory() { h.learner.Request() }

func (h *Host) learnFromTurn() { h.learner.LearnFromTurn() }

func (h *Host) learn(ctx context.Context, heard []string) error { return h.learner.Learn(ctx, heard) }

func (h *Host) memoryRules() []learning.ScopedRule { return h.learner.Rules() }

type policyHost struct {
	h *Host
}

func (p policyHost) MarkPermission(callID string) { p.h.markPermission(callID) }

func (p policyHost) RecordPolicyBlock(name, reason string) {
	p.h.recordEvent(metrics.EventPolicyBlock, name, reason)
}

func (p policyHost) Away() bool { return p.h.Away() }

func (p policyHost) DecidePermission(ctx context.Context, req agent.PermissionRequest) agent.Decision {
	return p.h.away.DecidePermission(ctx, req)
}

func (p policyHost) PastEnd() (string, bool) { return p.h.pastEnd() }

func (p policyHost) FailFallback(profile *agent.AgyProfile, tool string) {
	p.h.failFallback(p.h.SessionID(), profile, tool)
}

func (p policyHost) ToolKnown(name string) bool { return p.h.toolKnown(name) }

func (p policyHost) ToolActive(name string) bool { return p.h.toolActive(name) }

func (p policyHost) InactiveTool(name string) string { return p.h.inactiveTool(name) }

func (p policyHost) PathAllowed(ctx context.Context, path string, mode guard.Access) error {
	return p.h.pathAllowed(ctx, path, mode)
}

func (p policyHost) OnToolCall(ctx context.Context, event adapter.ToolCallEvent) *adapter.Block {
	if p.h.driver == nil {
		return nil
	}
	block, _ := p.h.driver.OnToolCall(ctx, event)
	return block
}

func (p policyHost) Cwd() string { return p.h.Cwd() }

func (p policyHost) Tools() policy.Tools { return p.h.bridgeToolCatalog() }

type learningAdapter struct{ h *Host }

func (a learningAdapter) Cwd() string { return a.h.Cwd() }

func (a learningAdapter) SessionID() string { return a.h.SessionID() }

func (a learningAdapter) HasUI() bool { return a.h.HasUI() }

func (a learningAdapter) EmitError(sessionID, message string) { a.h.emitError(sessionID, message) }

func (a learningAdapter) Notify(level, message string) { a.h.Notify(level, message) }

func (a learningAdapter) Select(ctx context.Context, title string, options []string) (string, bool) {
	return a.h.Select(ctx, title, options)
}

func (a learningAdapter) ForUser(ctx context.Context) context.Context { return askUser(ctx) }

func (a learningAdapter) MemoryStore() *memory.Store { return a.h.mem }

func (a learningAdapter) SetLedger(ledger *edit.Ledger) { a.h.files.Store(ledger) }

func (a learningAdapter) Setting(key string) string {
	if a.h.opts.Setting == nil {
		return ""
	}
	return a.h.opts.Setting(key)
}

func (a learningAdapter) Listener() *learning.Listener { return &a.h.listener }

func (a learningAdapter) Spawn(fn func()) bool { return a.h.spawn(fn) }

func (a learningAdapter) DriverContext() context.Context { return a.h.driverCtx }

func (a learningAdapter) Logger() *slog.Logger { return a.h.log }

func (a learningAdapter) Now() time.Time { return a.h.now() }

func (a learningAdapter) Models() spec.Models { return a.h }

func (a learningAdapter) ModelConfig() spec.ModelConfig { return a.h.models() }

func (a learningAdapter) Conversation() string { return a.h.stack.log.Render() }

func (a learningAdapter) ToModelText(ctx context.Context, text string) string {
	return a.h.toModel.ToModel(ctx, modelio.Input{Source: "your message", Text: text})
}

func (a learningAdapter) Complete(ctx context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
	return a.h.Complete(ctx, req)
}

type insightsHost struct{ h *Host }

func (a insightsHost) SessionID() string { return a.h.SessionID() }

func (a insightsHost) StageMarker() (spec.Marker, bool) { return a.h.StageMarker() }

func (a insightsHost) Cwd() string { return a.h.Cwd() }

func (a insightsHost) DriverContext() context.Context { return a.h.driverCtx }

func (a insightsHost) WorkflowType() string { return a.h.WorkflowType() }

func (a insightsHost) DesiredModel() string { return a.h.sess.desiredModel() }

func (a insightsHost) Registry() *agent.BackendRegistry { return a.h.opts.Registry }

func (a insightsHost) APISession() bool { return a.h.apiSession() }

func (a insightsHost) Recorder() telemetry.Recorder { return a.h.recorder() }

func (a insightsHost) BridgeTools() policy.Tools { return a.h.bridgeToolCatalog() }
