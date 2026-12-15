package tui

import (
	"charm.land/lipgloss/v2"
	"encoding/json"
	"fmt"
	"github.com/charmbracelet/x/ansi"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"reflect"
	"strings"
	"testing"
	"time"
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

func TestUserItemRendersMessageBox(t *testing.T) {
	c := NewChat(testCommon())
	c.PushUser("hello **world**")
	items := c.Items()
	if len(items) != 1 {
		t.Fatalf("items = %d", len(items))
	}
	user, ok := items[0].(*UserItem)
	if !ok || user.Kind() != "user" {
		t.Fatalf("item = %T", items[0])
	}
	text := items[0].Render(60)
	if !strings.Contains(text, "hello") {
		t.Fatalf("render = %q", text)
	}
}

func TestNoticeLevelMarkers(t *testing.T) {
	c := NewChat(testCommon())
	c.PushNotice("info", "one")
	c.PushNotice("success", "two")
	c.PushNotice("warning", "three")
	c.PushNotice("error", "four")
	view := plain(c.Render(80))
	for _, want := range []string{"• one", "✓ two", "! three", "✗ four"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}
}

func TestChatNoticeContinuationIndent(t *testing.T) {
	c := NewChat(testCommon())
	c.PushNotice("info", "first\nsecond")
	if view := plain(c.Render(80)); !strings.Contains(view, " • first\n   second") {
		t.Fatalf("view = %q", view)
	}
}

func TestNoticeRejectsBlankText(t *testing.T) {
	c := NewChat(testCommon())
	c.PushNotice("info", "   ")
	c.PushNote("  ", "styled")
	if !c.Empty() {
		t.Fatalf("items = %d, want none", c.Len())
	}
}

func TestPushNoteKeepsRenderedText(t *testing.T) {
	c := NewChat(testCommon())
	c.PushNote("plain", "styled")
	if got := c.Render(80); got != " styled" {
		t.Fatalf("render = %q", got)
	}
}

func TestBannerCarriesStageModel(t *testing.T) {
	c := NewChat(testCommon())
	c.SetModelContext("antigravity/gemini-4-neon-high", "antigravity/gemini-4-neon-medium")
	c.PushBanner("research")
	if view := c.Render(120); !strings.Contains(view, "── Stage: research · (antigravity) gemini-4-neon-high ") {
		t.Fatalf("view = %q", view)
	}
}

func TestBannerDropsTheLabelForThePrimaryModel(t *testing.T) {
	c := NewChat(testCommon())
	c.SetModelContext("antigravity/gemini-4-neon-medium", "antigravity/gemini-4-neon-medium")
	c.PushBanner("research")
	view := plain(c.Render(120))
	if strings.Contains(view, "·") {
		t.Fatalf("view = %q", view)
	}
}

func TestBannerReactsToModelContextChanges(t *testing.T) {
	c := NewChat(testCommon())
	c.SetModelContext("antigravity/gemini-4-neon-high", "antigravity/gemini-4-neon-medium")
	c.PushBanner("research")
	if !strings.Contains(c.Render(120), "(antigravity)") {
		t.Fatal("the banner lost the provider")
	}
	c.SetModelContext("antigravity/gemini-4-neon-high", "")
	if strings.Contains(c.Render(120), "(antigravity)") {
		t.Fatal("the banner kept the provider after the context reset")
	}
}

func TestPushUserCommitsImmediately(t *testing.T) {
	c := NewChat(testCommon())
	c.PushUser("hello")
	items := c.Settle()
	text := c.RenderSettled(80)
	if len(items) != 1 || text == "" {
		t.Fatalf("items = %d text = %q", len(items), text)
	}
	if c.Empty() {
		t.Fatal("the settled item was dropped")
	}
}

func TestPushAssistantCommitsImmediately(t *testing.T) {
	c := NewChat(testCommon())
	c.PushAssistant("the handoff")
	single := c.Items()[0].(*AssistantItem)
	if !single.Final() || !single.Revealed() {
		t.Fatalf("final = %v revealed = %v", single.Final(), single.Revealed())
	}
	if c.Backlog() {
		t.Fatal("a pushed assistant block should not queue a reveal")
	}
	items := c.Settle()
	if len(items) != 1 || items[0] != single {
		t.Fatalf("items = %#v", items)
	}
	if text := plain(c.RenderSettled(80)); !strings.Contains(text, "the handoff") {
		t.Fatalf("settled = %q", text)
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

func TestPushAssistantFinalizesTheStreamingItem(t *testing.T) {
	c := NewChat(testCommon())
	c.AppendAssistant("streamed so far")
	streaming := c.Items()[0].(*AssistantItem)
	c.PushAssistant("the handoff")
	if !streaming.Final() {
		t.Fatal("the pushed block should finalize the streamed one")
	}
	if c.Len() != 2 || c.Last() == streaming {
		t.Fatalf("items = %d", c.Len())
	}
	if !chatItemFinal(c.Items()[1]) {
		t.Fatal("the pushed block stayed open")
	}
}

func TestPushAssistantRendersMarkdownAndReflows(t *testing.T) {
	c := NewChat(testCommon())
	text := strings.Repeat("handoff body ", 20)
	c.PushAssistant("## Findings\n\n" + text)
	wide := plain(c.Render(120))
	if !strings.Contains(wide, "Findings") || !strings.Contains(wide, "handoff body") {
		t.Fatalf("render = %q", wide)
	}
	narrow := plain(c.Render(40))
	if ansi.StringWidth(strings.Split(wide, "\n")[0]) > 120 {
		t.Fatalf("wide render overflowed: %q", wide)
	}
	for line := range strings.SplitSeq(narrow, "\n") {
		if got := ansi.StringWidth(line); got > 40 {
			t.Fatalf("narrow line = %d: %q", got, line)
		}
	}
	if chatRowsOf(narrow) <= chatRowsOf(wide) {
		t.Fatalf("narrow rows = %d, wide rows = %d", chatRowsOf(narrow), chatRowsOf(wide))
	}
}

func chatRowsOf(text string) int {
	return strings.Count(text, "\n") + 1
}

func TestPushAssistantCarriesTheCurrentModel(t *testing.T) {
	c := NewChat(testCommon())
	c.SetModelContext("antigravity/gemini-4-neon-high", "")
	c.PushAssistant("the handoff")
	if got := c.Items()[0].(*AssistantItem).Model(); got != "antigravity/gemini-4-neon-high" {
		t.Fatalf("model = %q", got)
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

func TestLabelOnlyForNonPrimaryModels(t *testing.T) {
	c := NewChat(testCommon())
	c.SetModelContext("agent-high", "primary-model")
	c.PushUser("question")
	c.Append(newStub("agent-high", RoleMember, "answer"))
	view := plain(c.Render(120))
	if strings.Count(view, "◆") != 1 {
		t.Fatalf("label count = %d in %q", strings.Count(view, "◆"), view)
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

func TestLabelRepeatsAfterResetItems(t *testing.T) {
	c := NewChat(testCommon())
	c.SetModelContext("agent-high", "primary-model")
	c.Append(newStub("agent-high", RoleMember, "before"))
	c.PushBanner("research")
	c.Append(newStub("agent-high", RoleMember, "after"))
	if count := strings.Count(plain(c.Render(120)), "◆"); count != 2 {
		t.Fatalf("label count = %d", count)
	}
}

func TestLabelSkippedWithoutPrimaryModel(t *testing.T) {
	c := NewChat(testCommon())
	c.SetModelContext("agent-high", "")
	c.Append(newStub("agent-high", RoleMember, "answer"))
	if strings.Contains(plain(c.Render(120)), "◆") {
		t.Fatal("an unknown primary model labelled the group")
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

func TestFinishTurnRevealsAndFinalizes(t *testing.T) {
	c := NewChat(testCommon())
	item := newStub("", RoleMember, "body")
	item.final = false
	item.revealed = false
	c.Append(item)
	c.FinishTurn()
	if !item.revealed || !item.final {
		t.Fatalf("revealed = %v final = %v", item.revealed, item.final)
	}
}

func TestTickReportsBacklog(t *testing.T) {
	c := NewChat(testCommon())
	item := newStub("", RoleMember, "body")
	item.revealed = false
	c.Append(item)
	if !c.Backlog() {
		t.Fatal("an unrevealed item should keep the backlog")
	}
	if c.Tick() {
		t.Fatal("the backlog should drain after the tick")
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

func TestClearResetsTheLabelState(t *testing.T) {
	c := NewChat(testCommon())
	c.SetModelContext("agent-high", "primary-model")
	c.Append(newStub("agent-high", RoleMember, "answer"))
	c.Settle()
	c.RenderSettled(120)
	c.Clear()
	c.Append(newStub("agent-high", RoleMember, "answer"))
	if strings.Count(plain(c.Render(120)), "◆") != 1 {
		t.Fatal("the label state survived Clear")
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

func TestTrimKeepsLiveItems(t *testing.T) {
	c := NewChat(testCommon())
	for range 3 {
		c.PushNotice("info", "settled")
	}
	c.Settle()
	c.RenderSettled(40)
	live := newStub("", RoleMember, "live")
	live.final = false
	c.Append(live)
	if got := c.Trim(1); got != 3 {
		t.Fatalf("trim = %d, want the 3 settled blocks", got)
	}
	items := c.Items()
	if len(items) != 1 || items[0] != live {
		t.Fatalf("items = %v, want the live item kept", items)
	}
	if c.rendered != 0 || c.settled > 1 {
		t.Fatalf("settled = %d rendered = %d", c.settled, c.rendered)
	}
	if got := c.Trim(1); got != 0 {
		t.Fatalf("trim = %d, want nothing left to drop", got)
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

func TestAssistantItemAccumulatesChunks(t *testing.T) {
	c := NewChat(testCommon())
	c.AppendAssistant("Hel")
	c.AppendAssistant("lo")
	if c.Len() != 1 {
		t.Fatalf("items = %d, want 1", c.Len())
	}
	item := c.Items()[0].(*AssistantItem)
	if item.Text() != "Hello" {
		t.Fatalf("text = %q", item.Text())
	}
	c.RevealAll()
	if !strings.Contains(plain(c.Render(80)), "Hello") {
		t.Fatalf("render = %q", plain(c.Render(80)))
	}
}

func TestAssistantItemRevealsOverTicks(t *testing.T) {
	c := NewChat(testCommon())
	text := strings.Repeat("word ", 400)
	c.AppendAssistant(text)
	item := c.Items()[0].(*AssistantItem)
	if plain(c.Render(80)) != "" {
		t.Fatal("nothing should render before the first tick")
	}
	if !c.Backlog() {
		t.Fatal("expected a reveal backlog")
	}
	c.Tick()
	shown := item.Shown()
	if shown == 0 || shown >= len(text) {
		t.Fatalf("shown = %d, want a partial reveal", shown)
	}
	ticks := 1
	for c.Backlog() && ticks < 1000 {
		c.Tick()
		ticks++
	}
	if ticks < 2 {
		t.Fatalf("ticks = %d, want several", ticks)
	}
	if item.Shown() != len(text) {
		t.Fatalf("shown = %d, want %d", item.Shown(), len(text))
	}
}

func TestAssistantItemLiveTail(t *testing.T) {
	c := NewChat(testCommon())
	var builder strings.Builder
	builder.WriteString("# First paragraph\n\n")
	for builder.Len() <= 8*1024+1024 {
		builder.WriteString("body text that pads the assistant message out.\n\n")
	}
	c.AppendAssistant(builder.String())
	c.RevealAll()
	live := plain(c.Render(120))
	if strings.Contains(live, "First paragraph") {
		t.Fatalf("live render = %q, want the trailing paragraphs", live)
	}
	item := c.Items()[0].(*AssistantItem)
	item.SetFinal(true)
	committed := plain(c.Render(120))
	if !strings.Contains(committed, "First paragraph") {
		t.Fatal("the final render dropped the tail")
	}
}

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

func TestAssistantItemCacheKeyedByWidth(t *testing.T) {
	c := NewChat(testCommon())
	c.AppendAssistant(strings.Repeat("word ", 40))
	c.RevealAll()
	item := c.Items()[0].(*AssistantItem)
	item.Render(120)
	item.cache.text = "sentinel"
	if got := item.Render(120); got != "sentinel" {
		t.Fatalf("render = %q, want the cached value", got)
	}
	if got := item.Render(60); got == "sentinel" {
		t.Fatal("the cache survived a width change")
	}
}

func chatItemText(item ListItem) string {
	if accessor, ok := item.(interface{ Text() string }); ok {
		return accessor.Text()
	}
	return ""
}

func chatItemFinal(item ListItem) bool {
	if final, ok := item.(Finalizable); ok {
		return final.Final()
	}
	return false
}

func TestThinkingItemHidden(t *testing.T) {
	c := NewChat(testCommon())
	c.SetOptions(false, true)
	c.AppendThinking(strings.Repeat("deep thought ", 20))
	hidden := plain(c.Render(80))
	if !strings.Contains(hidden, "Thinking…") {
		t.Fatalf("hidden = %q", hidden)
	}
	if strings.Contains(hidden, "deep thought") {
		t.Fatalf("hidden leaked the thinking text: %q", hidden)
	}
	c.SetOptions(false, false)
	c.RevealAll()
	if !strings.Contains(plain(c.Render(80)), "deep thought") {
		t.Fatal("the visible thinking text did not return")
	}
}

func TestThinkingItemNewItemsFollowOptions(t *testing.T) {
	c := NewChat(testCommon())
	c.SetOptions(false, true)
	c.AppendThinking("deep thought")
	if !strings.Contains(plain(c.Render(80)), "Thinking…") {
		t.Fatal("a new thinking item ignored the hidden option")
	}
}

func TestAssistantMergesIntoTheLastOpenItem(t *testing.T) {
	c := NewChat(testCommon())
	c.AppendAssistant("first")
	c.PushNotice("info", "note")
	c.AppendAssistant("second")
	if c.Len() != 3 {
		t.Fatalf("items = %d, want 3", c.Len())
	}
	if got := chatItemText(c.Items()[2]); got != "second" {
		t.Fatalf("text = %q", got)
	}
	if !chatItemFinal(c.Items()[0]) {
		t.Fatal("the notice did not finalize the open assistant item")
	}
}

func TestToolFreeFinalizeKeepsPendingItems(t *testing.T) {
	c := NewChat(testCommon())
	c.AppendAssistant("answer")
	c.AppendThinking("thought")
	c.FinishTurn()
	for _, item := range c.Items() {
		if !chatItemFinal(item) {
			t.Fatalf("item %T stayed open", item)
		}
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

func (t *testChat) pushUser(text string) {
	t.Chat.PushUser(text)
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

func (t *testChat) backlog() bool {
	return t.Chat.Backlog()
}

func (t *testChat) revealAll() {
	t.Chat.RevealAll()
}

func (t *testChat) finishTurn() {
	t.Chat.FinishTurn()
}

func (t *testChat) empty() bool {
	return t.Chat.Empty()
}

func (t *testChat) len() int {
	return t.Chat.Len()
}

func (t *testChat) items() []ListItem {
	return t.Chat.Items()
}

func TestTranscriptAccumulatesChunks(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(messageChunk("Hel"))
	tr.apply(messageChunk("lo"))
	tr.revealAll()
	got := stripped(tr.render())
	if !strings.Contains(got, "Hello") {
		t.Fatalf("render = %q, want Hello", got)
	}
}

func TestTranscriptToolFinalizesAssistant(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(messageChunk("the answer"))
	tr.revealAll()
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "1", Title: "read file", Kind: acp.ToolKindRead, Status: acp.ToolStatusInProgress}))

	committed, ok := tr.commitPrefix()
	if !ok {
		t.Fatal("expected the assistant block to commit")
	}
	if !strings.Contains(stripped(committed), "the answer") {
		t.Fatalf("committed = %q", stripped(committed))
	}
	if strings.Contains(stripped(committed), "read file") {
		t.Fatalf("pending tool committed too: %q", stripped(committed))
	}
	if !strings.Contains(stripped(tr.render()), "read file") {
		t.Fatal("expected the live tool block")
	}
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

func TestTranscriptTurnEndFinalizesExceptPendingTools(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(messageChunk("answer"))
	tr.apply(thoughtChunk("thinking"))
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "1", Title: "pending tool", Status: acp.ToolStatusInProgress}))
	tr.apply(core.Event{Type: eventTurnEnd, Data: agent.TurnEnd{}})

	committed, ok := tr.commitPrefix()
	if !ok {
		t.Fatal("expected finalized blocks")
	}
	text := stripped(committed)
	if !strings.Contains(text, "answer") || !strings.Contains(text, "thinking") {
		t.Fatalf("committed = %q", text)
	}
	if strings.Contains(text, "pending tool") {
		t.Fatalf("pending tool committed: %q", text)
	}
	if !strings.Contains(stripped(tr.render()), "pending tool") {
		t.Fatal("pending tool should stay live")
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

func TestTranscriptHidesThinking(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(thoughtChunk("deep thought"))
	tr.revealAll()

	visible := stripped(tr.render())
	if !strings.Contains(visible, "deep thought") {
		t.Fatalf("visible = %q", visible)
	}
	tr.setOptions(renderOpts{hideThinking: true})
	hidden := stripped(tr.render())
	if !strings.Contains(hidden, "Thinking…") {
		t.Fatalf("hidden = %q", hidden)
	}
	if strings.Contains(hidden, "deep thought") {
		t.Fatalf("hidden leaked the thinking text: %q", hidden)
	}
}

func TestTranscriptNoticeLevels(t *testing.T) {
	cases := []struct {
		event core.Event
		level string
		text  string
	}{
		{core.Event{Type: eventError, Data: agent.ErrorData{Message: "boom"}}, "error", "boom"},
		{core.Event{Type: eventUINotify, Data: map[string]any{"level": "warning", "message": "careful"}}, "warning", "careful"},
		{core.Event{Type: eventUINotify, Data: map[string]any{"level": "info", "message": "noted"}}, "info", "noted"},
	}
	for _, tc := range cases {
		tr := newTestTranscript()
		tr.apply(tc.event)
		if tr.len() != 1 {
			t.Fatalf("%s: items = %d", tc.text, tr.len())
		}
		item := tr.items()[0]
		if itemLevel(item) != tc.level || !itemFinal(item) {
			t.Fatalf("%s: item = %#v", tc.text, item)
		}
		if !strings.Contains(stripped(tr.render()), tc.text) {
			t.Fatalf("%s: render = %q", tc.text, stripped(tr.render()))
		}
	}
}

func TestTranscriptStageUpdateBanner(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(core.Event{Type: eventStageUpdate, Data: map[string]any{"stage": 2, "name": "Implement", "live": true}})
	got := strings.TrimPrefix(stripped(tr.render()), " ")
	if !strings.HasPrefix(got, "── Stage: Implement ") {
		t.Fatalf("render = %q", got)
	}
	if strings.Contains(got, "•") {
		t.Fatalf("banner kept the marker: %q", got)
	}
	if tr.len() != 1 || itemKind(tr.items()[0]) != kindBanner || !itemFinal(tr.items()[0]) {
		t.Fatalf("items = %#v", tr.items())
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

func TestTranscriptPushUserCommitsImmediately(t *testing.T) {
	tr := newTestTranscript()
	tr.pushUser("hello **world**")
	committed, ok := tr.commitPrefix()
	if !ok {
		t.Fatal("expected the user block to commit")
	}
	if !strings.Contains(stripped(committed), "hello") {
		t.Fatalf("committed = %q", stripped(committed))
	}
	if tr.empty() {
		t.Fatal("the settled block was dropped")
	}
	if !strings.Contains(stripped(tr.render()), "hello world") {
		t.Fatalf("render = %q", stripped(tr.render()))
	}
}

func outputAccepted(markdown string) core.Event {
	return core.Event{Type: eventOutputAccepted, Data: outputAcceptedData{
		Stage:    "research",
		Path:     ".endmin/runs/run-1/research.md",
		Outcome:  "advance",
		Markdown: markdown,
	}}
}

func TestTranscriptOutputAcceptedRendersTheHandoff(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(outputAccepted("## Findings\n\nthe handoff body"))
	if tr.len() != 2 {
		t.Fatalf("items = %d, want the notice and the handoff", tr.len())
	}
	notice, handoff := tr.items()[0], tr.items()[1]
	if itemKind(notice) != kindNotice || !strings.Contains(itemText(notice), "research: advance") {
		t.Fatalf("notice = %#v", notice)
	}
	if itemKind(handoff) != kindAssistant || itemText(handoff) != "## Findings\n\nthe handoff body" {
		t.Fatalf("handoff = %#v", handoff)
	}
	if !itemFinal(handoff) {
		t.Fatal("the handoff block should be final")
	}
	if tr.backlog() {
		t.Fatal("the handoff should not queue a reveal")
	}
	view := stripped(tr.render())
	if !strings.Contains(view, "Findings") || !strings.Contains(view, "the handoff body") {
		t.Fatalf("render = %q", view)
	}
}

func TestTranscriptOutputAcceptedWithoutMarkdownKeepsTheNotice(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(outputAccepted(""))
	if tr.len() != 1 {
		t.Fatalf("items = %d, want only the notice", tr.len())
	}
	if itemKind(tr.items()[0]) != kindNotice {
		t.Fatalf("item = %T", tr.items()[0])
	}
	tr.apply(outputAccepted("   \n"))
	if tr.len() != 2 {
		t.Fatalf("items = %d, want a second notice only", tr.len())
	}
}

func TestTranscriptOutputAcceptedFinalizesTheStream(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(messageChunk("streamed so far"))
	tr.apply(outputAccepted("the handoff"))
	items := tr.items()
	if len(items) != 3 {
		t.Fatalf("items = %d, want the stream, the notice and the handoff", len(items))
	}
	for _, item := range items {
		if !itemFinal(item) {
			t.Fatalf("item %T stayed open", item)
		}
	}
}

func TestNoticeMarkers(t *testing.T) {
	tr := newTestTranscript()
	tr.pushNotice("info", "one")
	tr.pushNotice("success", "two")
	tr.pushNotice("warning", "three")
	tr.pushNotice("error", "four")
	view := stripped(tr.render())
	for _, want := range []string{"• one", "✓ two", "! three", "✗ four"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}
	if itemText(tr.items()[0]) != "one" || itemText(tr.items()[1]) != "two" {
		t.Fatalf("items = %#v", tr.items())
	}
}

func TestNoticeContinuationIndent(t *testing.T) {
	tr := newTestTranscript()
	tr.pushNotice("info", "first\nsecond")
	view := stripped(tr.render())
	if !strings.Contains(view, " • first\n   second") {
		t.Fatalf("view = %q", view)
	}
	if itemText(tr.items()[0]) != "first\nsecond" {
		t.Fatalf("text = %q", itemText(tr.items()[0]))
	}
}

func TestTranscriptToolBodyMatchesRawOutputOnce(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"output": "i need you to check for bugs"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{
		ToolCallID: "1",
		Title:      "read",
		Status:     acp.ToolStatusCompleted,
		Content: []acp.ToolCallContent{{
			Type:    "content",
			Content: &acp.ContentBlock{Type: "text", Text: "i need you to check for bugs"},
		}},
		RawOutput: raw,
	}))
	got := stripped(tr.render())
	if count := strings.Count(got, "i need you to check for bugs"); count != 1 {
		t.Fatalf("body rendered %d times: %q", count, got)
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

func TestTranscriptRawOutputContainedPartDeduped(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"output": "full text here", "stdout": "full text"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "1", Title: "read", Status: acp.ToolStatusCompleted, RawOutput: raw}))
	got := stripped(tr.render())
	if !strings.Contains(got, "full text here") || strings.Contains(got, "full text\n") {
		t.Fatalf("contained part kept: %q", got)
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

func TestTranscriptDistinctToolIDsStaySeparate(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "a", Title: "first", Status: acp.ToolStatusPending}))
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "b", Title: "second", Status: acp.ToolStatusPending}))
	if tr.len() != 2 {
		t.Fatalf("items = %d, want 2", tr.len())
	}
	if toolID(tr.items()[0]) != "a" || toolID(tr.items()[1]) != "b" {
		t.Fatalf("items = %#v", tr.items())
	}
}

func TestTranscriptRawOutputOnlyBody(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"output": "only raw"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "1", Title: "read", Status: acp.ToolStatusCompleted, RawOutput: raw}))
	if !strings.Contains(stripped(tr.render()), "only raw") {
		t.Fatalf("render = %q", stripped(tr.render()))
	}
}

func TestTranscriptToolPanelLinesFitWidth(t *testing.T) {
	lines := make([]string, 0, 80)
	for i := 1; i <= 80; i++ {
		lines = append(lines, fmt.Sprintf("line-%d %s", i, strings.Repeat("x", 60)))
	}
	raw, err := json.Marshal(strings.Join(lines, "\n"))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, width := range []int{40, 120} {
		tr := newTestTranscript()
		tr.setSize(width)
		tr.apply(toolEvent(acp.ToolCallUpdate{
			ToolCallID: "1",
			Title:      "Run mcp_workflow_workflow_read",
			Status:     acp.ToolStatusCompleted,
			RawInput:   json.RawMessage(`{"path":"README.md"}`),
			RawOutput:  raw,
		}))
		for i, line := range strings.Split(tr.render(), "\n") {
			if got := ansi.StringWidth(line); got > width {
				t.Fatalf("width %d line %d = %d: %q", width, i, got, stripped(line))
			}
		}
	}
}

func TestTranscriptToolPanelNeutralBackground(t *testing.T) {
	st := newStyles()
	panelPrefix, _ := BgCodes(st.Tool.Panel)
	successPrefix, _ := BgCodes(lipgloss.NewStyle().Background(lipgloss.Color(HexToolSuccessBg)))
	errorPrefix, _ := BgCodes(lipgloss.NewStyle().Background(lipgloss.Color(HexToolErrorBg)))
	for _, status := range []string{acp.ToolStatusPending, acp.ToolStatusCompleted, acp.ToolStatusFailed} {
		tr := newTestTranscript()
		tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "1", Title: "Run mcp_fs_read_file", Status: status, RawOutput: json.RawMessage(`{"output":"body"}`)}))
		out := tr.render()
		if !strings.Contains(out, panelPrefix) {
			t.Fatalf("%s: missing panel background: %q", status, out)
		}
		if strings.Contains(out, successPrefix) || strings.Contains(out, errorPrefix) {
			t.Fatalf("%s: solid status background emitted: %q", status, out)
		}
	}
}

func TestTranscriptRunningToolShowsSpinner(t *testing.T) {
	now := time.Unix(0, 0)
	tr := newTestTranscript()
	tr.setOptions(renderOpts{now: now})
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "1", Title: "Run mcp_workflow_workflow_read", Status: acp.ToolStatusInProgress, RawInput: json.RawMessage(`{"path":"README.md"}`)}))
	got := stripped(tr.render())
	if !strings.Contains(got, SpinnerFrame(now)+" workflow_read") {
		t.Fatalf("render = %q", got)
	}
	if !strings.Contains(got, "README.md") {
		t.Fatalf("missing args line: %q", got)
	}
}

func TestTranscriptFinishedToolShowsDuration(t *testing.T) {
	start := time.Unix(1000, 0)
	end := start.Add(3200 * time.Millisecond)
	tr := newTestTranscript()
	tr.apply(core.Event{Type: eventToolCall, Time: start, Data: acp.ToolCallUpdate{ToolCallID: "1", Title: "read", Status: acp.ToolStatusInProgress}})
	tr.apply(core.Event{Type: eventToolCallUpdate, Time: end, Data: acp.ToolCallUpdate{ToolCallID: "1", Status: acp.ToolStatusCompleted}})
	got := stripped(tr.render())
	if !strings.Contains(got, "✓ read") || !strings.Contains(got, "· 3.2s") {
		t.Fatalf("render = %q", got)
	}
}

func TestTranscriptInstantToolOmitsDuration(t *testing.T) {
	now := time.Unix(1000, 0)
	tr := newTestTranscript()
	tr.apply(core.Event{Type: eventToolCall, Time: now, Data: acp.ToolCallUpdate{ToolCallID: "1", Title: "read", Status: acp.ToolStatusCompleted, RawOutput: json.RawMessage(`{"output":"body"}`)}})
	got := stripped(tr.render())
	if !strings.Contains(got, "✓ read") {
		t.Fatalf("render = %q", got)
	}
	if strings.Contains(got, "· 0.0s") {
		t.Fatalf("instant tool kept a zero duration: %q", got)
	}
}

func TestTranscriptRevealAdvancesOverTicks(t *testing.T) {
	tr := newTestTranscript()
	text := strings.Repeat("word ", 400)
	tr.apply(messageChunk(text))
	if got := stripped(tr.render()); got != "" {
		t.Fatalf("render = %q, want nothing before the first tick", got)
	}
	if !tr.backlog() {
		t.Fatal("expected a reveal backlog")
	}
	tr.tick()
	first := firstShown(t, tr)
	if first == 0 || first >= len(text) {
		t.Fatalf("shown = %d, want a partial reveal", first)
	}
	ticks := 1
	for tr.backlog() && ticks < 1000 {
		tr.tick()
		ticks++
	}
	if ticks < 2 {
		t.Fatalf("ticks = %d, want several", ticks)
	}
	if firstShown(t, tr) != len(text) {
		t.Fatalf("shown = %d, want %d", firstShown(t, tr), len(text))
	}
	if got := strings.Count(stripped(tr.render()), "word"); got < 350 {
		t.Fatalf("render has %d words, want the full text", got)
	}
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

func TestTranscriptCommitAllFlushesReveal(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(messageChunk("flushed text"))
	committed, _, ok := tr.commitAll()
	if !ok || !strings.Contains(stripped(committed), "flushed text") {
		t.Fatalf("committed = %q, ok = %v", stripped(committed), ok)
	}
}

func TestTranscriptThinkingRevealsBeforeHiding(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(thoughtChunk(strings.Repeat("think ", 50)))
	if got := stripped(tr.render()); got != "" {
		t.Fatalf("render = %q, want nothing before the first tick", got)
	}
	tr.setOptions(renderOpts{hideThinking: true})
	if got := stripped(tr.render()); !strings.Contains(got, "Thinking…") {
		t.Fatalf("render = %q, want the hidden label", got)
	}
	tr.revealAll()
	tr.setOptions(renderOpts{})
	if got := stripped(tr.render()); !strings.Contains(got, "think think") {
		t.Fatalf("render = %q, want the full thought", got)
	}
}

func TestTranscriptCommitsFullTextAfterLiveTailRender(t *testing.T) {
	tr := newTestTranscript()
	var builder strings.Builder
	builder.WriteString("# First paragraph\n\n")
	for builder.Len() <= 8*1024+1024 {
		builder.WriteString("body text that pads the assistant message out.\n\n")
	}
	text := builder.String()
	tr.apply(messageChunk(text))
	tr.revealAll()
	live := stripped(tr.render())
	if strings.Contains(live, "First paragraph") {
		t.Fatalf("live render = %q, want the trailing paragraphs only", live)
	}
	tr.finishTurn()
	committed, ok := tr.commitPrefix()
	if !ok || !strings.Contains(stripped(committed), "First paragraph") {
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

func TestTranscriptThinkingWordWraps(t *testing.T) {
	tr := newTestTranscript()
	tr.setSize(120)
	text := strings.Repeat("THINK-ALPHA reasoning about the repository layout in detail. ", 12)
	tr.apply(thoughtChunk(text))
	tr.revealAll()
	checkWrapped(t, stripped(tr.render()), text, 120)
	tr.finishTurn()
	committed, _, ok := tr.commit()
	if !ok {
		t.Fatalf("thinking block was not committed")
	}
	checkWrapped(t, stripped(committed), text, 120)
}

func TestTranscriptNoticeWrapsWithinWidth(t *testing.T) {
	tr := newTestTranscript()
	tr.setSize(40)
	text := strings.Repeat("operator guidance needed before the workflow continues ", 4)
	tr.pushNotice("info", text)
	checkWrapped(t, strings.TrimPrefix(strings.TrimPrefix(stripped(tr.render()), " "), "• "), text, 40)
}

func checkWrapped(t *testing.T, rendered, source string, width int) {
	t.Helper()
	lines := strings.Split(rendered, "\n")
	for _, line := range lines {
		if got := ansi.StringWidth(line); got > width {
			t.Fatalf("line width %d > %d: %q", got, width, line)
		}
	}
	joined := strings.Join(strings.Fields(strings.Join(lines, " ")), " ")
	if want := strings.Join(strings.Fields(source), " "); joined != want {
		t.Fatalf("wrap damaged text:\n got %q\nwant %q", joined, want)
	}
}

func TestTranscriptLabelsNonPrimaryModelGroup(t *testing.T) {
	tr := newTestTranscript()
	tr.setModelContext("antigravity/gemini-4-neon-high", "antigravity/gemini-4-neon-medium")
	tr.apply(thoughtChunk("private thought"))
	tr.apply(messageChunk("shared answer"))
	tr.revealAll()
	text := stripped(tr.render())
	if count := strings.Count(text, "◆ (antigravity) gemini-4-neon-high"); count != 1 {
		t.Fatalf("label count = %d, want 1 in %q", count, text)
	}
}

func TestTranscriptPrimaryModelHasNoLabel(t *testing.T) {
	tr := newTestTranscript()
	tr.setModelContext("antigravity/gemini-4-neon-medium", "antigravity/gemini-4-neon-medium")
	tr.apply(thoughtChunk("private thought"))
	tr.apply(messageChunk("shared answer"))
	tr.revealAll()
	if text := stripped(tr.render()); strings.Contains(text, "◆") {
		t.Fatalf("primary block was labelled: %q", text)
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

func TestTranscriptLabelRepeatsAfterUserMessage(t *testing.T) {
	tr := newTestTranscript()
	tr.setModelContext("antigravity/gemini-4-neon-high", "antigravity/gemini-4-neon-medium")
	tr.apply(messageChunk("first answer"))
	tr.revealAll()
	tr.pushUser("next question")
	tr.finishTurn()
	tr.commitPrefix()
	tr.apply(messageChunk("second answer"))
	tr.revealAll()
	tr.finishTurn()
	second, ok := tr.commitPrefix()
	if !ok {
		t.Fatal("expected the second answer to commit")
	}
	if count := strings.Count(stripped(second), "◆ (antigravity) gemini-4-neon-high"); count != 1 {
		t.Fatalf("second group label count = %d in %q", count, stripped(second))
	}
}

func TestTranscriptBannerCarriesStageModel(t *testing.T) {
	tr := newTestTranscript()
	tr.setModelContext("antigravity/gemini-4-neon-high", "antigravity/gemini-4-neon-medium")
	tr.apply(core.Event{Type: eventStageUpdate, Data: stageUpdateData{Name: "research"}})
	text := stripped(tr.render())
	if !strings.Contains(text, "── Stage: research · (antigravity) gemini-4-neon-high ") {
		t.Fatalf("banner = %q, want the stage model", text)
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

func itemFinal(item ListItem) bool {
	final, ok := item.(Finalizable)
	return ok && final.Final()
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
