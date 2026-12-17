package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

const (
	savedBlockLimit = 300
	kindUser        = "user"
	kindAssistant   = "assistant"
	kindThinking    = "thinking"
	kindTool        = "tool"
	kindPlan        = "plan"
	kindNotice      = "notice"
	kindBanner      = "banner"
	kindHeader      = "header"
	inUseSuffix     = " (open)"
)

type savedBlock struct {
	Kind  string          `json:"kind"`
	Text  string          `json:"text,omitempty"`
	Level string          `json:"level,omitempty"`
	Model string          `json:"model,omitempty"`
	Tool  *toolCallData   `json:"tool,omitempty"`
	Plan  []planEntryData `json:"plan,omitempty"`
}

type savedCheckpoint struct {
	Checkpoint core.Checkpoint `json:"checkpoint"`
	Model      string          `json:"model,omitempty"`
	Effort     string          `json:"effort,omitempty"`
	Pinned     string          `json:"pinned,omitempty"`
}

type itemKindAccessor interface {
	Kind() string
}

type itemTextAccessor interface {
	Text() string
}

type itemLevelAccessor interface {
	Level() string
}

type itemModelAccessor interface {
	Model() string
}

type itemToolAccessor interface {
	Tool() ToolCall
}

type itemPlanAccessor interface {
	Plan() []PlanEntry
}

func itemKind(item ListItem) string {
	if accessor, ok := item.(itemKindAccessor); ok {
		return accessor.Kind()
	}
	return ""
}

func itemText(item ListItem) string {
	if accessor, ok := item.(itemTextAccessor); ok {
		return accessor.Text()
	}
	return ""
}

func itemLevel(item ListItem) string {
	if accessor, ok := item.(itemLevelAccessor); ok {
		return accessor.Level()
	}
	return ""
}

func itemModel(item ListItem) string {
	if accessor, ok := item.(itemModelAccessor); ok {
		return accessor.Model()
	}
	return ""
}

func savedFromItem(item ListItem) savedBlock {
	saved := savedBlock{Text: itemText(item), Level: itemLevel(item), Model: itemModel(item)}
	switch itemKind(item) {
	case kindUser:
		saved.Kind = kindUser
	case kindAssistant:
		saved.Kind = kindAssistant
	case kindThinking:
		saved.Kind = kindThinking
	case kindTool:
		saved.Kind = kindTool
		if accessor, ok := item.(itemToolAccessor); ok {
			call := accessor.Tool()
			saved.Tool = &call
		}
	case kindPlan:
		saved.Kind = kindPlan
		if accessor, ok := item.(itemPlanAccessor); ok {
			saved.Plan = append([]planEntryData(nil), accessor.Plan()...)
		}
	case kindBanner:
		saved.Kind = kindBanner
	default:
		saved.Kind = kindNotice
	}
	return saved
}

func (a *ui) persistBlocks(items []ListItem) {
	j := a.journal
	if j == nil {
		return
	}
	for _, item := range items {
		raw, err := json.Marshal(savedFromItem(item))
		if err != nil {
			a.journalFailed(err)
			return
		}
		a.journalFailed(j.AppendBlock(raw))
		a.blockCount++
	}
}

func (a *ui) saveCheckpoint() {
	j := a.journal
	if j == nil || a.run == nil {
		return
	}
	raw, err := json.Marshal(savedCheckpoint{
		Checkpoint: a.run.Checkpoint(),
		Model:      a.model,
		Effort:     a.effort,
		Pinned:     a.pinned,
	})
	if err != nil {
		a.journalFailed(err)
		return
	}
	if bytes.Equal(raw, a.lastCP) {
		return
	}
	a.lastCP = raw
	a.journalFailed(j.AppendCheckpoint(raw))
}

func (a *ui) beginTurn() {
	j := a.journal
	if j == nil || a.inTurn {
		return
	}
	a.inTurn = true
	a.journalFailed(j.TurnStart())
}

func (a *ui) endTurn() {
	j := a.journal
	if j == nil || !a.inTurn {
		return
	}
	a.inTurn = false
	a.journalFailed(j.TurnEnd())
}

