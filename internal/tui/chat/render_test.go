package chat

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/list"
)

var (
	_ list.Item = (*AssistantItem)(nil)
	_ list.Item = (*ThinkingItem)(nil)
)

func TestAssistantItemAccumulatesChunks(t *testing.T) {
	c := New(testCommon())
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
	c := New(testCommon())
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
	c := New(testCommon())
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
	c := New(testCommon())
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
	c := New(testCommon())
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

func itemText(item list.Item) string {
	if accessor, ok := item.(interface{ Text() string }); ok {
		return accessor.Text()
	}
	return ""
}

func itemFinal(item list.Item) bool {
	if final, ok := item.(Finalizable); ok {
		return final.Final()
	}
	return false
}

func TestThinkingItemHidden(t *testing.T) {
	c := New(testCommon())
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
	c := New(testCommon())
	c.SetOptions(false, true)
	c.AppendThinking("deep thought")
	if !strings.Contains(plain(c.Render(80)), "Thinking…") {
		t.Fatal("a new thinking item ignored the hidden option")
	}
}

func TestAssistantMergesIntoTheLastOpenItem(t *testing.T) {
	c := New(testCommon())
	c.AppendAssistant("first")
	c.PushNotice("info", "note")
	c.AppendAssistant("second")
	if c.Len() != 3 {
		t.Fatalf("items = %d, want 3", c.Len())
	}
	if got := itemText(c.Items()[2]); got != "second" {
		t.Fatalf("text = %q", got)
	}
	if !itemFinal(c.Items()[0]) {
		t.Fatal("the notice did not finalize the open assistant item")
	}
}

func TestToolFreeFinalizeKeepsPendingItems(t *testing.T) {
	c := New(testCommon())
	c.AppendAssistant("answer")
	c.AppendThinking("thought")
	c.FinishTurn()
	for _, item := range c.Items() {
		if !itemFinal(item) {
			t.Fatalf("item %T stayed open", item)
		}
	}
}
