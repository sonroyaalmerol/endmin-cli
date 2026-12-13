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
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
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

type blockState struct {
	model string
	kind  blockKind
	has   bool
}

type transcript struct {
	blocks  []transcriptBlock
	st      styles.Styles
	md      *common.Markdown
	width   int
	opts    renderOpts
	current string
	primary string
	driver  string
	state   blockState
}

func newTranscript(st styles.Styles) *transcript {
	return &transcript{st: st, md: common.NewMarkdown(st), width: 80}
}

func (t *transcript) setSize(width int) {
	if width > 0 {
		t.width = width
	}
}

func (t *transcript) setOptions(opts renderOpts) {
	t.opts = opts
}

func (t *transcript) setModelContext(current, primary, driver string) {
	t.current = current
	t.primary = primary
	t.driver = driver
}

func (t *transcript) empty() bool {
	return len(t.blocks) == 0
}

func (t *transcript) pushUser(text string) {
	t.finalizeOthers(blockUser)
	t.blocks = append(t.blocks, transcriptBlock{kind: blockUser, text: text, final: true})
}

func (t *transcript) pushNotice(level, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	t.finalizeOthers(blockNotice)
	t.blocks = append(t.blocks, transcriptBlock{kind: blockNotice, level: level, text: text, final: true})
}

func (t *transcript) pushBanner(name string) {
	if strings.TrimSpace(name) == "" {
		return
	}
	t.finalizeOthers(blockBanner)
	t.blocks = append(t.blocks, transcriptBlock{kind: blockBanner, text: "── Stage: " + name, model: t.current, final: true})
}

func (t *transcript) pushBlock(text, rendered string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	t.finalizeOthers(blockNotice)
	t.blocks = append(t.blocks, transcriptBlock{kind: blockNotice, text: text, render: rendered, final: true})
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
	last := len(t.blocks) - 1
	if last >= 0 && t.blocks[last].kind == kind && !t.blocks[last].final {
		t.blocks[last].text += text
		return
	}
	t.finalizeOthers(kind)
	t.blocks = append(t.blocks, transcriptBlock{kind: kind, text: text, model: t.current})
}

func (t *transcript) finalizeOthers(kind blockKind) {
	for i := range t.blocks {
		block := &t.blocks[i]
		if block.final || block.kind == kind {
			continue
		}
		if block.kind == blockTool && !toolTerminal(block.tool.Status) {
			continue
		}
		block.final = true
	}
}

func (t *transcript) applyTool(call toolCallData, at time.Time) {
	at = eventTime(at)
	if call.ToolCallID != "" {
		for i := len(t.blocks) - 1; i >= 0; i-- {
			block := &t.blocks[i]
			if block.kind != blockTool || block.tool.ToolCallID != call.ToolCallID {
				continue
			}
			mergeTool(&block.tool, call)
			t.stampTool(block, at)
			return
		}
	}
	if i := t.latestToolBlock(call.ToolCallID != ""); i >= 0 {
		block := &t.blocks[i]
		mergeTool(&block.tool, call)
		t.stampTool(block, at)
		return
	}
	t.finalizeOthers(blockTool)
	block := transcriptBlock{kind: blockTool, tool: call, model: t.current, started: at}
	t.stampTool(&block, at)
	t.blocks = append(t.blocks, block)
}

func (t *transcript) stampTool(block *transcriptBlock, at time.Time) {
	block.final = toolTerminal(block.tool.Status)
	if block.started.IsZero() {
		block.started = at
	}
	if block.final && block.ended.IsZero() {
		block.ended = at
	}
}

func eventTime(at time.Time) time.Time {
	if at.IsZero() {
		return time.Now()
	}
	return at
}

func (t *transcript) latestToolBlock(requireEmptyID bool) int {
	for i := len(t.blocks) - 1; i >= 0; i-- {
		block := &t.blocks[i]
		if block.kind != blockTool || block.final {
			continue
		}
		if requireEmptyID && block.tool.ToolCallID != "" {
			continue
		}
		return i
	}
	return -1
}

