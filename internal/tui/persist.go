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
}

func toSaved(block transcriptBlock) savedBlock {
	saved := savedBlock{Text: block.text, Level: block.level, Model: block.model}
	switch block.kind {
	case blockUser:
		saved.Kind = kindUser
	case blockAssistant:
		saved.Kind = kindAssistant
	case blockThinking:
		saved.Kind = kindThinking
	case blockTool:
		saved.Kind = kindTool
		call := block.tool
		saved.Tool = &call
	case blockPlan:
		saved.Kind = kindPlan
		saved.Plan = append([]planEntryData(nil), block.plan...)
	case blockNotice:
		saved.Kind = kindNotice
	case blockBanner:
		saved.Kind = kindBanner
	}
	return saved
}

func fromSaved(saved savedBlock) transcriptBlock {
	block := transcriptBlock{text: saved.Text, level: saved.Level, model: saved.Model, final: true, shown: len(saved.Text)}
	switch saved.Kind {
	case kindUser:
		block.kind = blockUser
	case kindAssistant:
		block.kind = blockAssistant
	case kindThinking:
		block.kind = blockThinking
	case kindTool:
		block.kind = blockTool
		if saved.Tool != nil {
			block.tool = *saved.Tool
		}
	case kindPlan:
		block.kind = blockPlan
		block.plan = append([]planEntryData(nil), saved.Plan...)
	case kindBanner:
		block.kind = blockBanner
	default:
		block.kind = blockNotice
		if strings.HasPrefix(saved.Text, "── Stage: ") {
			block.kind = blockBanner
		}
	}
	return block
}

func (a *app) persistBlocks(blocks []transcriptBlock) {
	j := a.journal
	if j == nil {
		return
	}
	for _, block := range blocks {
		raw, err := json.Marshal(toSaved(block))
		if err != nil {
			a.journalFailed(err)
			return
		}
		a.journalFailed(j.AppendBlock(raw))
		a.blockCount++
	}
}

