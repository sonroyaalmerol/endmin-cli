package tui

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
)

var (
	_ ListItem = (*UserItem)(nil)
	_ ListItem = (*NoticeItem)(nil)
	_ ListItem = (*BannerItem)(nil)
)

func testCommon() *Common {
	st := NewStyles()
	return &Common{Styles: &st}
}

type stubItem struct {
	*Versioned
	model    string
	role     GroupRole
	text     string
	final    bool
	revealed bool
	renders  int
}

func newStub(model string, role GroupRole, text string) *stubItem {
	return &stubItem{Versioned: &Versioned{}, model: model, role: role, text: text, final: true, revealed: true}
}

func (s *stubItem) Render(width int) string {
	s.renders++
	return s.text
}

func (s *stubItem) Model() string {
	return s.model
}

func (s *stubItem) GroupRole() GroupRole {
	return s.role
}

func (s *stubItem) Final() bool {
	return s.final
}

func (s *stubItem) SetFinal(value bool) {
	s.final = value
	s.Bump()
}

func (s *stubItem) CanFinalize() bool {
	return true
}

func (s *stubItem) RevealAll() {
	s.revealed = true
}

func (s *stubItem) RevealTick() {
	s.revealed = true
}

func (s *stubItem) Revealed() bool {
	return s.revealed
}

func TestNoticeRejectsBlankText(t *testing.T) {
	c := NewChat(testCommon())
	c.PushNotice("info", "   ")
	c.PushNote("  ", "styled")
	if !c.Empty() {
		t.Fatalf("items = %d, want none", c.Len())
	}
}

func TestPushAssistantRejectsBlankText(t *testing.T) {
	c := NewChat(testCommon())
	c.PushAssistant("")
	c.PushAssistant("   \n\t ")
	if !c.Empty() {
		t.Fatalf("items = %d, want none", c.Len())
	}
}

func TestCommitReadyStopsAtAnUnfinishedItem(t *testing.T) {
	c := NewChat(testCommon())
	c.PushUser("question")
	pending := newStub("", RoleMember, "pending")
	pending.final = false
	c.Append(pending)
	items := c.Settle()
	text := c.RenderSettled(80)
	if len(items) != 1 || text == "" {
		t.Fatalf("items = %d text = %q", len(items), text)
	}
	if c.Len() != 2 || c.Last() != pending {
		t.Fatalf("items = %d, want the pending item kept", c.Len())
	}
}

func TestLabelNotRepeatedAcrossCommits(t *testing.T) {
	c := NewChat(testCommon())
	c.SetModelContext("agent-high", "primary-model")
	c.Append(newStub("agent-high", RoleMember, "first part"))
	items := c.Settle()
	first := c.RenderSettled(120)
	if len(items) != 1 {
		t.Fatalf("items = %d", len(items))
	}
	c.Append(newStub("agent-high", RoleMember, "second part"))
	c.Settle()
	second := c.RenderSettled(120)
	if strings.Count(first, "◆") != 1 {
		t.Fatalf("first = %q", first)
	}
	if strings.Contains(second, "◆") {
		t.Fatalf("second repeated the label: %q", second)
	}
}

func TestSetOptionsInvalidatesCachedRenders(t *testing.T) {
	c := NewChat(testCommon())
	item := newStub("", RoleMember, "body")
	c.Append(item)
	c.Render(80)
	if item.renders != 1 {
		t.Fatalf("renders = %d, want 1", item.renders)
	}
	c.Render(80)
	if item.renders != 1 {
		t.Fatalf("renders = %d, want the memo hit", item.renders)
	}
	version := item.Version()
	c.SetOptions(true, true)
	if item.Version() == version {
		t.Fatal("SetOptions did not bump the item version")
	}
	c.Render(80)
	if item.renders != 2 {
		t.Fatalf("renders = %d, want the cache invalidated", item.renders)
	}
}

func TestRenderLiveClipsToTheBudget(t *testing.T) {
	c := NewChat(testCommon())
	for range 10 {
		c.PushNotice("info", "line")
	}
	view := c.RenderLive(80, 3)
	if rows := strings.Count(view, "\n") + 1; rows != 3 {
		t.Fatalf("rows = %d, want 3", rows)
	}
}