func (t *transcript) applyPlan(entries []planEntryData) {
	for i := len(t.blocks) - 1; i >= 0; i-- {
		block := &t.blocks[i]
		if block.kind == blockPlan && !block.final {
			block.plan = entries
			return
		}
	}
	t.finalizeOthers(blockPlan)
	t.blocks = append(t.blocks, transcriptBlock{kind: blockPlan, plan: entries, model: t.current})
}

func (t *transcript) finishTurn() {
	for i := range t.blocks {
		block := &t.blocks[i]
		if revealingKind(block.kind) {
			block.shown = len(block.text)
		}
		if block.final {
			continue
		}
		if block.kind == blockTool && !toolTerminal(block.tool.Status) {
			continue
		}
		block.final = true
	}
}

func (t *transcript) commitPrefix() (string, bool) {
	text, _, ok := t.commit()
	return text, ok && text != ""
}

func (t *transcript) commitAll() (string, []transcriptBlock, bool) {
	t.revealAll()
	for i := range t.blocks {
		t.blocks[i].final = true
	}
	return t.commit()
}

func (t *transcript) revealAll() {
	for i := range t.blocks {
		block := &t.blocks[i]
		if revealingKind(block.kind) {
			block.shown = len(block.text)
		}
	}
}

func (t *transcript) backlog() bool {
	for i := range t.blocks {
		block := &t.blocks[i]
		if revealingKind(block.kind) && block.shown < len(block.text) {
			return true
		}
	}
	return false
}

func (t *transcript) tick() bool {
	for i := range t.blocks {
		block := &t.blocks[i]
		if !revealingKind(block.kind) || block.shown >= len(block.text) {
			continue
		}
		remaining := utf8.RuneCountInString(block.text[block.shown:])
		block.advance(max(minRevealRunes, remaining/revealDivisor))
	}
	return t.backlog()
}

func (b *transcriptBlock) advance(n int) {
	for i := 0; i < n && b.shown < len(b.text); i++ {
		_, size := utf8.DecodeRuneInString(b.text[b.shown:])
		if size <= 0 {
			size = 1
		}
		b.shown += size
	}
}

func revealingKind(kind blockKind) bool {
	return kind == blockAssistant || kind == blockThinking
}

func (t *transcript) ready(block transcriptBlock) bool {
	if !block.final {
		return false
	}
	if revealingKind(block.kind) {
		return block.shown >= len(block.text)
	}
	return true
}

func (t *transcript) commit() (string, []transcriptBlock, bool) {
	count := 0
	for count < len(t.blocks) && t.ready(t.blocks[count]) {
		count++
	}
	if count == 0 {
		return "", nil, false
	}
	committed := append([]transcriptBlock(nil), t.blocks[:count]...)
	text, state := t.renderSequence(committed, t.width, t.opts, t.state)
	t.state = state
	t.blocks = append([]transcriptBlock(nil), t.blocks[count:]...)
	if text == "" {
		return "", committed, true
	}
	return text, committed, true
}

func (t *transcript) render() string {
	text, _ := t.renderSequence(t.blocks, t.width, t.opts, t.state)
	return text
}

func (t *transcript) renderSequence(blocks []transcriptBlock, width int, opts renderOpts, state blockState) (string, blockState) {
	rendered := make([]string, 0, len(blocks))
	for i := range blocks {
		label, next := t.blockLabel(&blocks[i], state)
		state = next
		text := t.renderBlock(&blocks[i], width, opts)
		if text == "" {
			continue
		}
		if label != "" {
			text = label + "\n" + text
		}
		rendered = append(rendered, text)
	}
	return strings.Join(rendered, "\n\n"), state
}

