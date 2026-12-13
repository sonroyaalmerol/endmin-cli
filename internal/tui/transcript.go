package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/chat"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/list"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

type blockKind int

const (
	blockUser blockKind = iota
	blockAssistant
	blockThinking
	blockTool
	blockPlan
	blockNotice
	blockBanner
)

type transcriptBlock struct {
	kind    blockKind
	text    string
	level   string
	render  string
	tool    toolCallData
	plan    []planEntryData
	model   string
	final   bool
	started time.Time
	ended   time.Time
	shown   int
	cache   string
	cached  string
}

type renderOpts struct {
	expandTools  bool
	hideThinking bool
	now          time.Time
}

type blockItem struct {
	*list.Versioned
	tr    *transcript
	block transcriptBlock
}

func newBlockItem(tr *transcript, block transcriptBlock) *blockItem {
	return &blockItem{Versioned: &list.Versioned{}, tr: tr, block: block}
}

func (i *blockItem) Render(width int) string {
	return i.tr.renderBlock(&i.block, width)
}

func (i *blockItem) Model() string {
	return i.block.model
}

func (i *blockItem) Text() string {
	return i.block.text
}

func (i *blockItem) Level() string {
	return i.block.level
}

func (i *blockItem) Plan() []chat.PlanEntry {
	return i.block.plan
}

func (i *blockItem) Kind() string {
	return blockKindName(i.block.kind)
}

func (i *blockItem) GroupRole() chat.GroupRole {
	return blockGroupRole(i.block.kind)
}

func (i *blockItem) Final() bool {
	return i.block.final
}

func (i *blockItem) SetFinal(value bool) {
	if i.block.final == value {
		return
	}
	i.block.final = value
	i.Bump()
}

func (i *blockItem) CanFinalize() bool {
	return true
}

func (i *blockItem) SetPlan(entries []planEntryData) {
	i.block.plan = entries
	i.Bump()
}

func blockKindName(kind blockKind) string {
	switch kind {
	case blockUser:
		return kindUser
	case blockAssistant:
		return kindAssistant
	case blockThinking:
		return kindThinking
	case blockTool:
		return kindTool
	case blockPlan:
		return kindPlan
	case blockBanner:
		return kindBanner
	}
	return kindNotice
}

func blockGroupRole(kind blockKind) chat.GroupRole {
	switch kind {
	case blockUser, blockBanner:
		return chat.RoleReset
	case blockNotice:
		return chat.RoleNeutral
	}
	return chat.RoleMember
}

type transcript struct {
	chat    *chat.Chat
	common  *common.Common
	st      styles.Styles
	md      *common.Markdown
	width   int
	opts    renderOpts
	current string
	primary string
	driver  string
}

func newTranscript(st styles.Styles) *transcript {
	shared := &common.Common{Styles: &st}
	return &transcript{
		chat:   chat.New(shared),
		common: shared,
		st:     st,
		md:     common.NewMarkdown(st),
		width:  80,
	}
}

func (t *transcript) setSize(width int) {
	if width > 0 {
		t.width = width
	}
}

func (t *transcript) setOptions(opts renderOpts) {
	t.opts = opts
	t.chat.SetOptions(opts.expandTools, opts.hideThinking)
	t.chat.SetNow(opts.now)
}

func (t *transcript) setModelContext(current, primary, driver string) {
	t.current = current
	t.primary = primary
	t.driver = driver
	t.chat.SetModelContext(current, primary, driver)
}

func (t *transcript) empty() bool {
	return t.chat.Empty()
}

func (t *transcript) len() int {
	return t.chat.Len()
}

func (t *transcript) items() []list.Item {
	return t.chat.Items()
}

func (t *transcript) clear() {
	t.chat.Clear()
}

func (t *transcript) pushUser(text string) {
	t.chat.PushUser(text)
}

func (t *transcript) pushNotice(level, text string) {
	t.chat.PushNotice(level, text)
}

func (t *transcript) pushBlock(text, rendered string) {
	t.chat.PushNote(text, rendered)
}

func (t *transcript) pushBanner(name string) {
	t.chat.PushBanner(name)
}

func (t *transcript) apply(ev core.Event) bool {
	data := decode(ev)
	switch ev.Type {
	case eventMessageChunk:
		chunk, ok := data.(textChunkData)
		if !ok {
			return false
		}
		t.chat.AppendAssistant(chunk.Content.Text)
	case eventThoughtChunk:
		chunk, ok := data.(textChunkData)
		if !ok {
			return false
		}
		t.chat.AppendThinking(chunk.Content.Text)
	case eventToolCall, eventToolCallUpdate:
		call, ok := data.(toolCallData)
		if !ok {
			return false
		}
		t.chat.ApplyTool(call, ev.Time)
	case eventPlan:
		plan, ok := data.(planData)
		if !ok {
			return false
		}
		t.applyPlan(plan.Entries)
	case eventTurnEnd:
		t.finishTurn()
	case eventError:
		if value, ok := data.(errorData); ok {
			t.pushNotice("error", value.Message)
		}
	case eventPolicyViolation:
		if value, ok := data.(policyViolationData); ok {
			t.pushNotice("error", policyNotice(value))
		}
	case eventBridgeReject:
		if value, ok := data.(bridgeRejectData); ok {
			t.pushNotice("error", value.Reason)
		}
	case eventAgentFallback:
		if value, ok := data.(agentFallbackData); ok {
			t.pushNotice("warning", agentNotice("agent fallback", value))
		}
	case eventAgentUnverified:
		if value, ok := data.(agentFallbackData); ok {
			t.pushNotice("warning", agentNotice("agent unverified", value))
		}
	case eventUINotify:
		if value, ok := data.(notifyData); ok {
			t.pushNotice(noticeLevel(value.Level), value.Message)
		}
	case eventStageUpdate:
		if value, ok := data.(stageUpdateData); ok && value.Name != "" {
			t.pushBanner(value.Name)
		}
	case eventVerdict:
		if value, ok := data.(verdictData); ok {
			t.pushNotice("info", shortLine(value.Stage, value.Verdict, value.Reason))
		}
	case eventOutputRejected:
		if value, ok := data.(outputRejectedData); ok {
			t.pushNotice("info", shortLine(value.Stage, "output rejected", strings.Join(value.Violations, ", ")))
		}
	case eventOutputAccepted:
		if value, ok := data.(outputAcceptedData); ok {
			t.pushNotice("info", shortLine(value.Stage, value.Outcome, value.Path))
		}
	case eventCheckFinished:
		if value, ok := data.(checkFinishedData); ok {
			t.pushNotice("info", fmt.Sprintf("checks: %d passed, %d failed, %d new", value.Passed, value.Failed, value.New))
		}
	default:
		return false
	}
	return true
}