func checkpointEvent(kind string) bool {
	switch kind {
	case eventMessageChunk, eventThoughtChunk, eventToolCallUpdate, eventUsage, eventCacheState, eventWorkerActivity:
		return false
	}
	return true
}

func (a *ui) journalPath() string {
	journal := a.journal
	if journal == nil {
		return ""
	}
	return journal.Path()
}

func (a *ui) takePickPrompt() string {
	prompt := a.pickPrompt
	a.pickPrompt = ""
	return prompt
}

func (a *ui) openJournal(title string) {
	store := a.opts.Sessions
	if store == nil || a.journal != nil {
		return
	}
	if _, kept := a.opts.Backend.(Attacher); kept {
		// The daemon keeps the run, for every frontend to resume.
		return
	}
	journal, err := store.Create(a.opts.Cwd, a.opts.AddDirs, title)
	if err != nil {
		a.notice("warning", "session persistence disabled: "+err.Error())
		return
	}
	a.journal = journal
	a.lastCP = nil
	a.inTurn = false
	a.journalErr = false
	a.blockCount = 0
	a.sessionName = title
	if a.pendingName != "" {
		a.sessionName = a.pendingName
		a.journalFailed(journal.SetName(a.pendingName))
		a.pendingName = ""
	}
}

func (a *ui) closeJournal(clean bool) {
	journal := a.journal
	if journal == nil {
		return
	}
	a.journal = nil
	a.journalFailed(journal.Close(clean))
	a.inTurn = false
	a.lastCP = nil
}

func (a *ui) settleTranscript() []ListItem {
	items := a.tr.SettleAll()
	if len(items) == 0 {
		return nil
	}
	if last := lastAssistantText(items); last != "" {
		a.lastAssistant = last
	}
	persisted := make([]ListItem, 0, len(items))
	for _, item := range items {
		if itemKind(item) == kindHeader {
			continue
		}
		persisted = append(persisted, item)
	}
	a.persistBlocks(persisted)
	if text := a.tr.RenderSettled(a.width); text != "" {
		a.committed = append(a.committed, plainBlock(text))
	}
	a.trimTranscript()
	return items
}

func (a *ui) journalFailed(err error) {
	if err == nil || a.journalErr {
		return
	}
	a.journalErr = true
	a.notice("error", "session: "+err.Error())
}

func (a *ui) showJournalErr() {
	journal := a.journal
	if journal == nil || a.journalErr {
		return
	}
	a.journalFailed(journal.Err())
}

func (a *ui) initialResume() tea.Cmd {
	store := a.opts.Sessions
	if store == nil {
		return nil
	}
	if a.opts.Resume {
		a.openResumeSelector(false)
		return nil
	}
	if !a.opts.Continue {
		return nil
	}
	if live := a.liveRuns(a.opts.Cwd, false); len(live) > 0 {
		return a.attachRun(live[0].RunID)
	}
	if stored := a.storedRuns(a.opts.Cwd, false); len(stored) > 0 {
		return a.restoreRun(stored[0])
	}
	latest, err := store.Latest(a.opts.Cwd)
	if err != nil {
		a.notice("error", "resume: "+err.Error())
		return a.commitCmd()
	}
	if latest == nil {
		a.notice("info", "no previous session; starting new")
		return a.commitCmd()
	}
	return a.resumeFrom(latest.Path)
}