func TestTrimKeepsTheHeaderAndTheLimit(t *testing.T) {
	c := NewChat(testCommon())
	c.SetHeader("endmin dev")
	first := newStub("", RoleMember, "first block")
	c.Append(first)
	for range 4 {
		c.PushNotice("info", "notice")
	}
	c.Settle()
	c.RenderSettled(40)
	if got := c.Trim(3); got != 2 {
		t.Fatalf("trim = %d, want 2", got)
	}
	items := c.Items()
	if len(items) != 4 {
		t.Fatalf("items = %d, want the header plus 3", len(items))
	}
	if _, ok := items[0].(*HeaderItem); !ok {
		t.Fatalf("items[0] = %T, want the header", items[0])
	}
	for _, item := range items {
		if item == first {
			t.Fatal("the oldest block survived the trim")
		}
	}
	if got := c.Trim(3); got != 0 {
		t.Fatalf("trim = %d, want 0 at the limit", got)
	}
	if got := c.Trim(0); got != 0 {
		t.Fatalf("trim(0) = %d, want 0", got)
	}
}

func TestTrimKeepsUnrenderedItems(t *testing.T) {
	c := NewChat(testCommon())
	for range 4 {
		c.PushNotice("info", "settled but unrendered")
	}
	c.Settle()
	if got := c.Trim(1); got != 0 {
		t.Fatalf("trim = %d, want the unrendered blocks kept", got)
	}
	if c.Len() != 4 {
		t.Fatalf("items = %d", c.Len())
	}
}

func TestTrimEvictsTheBlockCache(t *testing.T) {
	c := NewChat(testCommon())
	first := newStub("", RoleMember, "first block")
	second := newStub("", RoleMember, "second block")
	c.Append(first)
	c.Append(second)
	c.Settle()
	c.RenderSettled(40)
	c.Render(40)
	if len(c.blocks) != 2 {
		t.Fatalf("blocks = %d", len(c.blocks))
	}
	if got := c.Trim(1); got != 1 {
		t.Fatalf("trim = %d, want 1", got)
	}
	if _, ok := c.blocks[first]; ok {
		t.Fatal("the dropped block stayed cached")
	}
	if _, ok := c.blocks[second]; !ok {
		t.Fatal("the kept block lost its cache")
	}
	if c.rendered != 1 || c.settled != 1 {
		t.Fatalf("settled = %d rendered = %d", c.settled, c.rendered)
	}
	if view := plain(c.Render(40)); !strings.Contains(view, "second block") || strings.Contains(view, "first block") {
		t.Fatalf("render = %q", view)
	}
}

func plain(text string) string {
	return ansi.Strip(text)
}

func TestRenderViewSeparatesBlocksAndReportsSpans(t *testing.T) {
	c := NewChat(testCommon())
	c.PushNotice("info", "first block")
	c.PushNotice("info", "second block")
	view, spans, total := c.RenderView(40, 0, 100)
	rows := strings.Split(view, "\n")
	if len(rows) != total {
		t.Fatalf("rows = %d, total = %d", len(rows), total)
	}
	if len(spans) != 2 {
		t.Fatalf("spans = %#v", spans)
	}
	if spans[1].Start != spans[0].End+1 {
		t.Fatalf("span gap = %#v", spans)
	}
	if rows[spans[0].End] != "" {
		t.Fatalf("gap row = %q, want blank", rows[spans[0].End])
	}
	clipped, _, _ := c.RenderView(40, spans[1].Start, 1)
	if got := strings.Split(clipped, "\n"); len(got) != 1 || !strings.Contains(plain(clipped), "second block") {
		t.Fatalf("clipped = %q", clipped)
	}
}

func TestSettleNeverDropsItems(t *testing.T) {
	c := NewChat(testCommon())
	c.PushUser("first")
	first := c.Settle()
	if len(first) != 1 || c.Len() != 1 {
		t.Fatalf("first = %d items = %d", len(first), c.Len())
	}
	c.PushUser("second")
	second := c.Settle()
	if len(second) != 1 || c.Len() != 2 {
		t.Fatalf("second = %d items = %d", len(second), c.Len())
	}
	if len(c.Settle()) != 0 {
		t.Fatal("settle repeated a settled item")
	}
	if c.Len() != 2 {
		t.Fatalf("items = %d, want both kept", c.Len())
	}
}

