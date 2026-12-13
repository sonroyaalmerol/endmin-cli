package tui

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/core"
)

const toolPreviewLines = 5

type blockKind int

const (
	blockUser blockKind = iota
	blockAssistant
	blockThinking
	blockTool
	blockPlan
	blockNotice
)

type transcriptBlock struct {
	kind   blockKind
	text   string
	level  string
	render string
	tool   toolCallData
	plan   []planEntryData
	final  bool
}

type renderOpts struct {
	expandTools  bool
	hideThinking bool
}

type transcript struct {
	blocks []transcriptBlock
	st     styles
	md     *markdown
	width  int
	opts   renderOpts
}

func newTranscript(st styles) *transcript {
	return &transcript{st: st, md: newMarkdown(st), width: 80}
}

func (t *transcript) setSize(width int) {
	if width > 0 {
		t.width = width
	}
}

func (t *transcript) setOptions(opts renderOpts) {
	t.opts = opts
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
		t.applyTool(call)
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
			t.pushNotice("info", "── Stage: "+value.Name+" ──")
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
	t.blocks = append(t.blocks, transcriptBlock{kind: kind, text: text})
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

func (t *transcript) applyTool(call toolCallData) {
	if call.ToolCallID != "" {
		for i := len(t.blocks) - 1; i >= 0; i-- {
			block := &t.blocks[i]
			if block.kind != blockTool || block.tool.ToolCallID != call.ToolCallID {
				continue
			}
			mergeTool(&block.tool, call)
			block.final = toolTerminal(block.tool.Status)
			return
		}
	}
	if i := t.latestToolBlock(call.ToolCallID != ""); i >= 0 {
		block := &t.blocks[i]
		mergeTool(&block.tool, call)
		block.final = toolTerminal(block.tool.Status)
		return
	}
	t.finalizeOthers(blockTool)
	t.blocks = append(t.blocks, transcriptBlock{kind: blockTool, tool: call, final: toolTerminal(call.Status)})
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
	t.blocks = append(t.blocks, transcriptBlock{kind: blockPlan, plan: entries})
}

func (t *transcript) finishTurn() {
	for i := range t.blocks {
		block := &t.blocks[i]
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
	for i := range t.blocks {
		t.blocks[i].final = true
	}
	return t.commit()
}

func (t *transcript) commit() (string, []transcriptBlock, bool) {
	count := 0
	for count < len(t.blocks) && t.blocks[count].final {
		count++
	}
	if count == 0 {
		return "", nil, false
	}
	committed := append([]transcriptBlock(nil), t.blocks[:count]...)
	rendered := make([]string, 0, count)
	for _, block := range committed {
		if text := t.renderBlock(block, t.width, t.opts); text != "" {
			rendered = append(rendered, text)
		}
	}
	t.blocks = append([]transcriptBlock(nil), t.blocks[count:]...)
	if len(rendered) == 0 {
		return "", committed, true
	}
	return strings.Join(rendered, "\n\n"), committed, true
}

func (t *transcript) render() string {
	rendered := make([]string, 0, len(t.blocks))
	for _, block := range t.blocks {
		if text := t.renderBlock(block, t.width, t.opts); text != "" {
			rendered = append(rendered, text)
		}
	}
	return strings.Join(rendered, "\n\n")
}

func (t *transcript) renderBlock(block transcriptBlock, width int, opts renderOpts) string {
	if width <= 0 {
		width = 80
	}
	switch block.kind {
	case blockUser:
		body := t.md.render(block.text, max(width-2, 1))
		return fillBlock(t.st.userMessage.Render(body), t.st.userMessage, width)
	case blockAssistant:
		return t.md.render(block.text, width)
	case blockThinking:
		if opts.hideThinking || strings.TrimSpace(block.text) == "" {
			return t.st.thinkingText.Render("Thinking…")
		}
		return t.st.thinkingText.Render(strings.TrimRight(block.text, "\n"))
	case blockTool:
		return t.renderTool(block.tool, width, opts.expandTools)
	case blockPlan:
		return t.renderPlan(block.plan)
	case blockNotice:
		if block.render != "" {
			return block.render
		}
		return t.renderNotice(block.level, block.text)
	}
	return ""
}

func (t *transcript) renderTool(call toolCallData, width int, expanded bool) string {
	panel := t.st.toolPending
	status := call.Status
	switch status {
	case acp.ToolStatusCompleted:
		panel = t.st.toolSuccess
	case acp.ToolStatusFailed:
		panel = t.st.toolError
	}
	header := toolStatusIcon(status, t.st) + " " + t.st.toolTitle.Render(toolTitle(call))
	body := toolBody(call)
	var content string
	if body == "" {
		content = header
	} else {
		lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
		rendered := make([]string, 0, len(lines)+1)
		limit := len(lines)
		if !expanded && limit > toolPreviewLines {
			limit = toolPreviewLines
		}
		for _, line := range lines[:limit] {
			rendered = append(rendered, t.st.toolOutput.Render(line))
		}
		if remaining := len(lines) - limit; remaining > 0 {
			rendered = append(rendered, t.st.dim.Render(fmt.Sprintf("… %d more lines (ctrl+o to expand)", remaining)))
		}
		content = header + "\n" + strings.Join(rendered, "\n")
	}
	return panel.Width(width).Render(content)
}

func (t *transcript) renderPlan(entries []planEntryData) string {
	if len(entries) == 0 {
		return ""
	}
	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		icon := t.st.dim.Render("○")
		text := t.st.muted.Render(entry.Content)
		switch entry.Status {
		case "completed":
			icon = t.st.success.Render("✓")
		case "in_progress":
			icon = t.st.warning.Render("◐")
			text = t.st.text.Render(entry.Content)
		}
		lines = append(lines, icon+" "+text)
	}
	return strings.Join(lines, "\n")
}

func (t *transcript) renderNotice(level, text string) string {
	marker := "• "
	style := t.st.noticeInfo
	switch level {
	case "success":
		marker = "✓ "
		style = t.st.success
	case "warning":
		marker = "! "
		style = t.st.noticeWarn
	case "error":
		marker = "✗ "
		style = t.st.noticeError
	}
	lines := strings.Split(text, "\n")
	for i := range lines {
		if i == 0 {
			lines[i] = style.Render(marker + lines[i])
			continue
		}
		lines[i] = style.Render("  " + lines[i])
	}
	return strings.Join(lines, "\n")
}

func toolStatusIcon(status string, st styles) string {
	switch status {
	case acp.ToolStatusCompleted:
		return st.success.Render("✓")
	case acp.ToolStatusFailed:
		return st.errorStyle.Render("✗")
	case acp.ToolStatusPending, acp.ToolStatusInProgress, "":
		return st.warning.Render("…")
	default:
		return st.muted.Render("•")
	}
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