func (a *ui) resumeFrom(path string) tea.Cmd {
	store := a.opts.Sessions
	if store == nil {
		return nil
	}
	self := a.journalPath() == path && path != ""
	if self {
		a.settleTranscript()
		a.closeJournal(true)
	}
	journal, log, err := store.Open(path)
	if err != nil {
		a.resumeErr(err)
		return a.commitCmd()
	}
	cwd := log.Header.Cwd
	if cwd != "" {
		if !a.isDir(cwd) {
			a.notice("error", "session directory is gone: "+cwd)
			a.journalFailed(journal.Close(false))
			return a.commitCmd()
		}
	}
	closeCmd := a.closeRunCmd()
	a.settleTranscript()
	a.closeJournal(true)
	a.resetSession()
	cmds := make([]tea.Cmd, 0, 4)
	if closeCmd != nil {
		cmds = append(cmds, closeCmd)
	}
	a.journal = journal
	a.lastCP = append([]byte(nil), log.Checkpoint...)
	a.journalErr = false
	a.inTurn = log.Interrupted
	a.blockCount = len(log.Blocks)
	a.applySessionHeader(log.Header)
	checkpoint := a.decodeCheckpoint(log.Checkpoint)
	a.pinned = checkpoint.Pinned
	if a.startupPin && a.opts.Pin != "" {
		// The CLI --model wins over the checkpoint on the initial resume.
		a.startupPin = false
		a.pinned = a.opts.Pin
		a.model = a.opts.Pin
		a.primary = a.opts.Pin
	} else {
		if checkpoint.Model != "" {
			a.model = checkpoint.Model
			if a.primary == "" {
				a.primary = checkpoint.Model
			}
		}
		if a.pinned != "" && checkpoint.Model == "" {
			a.model = a.pinned
			a.primary = a.pinned
		}
	}
	a.tr.SetModelContext(a.model, a.primary)
	if checkpoint.Effort != "" {
		a.effort = checkpoint.Effort
	}
	blocks := decodeSavedBlocks(log.Blocks)
	if last := lastAssistantSaved(blocks); last != "" {
		a.lastAssistant = last
	}
	a.restoreTranscript(blocks, path)
	if log.Interrupted {
		a.journalFailed(journal.TurnEnd())
		a.inTurn = false
	}
	a.workflow = core.NormalizeType(checkpoint.Checkpoint.WorkflowType)
	task := core.Task{
		Cwd:     a.opts.Cwd,
		AddDirs: append([]string(nil), a.opts.AddDirs...),
		Model:   a.primary,
		Pin:     a.pinned,
		Effort:  a.effort,
		Resume: &core.Resume{
			SessionID:    checkpoint.Checkpoint.SessionID,
			Entries:      checkpoint.Checkpoint.Entries,
			Interrupted:  log.Interrupted,
			WorkflowType: checkpoint.Checkpoint.WorkflowType,
		},
	}
	cmds = append(cmds, a.startTask(task), a.loadFiles(), a.commitCmd())
	return tea.Batch(cmds...)
}

func (a *ui) resumeErr(err error) {
	if errors.Is(err, settings.ErrSessionInUse) {
		a.notice("error", "session is open in another endmin-cli")
		return
	}
	a.notice("error", "resume: "+err.Error())
}

func (a *ui) applySessionHeader(header settings.SessionHeader) {
	if header.Cwd != "" {
		a.opts.Cwd = header.Cwd
	}
	a.opts.AddDirs = append([]string(nil), header.AddDirs...)
	a.branch = a.branchFn(a.parent, a.opts.Cwd)
	a.sessionName = header.Title
}

func (a *ui) decodeCheckpoint(raw json.RawMessage) savedCheckpoint {
	if len(raw) == 0 {
		return savedCheckpoint{}
	}
	var saved savedCheckpoint
	if err := json.Unmarshal(raw, &saved); err != nil {
		a.notice("warning", "session checkpoint ignored: "+err.Error())
		return savedCheckpoint{}
	}
	return saved
}

func decodeSavedBlocks(raws []json.RawMessage) []savedBlock {
	blocks := make([]savedBlock, 0, len(raws))
	for _, raw := range raws {
		var saved savedBlock
		if err := json.Unmarshal(raw, &saved); err != nil {
			continue
		}
		blocks = append(blocks, saved)
	}
	return blocks
}

func lastAssistantSaved(blocks []savedBlock) string {
	text := ""
	for _, block := range blocks {
		if block.Kind == kindAssistant && strings.TrimSpace(block.Text) != "" {
			text = block.Text
		}
	}
	return text
}

func (a *ui) restoreTranscript(blocks []savedBlock, path string) {
	a.tr.Clear()
	a.tr.SetHeader(a.header())
	skipped := 0
	if len(blocks) > savedBlockLimit {
		skipped = len(blocks) - savedBlockLimit
		blocks = blocks[len(blocks)-savedBlockLimit:]
	}
	if skipped > 0 {
		a.tr.PushNotice("", fmt.Sprintf("… %d earlier blocks in %s", skipped, path))
	}
	a.tr.Restore(a.restoreItems(blocks))
	a.follow = true
}