func TestRowCacheReusesUnchangedBlocks(t *testing.T) {
	c := NewChat(testCommon())
	first := newStub("", RoleMember, "first block")
	second := newStub("", RoleMember, "second block")
	c.Append(first)
	c.Append(second)
	one, oneSpans, _ := c.rowSpans(40)
	if len(oneSpans) != 2 {
		t.Fatalf("spans = %#v", oneSpans)
	}
	firstRows := reflect.ValueOf(c.blocks[first].rows).Pointer()
	secondVersion := c.blocks[second].version
	two, _, _ := c.rowSpans(40)
	if reflect.ValueOf(two).Pointer() != reflect.ValueOf(one).Pointer() {
		t.Fatal("an unchanged transcript rebuilt its rows")
	}
	if got := c.Render(40); got != strings.Join(one, "\n") {
		t.Fatalf("render = %q", got)
	}
	second.Bump()
	three, _, _ := c.rowSpans(40)
	if reflect.ValueOf(c.blocks[first].rows).Pointer() != firstRows {
		t.Fatal("one item's bump rebuilt another item's block")
	}
	if c.blocks[second].version == secondVersion {
		t.Fatal("the bumped block kept its cached rows")
	}
	if strings.Join(three, "\n") != strings.Join(one, "\n") {
		t.Fatal("the bump changed the rendered rows")
	}
	c.Clear()
	if len(c.blocks) != 0 {
		t.Fatalf("blocks after clear = %d", len(c.blocks))
	}
}

var (
	_ ListItem = (*AssistantItem)(nil)
	_ ListItem = (*ThinkingItem)(nil)
)

func TestAssistantItemCacheKeyedByVersion(t *testing.T) {
	c := NewChat(testCommon())
	c.AppendAssistant("cached text")
	c.RevealAll()
	item := c.Items()[0].(*AssistantItem)
	item.Render(80)
	item.cache.text = "sentinel"
	if got := item.Render(80); got != "sentinel" {
		t.Fatalf("render = %q, want the cached value", got)
	}
	item.SetShown(1)
	item.Render(80)
	if item.cache.text == "sentinel" {
		t.Fatal("the cache survived a reveal change")
	}
}

func stripped(s string) string {
	return ansi.Strip(s)
}

func messageChunk(text string) core.Event {
	return core.Event{Type: eventMessageChunk, Data: agent.TextChunk{Content: acp.TextBlock(text)}}
}

func thoughtChunk(text string) core.Event {
	return core.Event{Type: eventThoughtChunk, Data: agent.TextChunk{Content: acp.TextBlock(text)}}
}

func toolEvent(call acp.ToolCallUpdate) core.Event {
	return core.Event{Type: eventToolCall, Data: call}
}

func toolUpdate(call acp.ToolCallUpdate) core.Event {
	return core.Event{Type: eventToolCallUpdate, Data: call}
}

type renderOpts struct {
	expandTools  bool
	hideThinking bool
	now          time.Time
}

type testChat struct {
	*Chat
	width int
	ctx   restoreContext
}

func newTestCommon() *Common {
	st := newStyles()
	return &Common{Styles: &st}
}

func newTestTranscript() *testChat {
	shared := newTestCommon()
	return &testChat{
		Chat:  NewChat(shared),
		width: 80,
		ctx:   restoreContext{common: shared, md: NewMarkdown(*shared.Styles)},
	}
}

func (t *testChat) setSize(width int) {
	t.width = width
}

func (t *testChat) setOptions(opts renderOpts) {
	t.Chat.SetOptions(opts.expandTools, opts.hideThinking)
	t.Chat.SetNow(opts.now)
}

func (t *testChat) setModelContext(current, primary string) {
	t.Chat.SetModelContext(current, primary)
	t.ctx.primary = primary
}

func (t *testChat) apply(ev core.Event) bool {
	return applyEvent(t.Chat, ev)
}

func (t *testChat) render() string {
	return t.Chat.Render(t.width)
}

func (t *testChat) commit() (string, []ListItem, bool) {
	items := t.Chat.Settle()
	if items == nil {
		return "", nil, false
	}
	return t.Chat.RenderSettled(t.width), items, true
}

