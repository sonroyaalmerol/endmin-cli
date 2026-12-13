package chat

import (
	"reflect"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/list"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

var (
	_ list.Item = (*UserItem)(nil)
	_ list.Item = (*NoticeItem)(nil)
	_ list.Item = (*BannerItem)(nil)
)

func testCommon() *common.Common {
	st := styles.New()
	return &common.Common{Styles: &st}
}

type stubItem struct {
	*list.Versioned
	model    string
	role     GroupRole
	text     string
	final    bool
	revealed bool
	renders  int
}

func newStub(model string, role GroupRole, text string) *stubItem {
	return &stubItem{Versioned: &list.Versioned{}, model: model, role: role, text: text, final: true, revealed: true}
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
	c := New(testCommon())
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
	c := New(testCommon())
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

func TestNoticeContinuationIndent(t *testing.T) {
	c := New(testCommon())
	c.PushNotice("info", "first\nsecond")
	if view := plain(c.Render(80)); !strings.Contains(view, " • first\n   second") {
		t.Fatalf("view = %q", view)
	}
}

func TestNoticeRejectsBlankText(t *testing.T) {
	c := New(testCommon())
	c.PushNotice("info", "   ")
	c.PushNote("  ", "styled")
	if !c.Empty() {
		t.Fatalf("items = %d, want none", c.Len())
	}
}

func TestPushNoteKeepsRenderedText(t *testing.T) {
	c := New(testCommon())
	c.PushNote("plain", "styled")
	if got := c.Render(80); got != " styled" {
		t.Fatalf("render = %q", got)
	}
}

func TestBannerCarriesStageModel(t *testing.T) {
	c := New(testCommon())
	c.SetModelContext("gemini-4-neon-high", "gemini-4-neon-medium", "agy")
	c.PushBanner("research")
	if view := c.Render(120); !strings.Contains(view, "── Stage: research · (antigravity) gemini-4-neon-high ") {
		t.Fatalf("view = %q", view)
	}
}

func TestBannerDropsTheLabelForThePrimaryModel(t *testing.T) {
	c := New(testCommon())
	c.SetModelContext("gemini-4-neon-medium", "gemini-4-neon-medium", "agy")
	c.PushBanner("research")
	view := plain(c.Render(120))
	if strings.Contains(view, "·") {
		t.Fatalf("view = %q", view)
	}
}

func TestBannerReactsToModelContextChanges(t *testing.T) {
	c := New(testCommon())
	c.SetModelContext("gemini-4-neon-high", "gemini-4-neon-medium", "agy")
	c.PushBanner("research")
	if !strings.Contains(c.Render(120), "(antigravity)") {
		t.Fatal("the banner lost the provider")
	}
	c.SetModelContext("gemini-4-neon-high", "", "")
	if strings.Contains(c.Render(120), "(antigravity)") {
		t.Fatal("the banner kept the provider after the context reset")
	}
}

func TestPushUserCommitsImmediately(t *testing.T) {
	c := New(testCommon())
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

func TestCommitReadyStopsAtAnUnfinishedItem(t *testing.T) {
	c := New(testCommon())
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
	c := New(testCommon())
	c.SetModelContext("agent-high", "primary-model", "")
	c.PushUser("question")
	c.Append(newStub("agent-high", RoleMember, "answer"))
	view := plain(c.Render(120))
	if strings.Count(view, "◆") != 1 {
		t.Fatalf("label count = %d in %q", strings.Count(view, "◆"), view)
	}
}

func TestLabelNotRepeatedAcrossCommits(t *testing.T) {
	c := New(testCommon())
	c.SetModelContext("agent-high", "primary-model", "")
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
	c := New(testCommon())
	c.SetModelContext("agent-high", "primary-model", "")
	c.Append(newStub("agent-high", RoleMember, "before"))
	c.PushBanner("research")
	c.Append(newStub("agent-high", RoleMember, "after"))
	if count := strings.Count(plain(c.Render(120)), "◆"); count != 2 {
		t.Fatalf("label count = %d", count)
	}
}

func TestLabelSkippedWithoutPrimaryModel(t *testing.T) {
	c := New(testCommon())
	c.SetModelContext("agent-high", "", "")
	c.Append(newStub("agent-high", RoleMember, "answer"))
	if strings.Contains(plain(c.Render(120)), "◆") {
		t.Fatal("an unknown primary model labelled the group")
	}
}

func TestSetOptionsInvalidatesCachedRenders(t *testing.T) {
	c := New(testCommon())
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
	c := New(testCommon())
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
	c := New(testCommon())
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
	c := New(testCommon())
	for i := 0; i < 10; i++ {
		c.PushNotice("info", "line")
	}
	view := c.RenderLive(80, 3)
	if rows := strings.Count(view, "\n") + 1; rows != 3 {
		t.Fatalf("rows = %d, want 3", rows)
	}
}

func TestClearResetsTheLabelState(t *testing.T) {
	c := New(testCommon())
	c.SetModelContext("agent-high", "primary-model", "")
	c.Append(newStub("agent-high", RoleMember, "answer"))
	c.Settle()
	c.RenderSettled(120)
	c.Clear()
	c.Append(newStub("agent-high", RoleMember, "answer"))
	if strings.Count(plain(c.Render(120)), "◆") != 1 {
		t.Fatal("the label state survived Clear")
	}
}

func plain(text string) string {
	return ansi.Strip(text)
}

func TestRenderViewSeparatesBlocksAndReportsSpans(t *testing.T) {
	c := New(testCommon())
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
	c := New(testCommon())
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
	c := New(testCommon())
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