type restoreContext struct {
	common  *Common
	md      *Markdown
	primary string
}

func (ctx restoreContext) items(blocks []savedBlock) []ListItem {
	items := make([]ListItem, 0, len(blocks))
	for _, saved := range blocks {
		items = append(items, ctx.item(saved))
	}
	return items
}

func (ctx restoreContext) item(saved savedBlock) ListItem {
	switch saved.Kind {
	case kindUser:
		return NewUserItem(ctx.common, ctx.md, saved.Text)
	case kindBanner:
		return NewBannerItem(ctx.common, ctx.md, saved.Text, saved.Model, ctx.primary)
	case kindAssistant:
		return NewAssistantItem(ctx.common, ctx.md, saved.Model).Restore(saved.Text)
	case kindThinking:
		return NewThinkingItem(ctx.common, ctx.md, saved.Model).Restore(saved.Text)
	case kindTool:
		call := ToolCall{}
		if saved.Tool != nil {
			call = *saved.Tool
		}
		return NewToolItem(ctx.common, ctx.md, saved.Model, ToolCall{}, false, time.Time{}).Restore(call)
	case kindPlan:
		return NewPlanItem(ctx.common, ctx.md, saved.Model).Restore(saved.Plan)
	}
	if strings.HasPrefix(saved.Text, "── Stage: ") {
		return NewBannerItem(ctx.common, ctx.md, saved.Text, saved.Model, ctx.primary)
	}
	return NewNoticeItem(ctx.common, ctx.md, saved.Level, saved.Text, "")
}

func (a *ui) restoreContext() restoreContext {
	return restoreContext{common: a.common, md: a.md, primary: a.primary}
}

func (a *ui) restoreItems(blocks []savedBlock) []ListItem {
	return a.restoreContext().items(blocks)
}

func (a *ui) resetSession() {
	a.closeDone()
	a.ctx, a.cancel = context.WithCancel(a.parent)
	a.gen++
	a.run = nil
	a.sub = nil
	a.listening = false
	a.turns = 0
	a.startPend = false
	a.clearTransition()
	a.pending = nil
	a.pick = pickState{}
	a.askSpec = askHooks{}
	a.overlay.Clear()
	a.permPrompt = nil
	a.prompts = nil
	a.uiActive = nil
	a.uiDraft = ""
	a.stage = ""
	a.statuses = map[string]string{}
	a.widgets = map[string][]string{}
	a.resetWorkflow()
	a.inTurn = false
	a.sessionName = ""
	a.pendingName = ""
	a.lastAssistant = ""
	a.clearSelection()
}

func (a *ui) openResumeSelector(all bool) {
	store := a.opts.Sessions
	if store == nil {
		return
	}
	infos, err := store.List(a.opts.Cwd, all)
	if err != nil {
		a.notice("error", "resume: "+err.Error())
		return
	}
	live := a.liveRuns(a.opts.Cwd, all)
	stored := a.storedRuns(a.opts.Cwd, all)
	if len(infos)+len(live)+len(stored) == 0 {
		a.notice("info", "no sessions")
		return
	}
	items := make([]DialogItem, 0, len(live)+len(stored)+len(infos))
	for _, state := range live {
		items = append(items, DialogItem{ID: liveRunPrefix + state.RunID, Label: liveRunLabel(state)})
	}
	for _, run := range stored {
		items = append(items, DialogItem{ID: storedRunPrefix + run.ID, Label: storedRunLabel(run)})
	}
	for _, info := range infos {
		label := sessionLabel(info)
		if info.InUse {
			label += inUseSuffix
		}
		items = append(items, DialogItem{ID: info.Path, Label: label})
	}
	title := "Resume session"
	if all {
		title = "Resume session (all directories)"
	}
	sel := NewSelector(&a.st, dialogResume, title, items, true)
	sel.SetHint("↑↓ navigate • enter select • tab scope • esc cancel")
	a.overlay.Clear()
	a.overlay.Push(sel)
}

func (a *ui) toggleResumeScope() {
	sel := a.topSelector()
	if sel == nil {
		return
	}
	all := !strings.Contains(sel.Title(), "(all directories)")
	a.openResumeSelector(all)
}