func (t *testChat) commitPrefix() (string, bool) {
	text, _, ok := t.commit()
	return text, ok && text != ""
}

func (t *testChat) commitAll() (string, []ListItem, bool) {
	items := t.Chat.SettleAll()
	if items == nil {
		return "", nil, false
	}
	return t.Chat.RenderSettled(t.width), items, true
}

func (t *testChat) pushNotice(level, text string) {
	t.Chat.PushNotice(level, text)
}

func (t *testChat) pushBanner(name string) {
	t.Chat.PushBanner(name)
}

func (t *testChat) restoreItem(saved savedBlock) ListItem {
	return t.ctx.item(saved)
}

func (t *testChat) tick() bool {
	return t.Chat.Tick()
}

func (t *testChat) revealAll() {
	t.Chat.RevealAll()
}

func (t *testChat) finishTurn() {
	t.Chat.FinishTurn()
}

func (t *testChat) len() int {
	return t.Chat.Len()
}

func (t *testChat) items() []ListItem {
	return t.Chat.Items()
}

func TestTranscriptCommitsOnlyPrefix(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "a", Title: "first", Status: acp.ToolStatusPending}))
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "b", Title: "second", Status: acp.ToolStatusPending}))
	tr.apply(toolUpdate(acp.ToolCallUpdate{ToolCallID: "b", Status: acp.ToolStatusCompleted}))

	if committed, ok := tr.commitPrefix(); ok {
		t.Fatalf("committed out of order: %q", stripped(committed))
	}
	if tr.len() != 2 {
		t.Fatalf("items = %d, want 2", tr.len())
	}

	tr.apply(toolUpdate(acp.ToolCallUpdate{ToolCallID: "a", Status: acp.ToolStatusCompleted}))
	committed, ok := tr.commitPrefix()
	if !ok {
		t.Fatal("expected the finalized prefix")
	}
	text := stripped(committed)
	first := strings.Index(text, "first")
	second := strings.Index(text, "second")
	if first < 0 || second < 0 {
		t.Fatalf("committed = %q", text)
	}
	if first > second {
		t.Fatalf("order flipped: %q", text)
	}
}

func TestTranscriptToolCollapseAndExpansion(t *testing.T) {
	lines := make([]string, 0, 10)
	for i := 1; i <= 10; i++ {
		lines = append(lines, fmt.Sprintf("line-%d", i))
	}
	raw, err := json.Marshal(strings.Join(lines, "\n"))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "1", Title: "run", Status: acp.ToolStatusCompleted, RawOutput: raw}))

	collapsed := stripped(tr.render())
	if !strings.Contains(collapsed, "… 5 more lines (click or ctrl+o)") {
		t.Fatalf("collapsed = %q", collapsed)
	}
	if !strings.Contains(collapsed, "line-1") || !strings.Contains(collapsed, "line-5") {
		t.Fatalf("collapsed missing preview: %q", collapsed)
	}
	if strings.Contains(collapsed, "line-6") {
		t.Fatalf("collapsed showed the full output: %q", collapsed)
	}

	tr.setOptions(renderOpts{expandTools: true})
	expanded := stripped(tr.render())
	if strings.Contains(expanded, "more lines") {
		t.Fatalf("expanded kept the hint: %q", expanded)
	}
	for _, want := range []string{"line-1", "line-2", "line-3", "line-4", "line-5", "line-6", "line-7", "line-8", "line-9", "line-10"} {
		if !strings.Contains(expanded, want) {
			t.Fatalf("expanded missing %s: %q", want, expanded)
		}
	}
}

func TestBannerPersists(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(core.Event{Type: eventStageUpdate, Data: map[string]any{"stage": 2, "name": "Implement"}})
	saved := savedFromItem(tr.items()[0])
	if saved.Kind != kindBanner {
		t.Fatalf("kind = %q", saved.Kind)
	}
	if restored := tr.restoreItem(saved); itemKind(restored) != kindBanner {
		t.Fatalf("restored kind = %q", itemKind(restored))
	}
	legacy := tr.restoreItem(savedBlock{Kind: kindNotice, Text: "── Stage: Legacy"})
	if itemKind(legacy) != kindBanner {
		t.Fatalf("legacy stage notice restored as %q", itemKind(legacy))
	}
}

