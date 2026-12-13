package tui

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/anim"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/chat"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/list"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

const (
	toolPreviewLines = 5
	liveRenderBytes  = 8 * 1024
	liveTailBytes    = 4 * 1024
	minRevealRunes   = 3
	revealDivisor    = 6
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

func (i *blockItem) Tool() chat.ToolCall {
	return i.block.tool
}

func (i *blockItem) Plan() []chat.PlanEntry {
	return i.block.plan
}

func (i *blockItem) Shown() int {
	return i.block.shown
}

func (i *blockItem) SetShown(shown int) {
	if i.block.shown == shown {
		return
	}
	i.block.shown = shown
	i.Bump()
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
	return !(i.block.kind == blockTool && !toolTerminal(i.block.tool.Status))
}

func (i *blockItem) AppendText(text string) {
	if text == "" {
		return
	}
	i.block.text += text
	i.Bump()
}

func (i *blockItem) SetPlan(entries []planEntryData) {
	i.block.plan = entries
	i.Bump()
}

func (i *blockItem) MergeTool(call toolCallData) {
	mergeTool(&i.block.tool, call)
	i.Bump()
}

func (i *blockItem) RevealAll() {
	if !revealingKind(i.block.kind) || i.block.shown == len(i.block.text) {
		return
	}
	i.block.shown = len(i.block.text)
	i.Bump()
}

func (i *blockItem) RevealTick() {
	if !revealingKind(i.block.kind) || i.block.shown >= len(i.block.text) {
		return
	}
	remaining := utf8.RuneCountInString(i.block.text[i.block.shown:])
	i.advance(max(minRevealRunes, remaining/revealDivisor))
}

func (i *blockItem) Revealed() bool {
	return !revealingKind(i.block.kind) || i.block.shown >= len(i.block.text)
}

func (i *blockItem) advance(n int) {
	if n <= 0 {
		return
	}
	for step := 0; step < n && i.block.shown < len(i.block.text); step++ {
		_, size := utf8.DecodeRuneInString(i.block.text[i.block.shown:])
		if size <= 0 {
			size = 1
		}
		i.block.shown += size
	}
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
		t.appendText(blockAssistant, chunk.Content.Text)
	case eventThoughtChunk:
		chunk, ok := data.(textChunkData)
		if !ok {
			return false
		}
		t.appendText(blockThinking, chunk.Content.Text)
	case eventToolCall, eventToolCallUpdate:
		call, ok := data.(toolCallData)
		if !ok {
			return false
		}
		t.applyTool(call, ev.Time)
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

func (t *transcript) appendText(kind blockKind, text string) {
	if text == "" {
		return
	}
	if last, ok := t.chat.Last().(*blockItem); ok && last.block.kind == kind && !last.Final() {
		last.AppendText(text)
		return
	}
	t.chat.Append(newBlockItem(t, transcriptBlock{kind: kind, text: text, model: t.current}))
}

func (t *transcript) applyTool(call toolCallData, at time.Time) {
	at = eventTime(at)
	if call.ToolCallID != "" {
		items := t.chat.Items()
		for i := len(items) - 1; i >= 0; i-- {
			block, ok := items[i].(*blockItem)
			if !ok || block.block.kind != blockTool || block.block.tool.ToolCallID != call.ToolCallID {
				continue
			}
			block.MergeTool(call)
			t.stampTool(block, at)
			return
		}
	}
	if block := t.latestToolBlock(call.ToolCallID != ""); block != nil {
		block.MergeTool(call)
		t.stampTool(block, at)
		return
	}
	block := newBlockItem(t, transcriptBlock{kind: blockTool, tool: call, model: t.current})
	t.stampTool(block, at)
	t.chat.Append(block)
}

func (t *transcript) stampTool(block *blockItem, at time.Time) {
	block.SetFinal(toolTerminal(block.block.tool.Status))
	if block.block.started.IsZero() {
		block.block.started = at
	}
	if block.Final() && block.block.ended.IsZero() {
		block.block.ended = at
	}
	block.Bump()
}

func eventTime(at time.Time) time.Time {
	if at.IsZero() {
		return time.Now()
	}
	return at
}

func (t *transcript) latestToolBlock(requireEmptyID bool) *blockItem {
	items := t.chat.Items()
	for i := len(items) - 1; i >= 0; i-- {
		block, ok := items[i].(*blockItem)
		if !ok || block.block.kind != blockTool || block.Final() {
			continue
		}
		if requireEmptyID && block.block.tool.ToolCallID != "" {
			continue
		}
		return block
	}
	return nil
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
		return newBlockItem(t, transcriptBlock{kind: blockAssistant, text: saved.Text, model: saved.Model, final: true, shown: len(saved.Text)})
	case kindThinking:
		return newBlockItem(t, transcriptBlock{kind: blockThinking, text: saved.Text, model: saved.Model, final: true, shown: len(saved.Text)})
	case kindTool:
		block := transcriptBlock{kind: blockTool, model: saved.Model, final: true}
		if saved.Tool != nil {
			block.tool = *saved.Tool
		}
		return newBlockItem(t, block)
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
	case blockAssistant:
		return t.renderLiveMarkdown(block, width)
	case blockThinking:
		return t.renderThinking(block, width)
	case blockTool:
		return t.renderTool(*block, width)
	case blockPlan:
		return t.renderPlan(block.plan)
	}
	return ""
}

func (t *transcript) renderThinking(block *transcriptBlock, width int) string {
	if t.opts.hideThinking {
		return t.st.Chat.ThinkingText.Render("Thinking…")
	}
	text := t.visibleText(block)
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return t.st.Chat.ThinkingText.Render(ansi.Wrap(strings.TrimRight(text, "\n"), max(width, 1), ""))
}

func (t *transcript) visibleText(block *transcriptBlock) string {
	if revealingKind(block.kind) && block.shown < len(block.text) {
		return block.text[:block.shown]
	}
	return block.text
}

func (t *transcript) renderLiveMarkdown(block *transcriptBlock, width int) string {
	text := t.visibleText(block)
	if text == "" {
		return ""
	}
	key := renderCacheKey(block, width, t.opts)
	if block.cache == key {
		return block.cached
	}
	var out string
	if !block.final && len(text) > liveRenderBytes {
		out = t.md.Render(liveTail(text), width)
	} else {
		out = t.md.Render(text, width)
	}
	block.cache = key
	block.cached = out
	return out
}

func renderCacheKey(block *transcriptBlock, width int, opts renderOpts) string {
	return fmt.Sprintf("%d:%d:%d:%t:%t:%t", block.shown, len(block.text), width, opts.expandTools, opts.hideThinking, block.final)
}

func liveTail(text string) string {
	if len(text) <= liveRenderBytes {
		return text
	}
	start := len(text) - liveTailBytes
	if boundary := paragraphBoundary(text, start); boundary >= 0 {
		start = boundary
	}
	return text[start:]
}

func paragraphBoundary(text string, start int) int {
	fence := false
	for i := 0; i < len(text); {
		end := strings.IndexByte(text[i:], '\n')
		if end < 0 {
			return -1
		}
		end += i
		if strings.HasPrefix(strings.TrimSpace(text[i:end]), "```") {
			fence = !fence
		}
		if !fence && end >= start && strings.TrimSpace(text[i:end]) == "" {
			return end + 1
		}
		i = end + 1
	}
	return -1
}

func (t *transcript) renderTool(block transcriptBlock, width int) string {
	call := block.tool
	header := t.toolIcon(block, t.opts.now) + " " + t.st.Tool.Title.Render(toolDisplayName(toolTitle(call)))
	if block.final && !block.started.IsZero() && block.ended.After(block.started) {
		header += t.st.Base.Dim.Render(fmt.Sprintf(" · %.1fs", block.ended.Sub(block.started).Seconds()))
	}
	lines := []string{header}
	if args := toolArgsLine(call.RawInput); args != "" {
		lines = append(lines, t.st.Tool.Args.Render(ansi.Truncate(args, max(width-4, 1), "…")))
	}
	if body := toolBody(call); body != "" {
		bodyStyle := t.st.Tool.Preview
		if call.Status == acp.ToolStatusFailed {
			bodyStyle = t.st.Base.Error
		}
		text := strings.TrimRight(body, "\n")
		var bodyLines []string
		remaining := 0
		if t.opts.expandTools {
			bodyLines = strings.Split(ansi.Wrap(text, max(width-4, 1), ""), "\n")
		} else {
			bodyLines = strings.Split(text, "\n")
			if len(bodyLines) > toolPreviewLines {
				remaining = len(bodyLines) - toolPreviewLines
				bodyLines = bodyLines[:toolPreviewLines]
			}
		}
		for _, line := range bodyLines {
			lines = append(lines, bodyStyle.Render("  "+ansi.Truncate(line, max(width-4, 1), "…")))
		}
		if remaining > 0 {
			lines = append(lines, t.st.Base.Dim.Render("  "+ansi.Truncate(fmt.Sprintf("… %d more lines (ctrl+o to expand)", remaining), max(width-4, 1), "…")))
		}
	}
	return common.FillBlock(t.st.Tool.Panel.Render(strings.Join(lines, "\n")), t.st.Tool.Panel, width)
}

func (t *transcript) toolIcon(block transcriptBlock, now time.Time) string {
	switch block.tool.Status {
	case acp.ToolStatusCompleted:
		return t.st.Base.Success.Render("✓")
	case acp.ToolStatusFailed:
		return t.st.Base.Error.Render("✗")
	default:
		return t.st.Base.Accent.Render(anim.Frame(now))
	}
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

func revealingKind(kind blockKind) bool {
	return kind == blockAssistant || kind == blockThinking
}

func toolTitle(call toolCallData) string {
	if call.Title != "" {
		return call.Title
	}
	title := call.Name
	if title == "" {
		title = call.Kind
	}
	if title == "" {
		title = "tool"
	}
	if len(call.Locations) > 0 && call.Locations[0].Path != "" {
		title += " " + call.Locations[0].Path
		if line := call.Locations[0].Line; line != nil {
			title += fmt.Sprintf(":%d", *line)
		}
	}
	return title
}

func toolBody(call toolCallData) string {
	parts := make([]string, 0, len(call.Content))
	for _, content := range call.Content {
		switch content.Type {
		case "diff":
			path := content.Path
			if path == "" {
				path = call.Title
			}
			if path != "" {
				parts = append(parts, path)
			}
			if content.NewText != "" {
				parts = append(parts, strings.TrimRight(content.NewText, "\n"))
			}
		default:
			if content.Content != nil && content.Content.Text != "" {
				parts = append(parts, content.Content.Text)
			}
		}
	}
	if len(parts) == 0 {
		if output := rawOutputText(call.RawOutput); output != "" {
			parts = append(parts, output)
		}
	}
	return strings.Join(parts, "\n")
}

func rawOutputText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return string(raw)
	}
	parts := make([]string, 0, 3)
	for _, key := range []string{"output", "stdout", "stderr", "text", "content"} {
		value, ok := payload[key].(string)
		if !ok || value == "" {
			continue
		}
		parts = appendUniquePart(parts, value)
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	pretty, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return string(raw)
	}
	return string(pretty)
}

func appendUniquePart(parts []string, value string) []string {
	for i, kept := range parts {
		if kept == value || strings.Contains(kept, value) {
			return parts
		}
		if strings.Contains(value, kept) {
			parts[i] = value
			return parts
		}
	}
	return append(parts, value)
}

func mergeTool(dst *toolCallData, src toolCallData) {
	if src.ToolCallID != "" {
		dst.ToolCallID = src.ToolCallID
	}
	if src.Title != "" {
		dst.Title = src.Title
	}
	if src.Name != "" {
		dst.Name = src.Name
	}
	if src.Kind != "" {
		dst.Kind = src.Kind
	}
	if src.Status != "" {
		dst.Status = src.Status
	}
	if len(src.Content) > 0 {
		dst.Content = src.Content
	}
	if len(src.Locations) > 0 {
		dst.Locations = src.Locations
	}
	if len(src.RawInput) > 0 {
		dst.RawInput = src.RawInput
	}
	if len(src.RawOutput) > 0 {
		dst.RawOutput = src.RawOutput
	}
}

func toolTerminal(status string) bool {
	return status == acp.ToolStatusCompleted || status == acp.ToolStatusFailed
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
	if title := toolTitle(value.ToolCall); title != "" {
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