func (t *transcript) applyPlan(entries []planEntryData) {
	items := t.chat.Items()
	for i := len(items) - 1; i >= 0; i-- {
		block, ok := items[i].(*blockItem)
		if !ok || block.block.kind != blockPlan || block.Final() {
			continue
		}
		block.SetPlan(entries)
		return
	}
	block := newBlockItem(t, transcriptBlock{kind: blockPlan, plan: entries, model: t.current})
	t.chat.Append(block)
}

func (t *transcript) restoreItem(saved savedBlock) list.Item {
	switch saved.Kind {
	case kindUser:
		return chat.NewUserItem(t.common, t.md, saved.Text)
	case kindBanner:
		return chat.NewBannerItem(t.common, t.md, saved.Text, saved.Model, t.primary, t.driver)
	case kindAssistant:
		return chat.NewAssistantItem(t.common, t.md, saved.Model).Restore(saved.Text)
	case kindThinking:
		return chat.NewThinkingItem(t.common, t.md, saved.Model).Restore(saved.Text)
	case kindTool:
		call := chat.ToolCall{}
		if saved.Tool != nil {
			call = *saved.Tool
		}
		return chat.NewToolItem(t.common, t.md, saved.Model, chat.ToolCall{}, false, time.Time{}).Restore(call)
	case kindPlan:
		return newBlockItem(t, transcriptBlock{kind: blockPlan, plan: append([]planEntryData(nil), saved.Plan...), model: saved.Model, final: true})
	case kindNotice:
		if strings.HasPrefix(saved.Text, "── Stage: ") {
			return chat.NewBannerItem(t.common, t.md, saved.Text, saved.Model, t.primary, t.driver)
		}
		return chat.NewNoticeItem(t.common, t.md, saved.Level, saved.Text, "")
	}
	return chat.NewNoticeItem(t.common, t.md, saved.Level, saved.Text, "")
}

func (t *transcript) restoreBlocks(blocks []savedBlock) {
	for _, saved := range blocks {
		t.chat.Append(t.restoreItem(saved))
	}
}

func (t *transcript) finishTurn() {
	t.chat.FinishTurn()
}

func (t *transcript) revealAll() {
	t.chat.RevealAll()
}

func (t *transcript) backlog() bool {
	return t.chat.Backlog()
}

func (t *transcript) tick() bool {
	return t.chat.Tick()
}

func (t *transcript) ready() bool {
	return t.chat.Len() > 0
}

func (t *transcript) commit() (string, []list.Item, bool) {
	text, items := t.chat.CommitReady(t.width)
	return text, items, items != nil
}

func (t *transcript) commitPrefix() (string, bool) {
	text, _, ok := t.commit()
	return text, ok && text != ""
}

func (t *transcript) commitAll() (string, []list.Item, bool) {
	return t.chat.CommitAll(t.width)
}

func (t *transcript) render() string {
	return t.chat.Render(t.width)
}

func (t *transcript) renderBlock(block *transcriptBlock, width int) string {
	if width <= 0 {
		width = 80
	}
	switch block.kind {
	case blockPlan:
		return t.renderPlan(block.plan)
	}
	return ""
}

func (t *transcript) renderPlan(entries []planEntryData) string {
	if len(entries) == 0 {
		return ""
	}
	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		icon := t.st.Base.Dim.Render("○")
		text := t.st.Base.Muted.Render(entry.Content)
		switch entry.Status {
		case "completed":
			icon = t.st.Base.Success.Render("✓")
		case "in_progress":
			icon = t.st.Base.Warning.Render("◐")
			text = t.st.Base.Text.Render(entry.Content)
		}
		lines = append(lines, icon+" "+text)
	}
	return strings.Join(lines, "\n")
}

func noticeLevel(level string) string {
	switch level {
	case "error":
		return "error"
	case "warning", "warn":
		return "warning"
	case "success":
		return "success"
	default:
		return "info"
	}
}

func agentNotice(label string, value agentFallbackData) string {
	text := label
	if value.Agent != "" {
		text += ": " + value.Agent
	}
	if value.Reason != "" {
		text += " — " + value.Reason
	}
	return text
}

func policyNotice(value policyViolationData) string {
	text := "policy violation"
	if title := chat.ToolTitle(value.ToolCall); title != "" {
		text += ": " + title
	}
	if value.Reason != "" {
		text += " — " + value.Reason
	}
	return text
}

func shortLine(stage, label, detail string) string {
	parts := make([]string, 0, 3)
	if stage != "" {
		parts = append(parts, stage)
	}
	if label != "" {
		parts = append(parts, label)
	}
	line := strings.Join(parts, ": ")
	if detail != "" {
		if line == "" {
			line = detail
		} else {
			line += " — " + detail
		}
	}
	return line
}