func TestTranscriptRawOutputPartsDeduped(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"output": "same text", "stdout": "same text"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "1", Title: "read", Status: acp.ToolStatusCompleted, RawOutput: raw}))
	got := stripped(tr.render())
	if count := strings.Count(got, "same text"); count != 1 {
		t.Fatalf("body rendered %d times: %q", count, got)
	}
}

func TestTranscriptToolIDLessStartThenUpdate(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"output": "the result"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{Title: "Run mcp_workflow_workflow_read", Status: acp.ToolStatusPending}))
	tr.apply(toolUpdate(acp.ToolCallUpdate{ToolCallID: "t1", Status: acp.ToolStatusCompleted, RawOutput: raw}))
	if tr.len() != 1 {
		t.Fatalf("items = %d, want 1", tr.len())
	}
	if toolID(tr.items()[0]) != "t1" {
		t.Fatalf("adopted id = %q", toolID(tr.items()[0]))
	}
	if count := strings.Count(stripped(tr.render()), "the result"); count != 1 {
		t.Fatalf("body rendered %d times", count)
	}
}

func TestTranscriptCommitAllFlushesReveal(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(messageChunk("flushed text"))
	committed, _, ok := tr.commitAll()
	if !ok || !strings.Contains(stripped(committed), "flushed text") {
		t.Fatalf("committed = %q, ok = %v", stripped(committed), ok)
	}
}

func BenchmarkLiveRender8K(b *testing.B) {
	tr := newTestTranscript()
	tr.setSize(120)
	var builder strings.Builder
	for i := 0; i < 220; i++ {
		fmt.Fprintf(&builder, "## Section %d\n\nSome markdown body with **bold** and `code` in paragraph %d.\n\n", i, i)
	}
	text := builder.String()
	tr.apply(messageChunk(text))
	tr.revealAll()
	item := tr.items()[0]
	setFinal(item, false)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		setShown(item, len(text)-(i%100)*10)
		tr.render()
	}
}

func TestTranscriptUnknownPrimaryHasNoLabel(t *testing.T) {
	tr := newTestTranscript()
	tr.setModelContext("antigravity/gemini-4-neon-high", "")
	tr.apply(messageChunk("answer"))
	tr.revealAll()
	if text := stripped(tr.render()); strings.Contains(text, "◆") {
		t.Fatalf("unlabelled model was labelled: %q", text)
	}
}

func TestTranscriptGroupSplitAcrossCommitsLabelsOnce(t *testing.T) {
	tr := newTestTranscript()
	tr.setModelContext("antigravity/gemini-4-neon-high", "antigravity/gemini-4-neon-medium")
	tr.apply(thoughtChunk("first part"))
	tr.apply(messageChunk("second part"))
	tr.revealAll()
	tr.finishTurn()
	first, ok := tr.commitPrefix()
	if !ok {
		t.Fatal("expected the first block to commit")
	}
	tr.apply(messageChunk("third part"))
	tr.revealAll()
	tr.finishTurn()
	second, ok := tr.commitPrefix()
	if !ok {
		t.Fatal("expected the continued block to commit")
	}
	combined := stripped(first + "\n" + second)
	if count := strings.Count(combined, "◆ (antigravity) gemini-4-neon-high"); count != 1 {
		t.Fatalf("label count = %d, want 1 in %q", count, combined)
	}
}

func TestTranscriptBannerStartsLabelGroup(t *testing.T) {
	tr := newTestTranscript()
	tr.setModelContext("antigravity/gemini-4-neon-high", "antigravity/gemini-4-neon-medium")
	tr.apply(messageChunk("before"))
	tr.apply(core.Event{Type: eventStageUpdate, Data: stageUpdateData{Name: "research"}})
	tr.apply(messageChunk("after"))
	tr.revealAll()
	if count := strings.Count(stripped(tr.render()), "◆ (antigravity) gemini-4-neon-high"); count != 2 {
		t.Fatalf("label count = %d, want 2", count)
	}
}

func setFinal(item ListItem, value bool) {
	if final, ok := item.(Finalizable); ok {
		final.SetFinal(value)
	}
}

func setShown(item ListItem, shown int) {
	if shower, ok := item.(interface{ SetShown(int) }); ok {
		shower.SetShown(shown)
	}
}