func (a *app) saveCheckpoint() {
	j := a.journal
	if j == nil || a.run == nil {
		return
	}
	raw, err := json.Marshal(savedCheckpoint{
		Checkpoint: a.run.Checkpoint(),
		Model:      a.model,
		Effort:     a.effort,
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

func (a *app) beginTurn() {
	j := a.journal
	if j == nil || a.inTurn {
		return
	}
	a.inTurn = true
	a.journalFailed(j.TurnStart())
}

func (a *app) endTurn() {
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

func (a *app) journalPath() string {
	journal := a.journal
	if journal == nil {
		return ""
	}
	return journal.Path()
}

func (a *app) takePickPrompt() string {
	prompt := a.pickPrompt
	a.pickPrompt = ""
	return prompt
}

func (a *app) openJournal(title string) {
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

func (a *app) closeJournal(clean bool) {
	journal := a.journal
	if journal == nil {
		return
	}
	a.journal = nil
	a.journalFailed(journal.Close(clean))
	a.inTurn = false
	a.lastCP = nil
}

func (a *app) flushTranscript() string {
	text, blocks, ok := a.tr.commitAll()
	if !ok {
		return ""
	}
	a.persistBlocks(blocks)
	return text
}

func (a *app) journalFailed(err error) {
	if err == nil || a.journalErr {
		return
	}
	a.journalErr = true
	a.notice("error", "session: "+err.Error())
}

func (a *app) showJournalErr() {
	journal := a.journal
	if journal == nil || a.journalErr {
		return
	}
	a.journalFailed(journal.Err())
}

func (a *app) initialResume() tea.Cmd {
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
	if latest == nil || latest.InUse {
		a.notice("info", "no previous session; starting new")
		return a.commitCmd()
	}
	return a.resumeFrom(latest.Path)
}

func (a *app) resumeFrom(path string) tea.Cmd {
	store := a.opts.Sessions
	if store == nil {
		return nil
	}
	self := a.journalPath() == path && path != ""
	if self {
		a.flushTranscript()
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
	flushed := a.flushTranscript()
	a.closeJournal(true)
	a.resetSession()
	cmds := make([]tea.Cmd, 0, 4)
	if closeCmd != nil {
		cmds = append(cmds, closeCmd)
	}
	if flushed != "" {
		cmds = append(cmds, a.printed(flushed))
	}
	a.journal = journal
	a.lastCP = append([]byte(nil), log.Checkpoint...)
	a.journalErr = false
	a.inTurn = log.Interrupted
	a.blockCount = len(log.Blocks)
	a.applySessionHeader(log.Header)
	checkpoint := a.decodeCheckpoint(log.Checkpoint)
	if checkpoint.Model != "" {
		a.model = checkpoint.Model
		if a.primary == "" {
			a.primary = checkpoint.Model
		}
		a.tr.setModelContext(a.model, a.primary, a.driver)
	}
	if checkpoint.Effort != "" {
		a.effort = checkpoint.Effort
	}
	blocks := decodeSavedBlocks(log.Blocks)
	if last := lastAssistantText(blocks); last != "" {
		a.lastAssistant = last
	}
	replay := a.replayText(blocks, path)
	if log.Interrupted {
		a.journalFailed(journal.TurnEnd())
		a.inTurn = false
	}
	task := core.Task{
		Cwd:     a.opts.Cwd,
		AddDirs: append([]string(nil), a.opts.AddDirs...),
		Model:   a.model,
		Effort:  a.effort,
		Resume: &core.Resume{
			SessionID:   checkpoint.Checkpoint.SessionID,
			Entries:     checkpoint.Checkpoint.Entries,
			Interrupted: log.Interrupted,
		},
	}
	if replay != "" {
		cmds = append(cmds, a.printed(replay))
	}
	cmds = append(cmds, a.startTask(task), a.loadFiles(), a.commitCmd())
	return tea.Batch(cmds...)
}

func (a *app) resumeErr(err error) {
	if errors.Is(err, session.ErrInUse) {
		a.notice("error", "session is open in another endmin-cli")
		return
	}
	a.notice("error", "resume: "+err.Error())
}

func (a *app) applySessionHeader(header session.Header) {
	if header.Cwd != "" {
		a.opts.Cwd = header.Cwd
	}
	a.opts.AddDirs = append([]string(nil), header.AddDirs...)
	a.branch = a.branchFn(a.opts.Cwd)
	a.sessionName = header.Title
}

func (a *app) decodeCheckpoint(raw json.RawMessage) savedCheckpoint {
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

func decodeSavedBlocks(raws []json.RawMessage) []transcriptBlock {
	blocks := make([]transcriptBlock, 0, len(raws))
	for _, raw := range raws {
		var saved savedBlock
		if err := json.Unmarshal(raw, &saved); err != nil {
			continue
		}
		blocks = append(blocks, fromSaved(saved))
	}
	return blocks
}

func (a *app) replayText(blocks []transcriptBlock, path string) string {
	skipped := 0
	if len(blocks) > savedBlockLimit {
		skipped = len(blocks) - savedBlockLimit
		blocks = blocks[len(blocks)-savedBlockLimit:]
	}
	parts := make([]string, 0, 2)
	if skipped > 0 {
		parts = append(parts, a.st.Base.Dim.Render(fmt.Sprintf("… %d earlier blocks in %s", skipped, path)))
	}
	if rendered := a.renderBlocks(blocks); rendered != "" {
		parts = append(parts, rendered)
	}
	return strings.Join(parts, "\n\n")
}

func (a *app) renderBlocks(blocks []transcriptBlock) string {
	tr := newTranscript(a.st)
	tr.setSize(a.width)
	tr.setOptions(renderOpts{expandTools: a.expandTools, hideThinking: a.hideThink})
	tr.setModelContext(a.model, a.primary, a.driver)
	tr.blocks = append([]transcriptBlock(nil), blocks...)
	text, _, ok := tr.commit()
	if !ok {
		return ""
	}
	return text
}

func (a *app) resetSession() {
	a.closeDone()
	a.ctx, a.cancel = context.WithCancel(a.parent)
	a.gen++
	a.run = nil
	a.sub = nil
	a.listening = false
	a.turns = 0
	a.startPend = false
	a.pending = nil
	a.perms = nil
	a.uiQueue = nil
	a.uiReq = nil
	a.uiDraft = ""
	a.sel = nil
	a.selKind = selNone
	a.usage = nil
	a.stage = ""
	a.inTurn = false
	a.sessionName = ""
	a.pendingName = ""
	a.lastAssistant = ""
}

func (a *app) openResumeSelector(all bool) {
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
		items = append(items, selectorItem{id: info.Path, label: label})
	}
	title := "Resume session"
	if all {
		title = "Resume session (all directories)"
	}
	sel := newSelector(title, items, true)
	sel.hint = "↑↓ navigate • enter select • tab scope • esc cancel"
	a.sel = sel
	a.selKind = selResume
}

func (a *app) toggleResumeScope() {
	all := !strings.Contains(a.sel.title, "(all directories)")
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

func (a *app) sessionInfo() string {
	lines := make([]string, 0, 10)
	if a.sessionName != "" {
		lines = append(lines, "name: "+a.sessionName)
	}
	driver := a.settingValue("driver")
	if driver == "" {
		driver = "default"
	}
	lines = append(lines, "driver: "+driver)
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