func sessionLabel(info settings.SessionInfo) string {
	title := strings.TrimSpace(info.Title)
	if title == "" {
		title = "untitled"
	}
	parts := []string{title, relativeTime(info.Modified), info.Cwd}
	return strings.Join(parts, " · ")
}

func relativeTime(at time.Time) string {
	if at.IsZero() {
		return "unknown"
	}
	elapsed := time.Since(at)
	switch {
	case elapsed < time.Minute:
		return "just now"
	case elapsed < time.Hour:
		return fmt.Sprintf("%dm ago", int(elapsed.Minutes()))
	case elapsed < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(elapsed.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(elapsed.Hours()/24))
	}
}

func (a *ui) sessionInfo() string {
	lines := make([]string, 0, 10)
	lines = append(lines, "workflow: "+workflowTitleOf(a.workflow))
	if a.sessionName != "" {
		lines = append(lines, "name: "+a.sessionName)
	}
	if a.opts.AgentDir != "" {
		lines = append(lines, "settings: "+filepath.Join(a.opts.AgentDir, "settings.db"))
	}
	journal := a.journal
	if journal == nil {
		if a.opts.AgentDir != "" {
			lines = append(lines, "not saved yet ("+filepath.Join(a.opts.AgentDir, "sessions")+")")
		} else {
			lines = append(lines, "not saved yet")
		}
		return strings.Join(lines, "\n")
	}
	checkpoint := a.decodeCheckpoint(a.lastCP)
	runID := checkpoint.Checkpoint.WorkflowRunID
	stage := checkpoint.Checkpoint.Stage
	acpID := checkpoint.Checkpoint.SessionID
	model := a.model
	effort := a.effort
	lines = append(lines,
		"session "+journal.ID(),
		"path: "+journal.Path(),
		"cwd: "+a.opts.Cwd,
		fmt.Sprintf("blocks: %d", a.blockCount),
	)
	if runID != "" {
		lines = append(lines, fmt.Sprintf("run: %s stage %d", runID, stage))
	}
	if acpID != "" {
		lines = append(lines, "agent session: "+acpID)
	}
	if model != "" || effort != "" {
		lines = append(lines, "model: "+model+" • "+effort)
	}
	return strings.Join(lines, "\n")
}

type queueRestoredMsg struct {
	queue core.Queue
}

func pendingFromQueue(q core.Queue) []pendingInput {
	items := make([]pendingInput, 0, len(q.Steering)+len(q.FollowUp))
	for _, text := range q.Steering {
		items = append(items, pendingInput{text: text, kind: pendingSteer})
	}
	for _, text := range q.FollowUp {
		items = append(items, pendingInput{text: text, kind: pendingFollow})
	}
	return items
}

func queueFromPending(items []pendingInput) core.Queue {
	queue := core.Queue{Steering: []string{}, FollowUp: []string{}}
	for _, item := range items {
		if item.kind == pendingSteer {
			queue.Steering = append(queue.Steering, item.text)
			continue
		}
		queue.FollowUp = append(queue.FollowUp, item.text)
	}
	return queue
}

func (a *ui) applyQueue(q core.Queue) {
	a.pending = pendingFromQueue(q)
}

func (a *ui) restoreQueue(q core.Queue) {
	a.pending = nil
	text := q.Text()
	if text == "" {
		return
	}
	if existing := a.ed.value(); existing != "" {
		text += "\n\n" + existing
	}
	a.ed.setValue(text)
	a.comp.close()
	a.refreshCompletion()
	a.ed.focus()
}

func (a *ui) clearQueueCmd() tea.Cmd {
	run := a.run
	if run == nil {
		if len(a.pending) == 0 {
			return nil
		}
		q := queueFromPending(a.pending)
		a.pending = nil
		return func() tea.Msg {
			return queueRestoredMsg{queue: q}
		}
	}
	ctx := a.ctx
	return func() tea.Msg {
		q, err := run.ClearQueue(ctx)
		if err != nil {
			return actionErrMsg{op: "restore queue", err: err}
		}
		return queueRestoredMsg{queue: q}
	}
}

func (a *ui) dequeue() tea.Cmd {
	return a.clearQueueCmd()
}