func toolID(item ListItem) string {
	if accessor, ok := item.(itemToolAccessor); ok {
		return accessor.Tool().ToolCallID
	}
	return ""
}

func TestTranscriptDoesNotCommitUnrevealedText(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(messageChunk("hello world"))
	setFinal(tr.items()[0], true)
	if _, _, ok := tr.commit(); ok {
		t.Fatal("an unrevealed final item should not commit")
	}
	if tr.len() != 1 {
		t.Fatalf("items = %d, want 1", tr.len())
	}
	tr.revealAll()
	committed, ok := tr.commitPrefix()
	if !ok || !strings.Contains(stripped(committed), "hello world") {
		t.Fatalf("committed = %q, ok = %v", stripped(committed), ok)
	}
}

// A message rendered a paragraph at a time while it streams reads the same
// as the whole message rendered once at the end.
func TestLiveRenderMatchesTheFinalRender(t *testing.T) {
	text := "# Plan\n\nFirst we **read** the code.\n\n- one\n- two\n\n```go\nfunc main() {\n\n\tprintln(1)\n}\n```\n\nThen `test` it.\n\n## Done\n\nAll good."
	live := newTestTranscript()
	live.setSize(80)
	live.apply(messageChunk(text))
	live.revealAll()
	whole := newTestTranscript()
	whole.setSize(80)
	whole.apply(messageChunk(text))
	whole.revealAll()
	whole.finishTurn()
	norm := func(s string) string {
		var lines []string
		for _, line := range strings.Split(stripped(s), "\n") {
			if line = strings.TrimRight(line, " "); line != "" {
				lines = append(lines, line)
			}
		}
		return strings.Join(lines, "\n")
	}
	if got, want := norm(live.render()), norm(whole.render()); got != want {
		t.Fatalf("live:\n%s\n\nfinal:\n%s", got, want)
	}
}

// BenchmarkStream8K is a message streaming in: each frame the text grows by
// a chunk, as it does from a model, up to 8 KiB, then starts over.
func BenchmarkStream8K(b *testing.B) {
	var builder strings.Builder
	for i := 0; builder.Len() < 8<<10; i++ {
		fmt.Fprintf(&builder, "## Section %d\n\nSome markdown body with **bold** and `code` in paragraph %d.\n\n", i, i)
	}
	text := builder.String()
	const chunk = 48
	frames := len(text) / chunk
	b.ReportAllocs()
	b.ResetTimer()
	var tr *testChat
	var item ListItem
	for i := 0; i < b.N; i++ {
		frame := i % frames
		if frame == 0 {
			b.StopTimer()
			tr = newTestTranscript()
			tr.setSize(120)
			tr.apply(messageChunk(text[:chunk]))
			tr.revealAll()
			item = tr.items()[0]
			setFinal(item, false)
			b.StartTimer()
			continue
		}
		tr.apply(messageChunk(text[frame*chunk : (frame+1)*chunk]))
		tr.revealAll()
		tr.render()
	}
}

// BenchmarkChunkEvent is the work one streamed token costs the UI before it
// is drawn: the event's decoding and its application to the transcript.
func BenchmarkChunkEvent(b *testing.B) {
	m, _, _ := newTestApp(b)
	ev := messageChunk("token ")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.ui.handleEvent(ev)
	}
}

// BenchmarkFrame is one whole frame of the UI while a message streams in:
// the token arrives and the screen is drawn.
func BenchmarkFrame(b *testing.B) {
	var builder strings.Builder
	for i := 0; builder.Len() < 8<<10; i++ {
		fmt.Fprintf(&builder, "## Section %d\n\nSome markdown body with **bold** and `code` in paragraph %d.\n\n", i, i)
	}
	text := builder.String()
	const chunk = 48
	frames := len(text) / chunk
	m, _, _ := newTestApp(b)
	m.ui.resize(120)
	m.ui.height = 40
	m.ui.relayout()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		frame := i % frames
		if frame == 0 {
			b.StopTimer()
			m.ui.tr.FinishTurn()
			m.ui.commitCmd()
			b.StartTimer()
		}
		m.ui.handleEvent(messageChunk(text[frame*chunk : (frame+1)*chunk]))
		m.ui.tr.RevealAll()
		_ = m.View()
	}
}
