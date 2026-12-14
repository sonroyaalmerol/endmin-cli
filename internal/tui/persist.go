package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/session"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/chat"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/dialog"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/list"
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
	Tool() chat.ToolCall
}

type itemPlanAccessor interface {
	Plan() []chat.PlanEntry
}

func itemKind(item list.Item) string {
	if accessor, ok := item.(itemKindAccessor); ok {
		return accessor.Kind()
	}
	return ""
}

func itemText(item list.Item) string {
	if accessor, ok := item.(itemTextAccessor); ok {
		return accessor.Text()
	}
	return ""
}

func itemLevel(item list.Item) string {
	if accessor, ok := item.(itemLevelAccessor); ok {
		return accessor.Level()
	}
	return ""
}

func itemModel(item list.Item) string {
	if accessor, ok := item.(itemModelAccessor); ok {
		return accessor.Model()
	}
	return ""
}

func savedFromItem(item list.Item) savedBlock {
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

func (a *ui) persistBlocks(items []list.Item) {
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
	case eventMessageChunk, eventThoughtChunk, eventToolCallUpdate, eventUsage:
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

func (a *ui) settleTranscript() []list.Item {
	items := a.tr.SettleAll()
	if len(items) == 0 {
		return nil
	}
	if last := lastAssistantText(items); last != "" {
		a.lastAssistant = last
	}
	persisted := make([]list.Item, 0, len(items))
	for _, item := range items {
		if itemKind(item) == kindHeader {
			continue
		}
		persisted = append(persisted, item)
	}
	a.persistBlocks(persisted)
	if text := a.tr.RenderSettled(a.width); text != "" {
		a.committed = append(a.committed, text)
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
	latest, err := store.Latest(a.opts.Cwd)
	if err != nil {
		a.notice("error", "resume: "+err.Error())
		return a.commitCmd()
	}
	if latest == nil {
		a.notice("info", "no previous session; starting new")
		return a.commitCmd()
	}
	if latest.InUse {
		a.resumeErr(session.ErrInUse)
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
		info, statErr := os.Stat(cwd)
		if statErr != nil || !info.IsDir() {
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
	a.tr.SetModelContext(a.model, a.primary, a.driver)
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
	task := core.Task{
		Cwd:     a.opts.Cwd,
		AddDirs: append([]string(nil), a.opts.AddDirs...),
		Model:   a.primary,
		Pin:     a.pinned,
		Effort:  a.effort,
		Resume: &core.Resume{
			SessionID:   checkpoint.Checkpoint.SessionID,
			Entries:     checkpoint.Checkpoint.Entries,
			Interrupted: log.Interrupted,
		},
	}
	cmds = append(cmds, a.startTask(task), a.loadFiles(), a.commitCmd())
	return tea.Batch(cmds...)
}

func (a *ui) resumeErr(err error) {
	if errors.Is(err, session.ErrInUse) {
		a.notice("error", "session is open in another endmin-cli")
		return
	}
	a.notice("error", "resume: "+err.Error())
}

func (a *ui) applySessionHeader(header session.Header) {
	if header.Cwd != "" {
		a.opts.Cwd = header.Cwd
	}
	a.opts.AddDirs = append([]string(nil), header.AddDirs...)
	a.branch = a.branchFn(a.opts.Cwd)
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
	common  *common.Common
	md      *common.Markdown
	primary string
	driver  string
}

func (ctx restoreContext) items(blocks []savedBlock) []list.Item {
	items := make([]list.Item, 0, len(blocks))
	for _, saved := range blocks {
		items = append(items, ctx.item(saved))
	}
	return items
}

func (ctx restoreContext) item(saved savedBlock) list.Item {
	switch saved.Kind {
	case kindUser:
		return chat.NewUserItem(ctx.common, ctx.md, saved.Text)
	case kindBanner:
		return chat.NewBannerItem(ctx.common, ctx.md, saved.Text, saved.Model, ctx.primary, ctx.driver)
	case kindAssistant:
		return chat.NewAssistantItem(ctx.common, ctx.md, saved.Model).Restore(saved.Text)
	case kindThinking:
		return chat.NewThinkingItem(ctx.common, ctx.md, saved.Model).Restore(saved.Text)
	case kindTool:
		call := chat.ToolCall{}
		if saved.Tool != nil {
			call = *saved.Tool
		}
		return chat.NewToolItem(ctx.common, ctx.md, saved.Model, chat.ToolCall{}, false, time.Time{}).Restore(call)
	case kindPlan:
		return chat.NewPlanItem(ctx.common, ctx.md, saved.Model).Restore(saved.Plan)
	}
	if strings.HasPrefix(saved.Text, "── Stage: ") {
		return chat.NewBannerItem(ctx.common, ctx.md, saved.Text, saved.Model, ctx.primary, ctx.driver)
	}
	return chat.NewNoticeItem(ctx.common, ctx.md, saved.Level, saved.Text, "")
}

func (a *ui) restoreContext() restoreContext {
	return restoreContext{common: a.common, md: a.md, primary: a.primary, driver: a.driver}
}

func (a *ui) restoreItems(blocks []savedBlock) []list.Item {
	return a.restoreContext().items(blocks)
}

func (a *ui) restoreItem(saved savedBlock) list.Item {
	return a.restoreContext().item(saved)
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
	a.pending = nil
	a.pick = pickState{}
	a.askSpec = askHooks{}
	a.overlay.Clear()
	a.permPrompt = nil
	a.prompts = nil
	a.uiActive = nil
	a.uiDraft = ""
	a.usage = nil
	a.stage = ""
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
	if len(infos) == 0 {
		a.notice("info", "no sessions")
		return
	}
	items := make([]selectorItem, 0, len(infos))
	for _, info := range infos {
		label := sessionLabel(info)
		if info.InUse {
			label += inUseSuffix
		}
		items = append(items, selectorItem{ID: info.Path, Label: label})
	}
	title := "Resume session"
	if all {
		title = "Resume session (all directories)"
	}
	sel := dialog.NewSelector(&a.st, dialogResume, title, items, true)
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

func sessionLabel(info session.Info) string {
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