func (t *transcript) blockLabel(block *transcriptBlock, state blockState) (string, blockState) {
	label := ""
	switch block.kind {
	case blockUser, blockBanner:
		state.model = ""
		state.kind = block.kind
		state.has = true
		return label, state
	case blockNotice:
		state.kind = block.kind
		state.has = true
		return label, state
	case blockAssistant, blockThinking, blockTool, blockPlan:
		if block.model == "" {
			state.kind = block.kind
			state.has = true
			return label, state
		}
		broken := !state.has || state.kind == blockUser || state.kind == blockBanner || state.model != block.model
		if broken && t.primary != "" && block.model != t.primary {
			label = t.st.Base.Dim.Render("◆ " + common.ProviderModelLabel(block.model, t.driver))
		}
		state.model = block.model
		state.kind = block.kind
		state.has = true
	}
	return label, state
}

func (t *transcript) renderBlock(block *transcriptBlock, width int, opts renderOpts) string {
	if width <= 0 {
		width = 80
	}
	switch block.kind {
	case blockUser:
		body := t.md.Render(block.text, max(width-2, 1))
		return common.FillBlock(t.st.Chat.UserMessage.Render(body), t.st.Chat.UserMessage, width)
	case blockAssistant:
		return t.renderLiveMarkdown(block, width, opts)
	case blockThinking:
		if opts.hideThinking {
			return t.st.Chat.ThinkingText.Render("Thinking…")
		}
		text := t.visibleText(block)
		if strings.TrimSpace(text) == "" {
			return ""
		}
		return t.st.Chat.ThinkingText.Render(ansi.Wrap(strings.TrimRight(text, "\n"), max(width, 1), ""))
	case blockTool:
		return t.renderTool(*block, width, opts)
	case blockPlan:
		return t.renderPlan(block.plan)
	case blockNotice:
		if block.render != "" {
			return block.render
		}
		return t.renderNotice(block.level, block.text, width)
	case blockBanner:
		return t.renderBanner(block, width)
	}
	return ""
}

func (t *transcript) visibleText(block *transcriptBlock) string {
	if revealingKind(block.kind) && block.shown < len(block.text) {
		return block.text[:block.shown]
	}
	return block.text
}

func (t *transcript) renderLiveMarkdown(block *transcriptBlock, width int, opts renderOpts) string {
	text := t.visibleText(block)
	if text == "" {
		return ""
	}
	key := renderCacheKey(block, width, opts)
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

func (t *transcript) renderTool(block transcriptBlock, width int, opts renderOpts) string {
	call := block.tool
	header := t.toolIcon(block, opts.now) + " " + t.st.Tool.Title.Render(toolDisplayName(toolTitle(call)))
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
		if opts.expandTools {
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

func (t *transcript) renderBanner(block *transcriptBlock, width int) string {
	text := block.text
	if block.model != "" && t.primary != "" && block.model != t.primary {
		text += " · " + common.ProviderModelLabel(block.model, t.driver)
	}
	label := ansi.Truncate(text+" ", width, "")
	fill := strings.Repeat("─", max(width-ansi.StringWidth(label), 0))
	return t.st.Base.Accent.Render(label + fill)
}

func (t *transcript) renderNotice(level, text string, width int) string {
	marker := "• "
	style := t.st.Chat.NoticeInfo
	switch level {
	case "success":
		marker = "✓ "
		style = t.st.Base.Success
	case "warning":
		marker = "! "
		style = t.st.Chat.NoticeWarn
	case "error":
		marker = "✗ "
		style = t.st.Chat.NoticeError
	}
	body := max(width-ansi.StringWidth(marker), 1)
	lines := make([]string, 0, 4)
	for _, source := range strings.Split(text, "\n") {
		for _, line := range strings.Split(ansi.Wrap(source, body, ""), "\n") {
			if len(lines) == 0 {
				lines = append(lines, style.Render(marker+line))
				continue
			}
			lines = append(lines, style.Render("  "+line))
		}
	}
	return strings.Join(lines, "\n")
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
