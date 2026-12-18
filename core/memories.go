package core

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
)

// CmdMemory is the slash command that shows what is remembered.
const CmdMemory = "memory"

const (
	memoryTitle  = "What the models remember. Pick one to read or remove it."
	memoryEmpty  = "Nothing is remembered yet. What you say that should last is kept here, and you can tell the model to remember something."
	memoryKeep   = "Keep it"
	memoryForget = "Forget it"
	memoryShown  = 110
)

// requestMemory opens /memory beside the queue loop, so it works during a
// turn.
func (h *Host) requestMemory() {
	if !h.HasUI() || h.mem == nil {
		h.emitError(h.SessionID(), "/"+CmdMemory+" needs someone to answer, and a memory to show")
		return
	}
	if !h.recalling.CompareAndSwap(false, true) {
		return
	}
	if !h.spawn(func() {
		defer h.recalling.Store(false)
		if err := h.reviewMemory(askUser(h.driverCtx)); err != nil {
			h.emitError(h.SessionID(), err.Error())
		}
	}) {
		h.recalling.Store(false)
	}
}

// memoryItem is one thing remembered, with how to remove it.
type memoryItem struct {
	label, text string
	forget      func() error
}

func (h *Host) memoryItems() ([]memoryItem, error) {
	var out []memoryItem
	rules := h.memoryRules()
	// Yours first, then by category, as the models read them.
	order := func(r scopedRule) int {
		at := slices.IndexFunc(memory.Categories, func(c memory.Category) bool { return c.Name == r.rule.Category })
		if at < 0 {
			at = len(memory.Categories)
		}
		if r.scope != memory.ScopeUser {
			at += len(memory.Categories) + 1
		}
		return at
	}
	slices.SortStableFunc(rules, func(a, b scopedRule) int { return order(a) - order(b) })
	for _, r := range rules {
		scope, rule := r.scope, r.rule
		out = append(out, memoryItem{
			label:  fmt.Sprintf("[%s · %s] %s", scopeTitle(scope), cmp.Or(rule.Category, "other"), base.Clip(base.OneLine(rule.Content), memoryShown)),
			text:   rule.Content,
			forget: func() error { return h.mem.DeleteRule(scope, rule.Name) },
		})
	}
	for _, scope := range []string{memory.ScopeUser, memory.ScopeRepo} {
		topics, err := h.mem.Topics(scope)
		if err != nil {
			return nil, err
		}
		for _, topic := range topics {
			out = append(out, memoryItem{
				label:  fmt.Sprintf("[%s] topic: %s", scopeTitle(scope), topic.Title),
				text:   topic.Title + "\n\n" + topic.Content,
				forget: func() error { return h.mem.DeleteTopic(scope, topic.Slug) },
			})
		}
	}
	return out, nil
}

func (h *Host) reviewMemory(ctx context.Context) error {
	for {
		items, err := h.memoryItems()
		if err != nil {
			return err
		}
		if len(items) == 0 {
			h.Notify(LevelInfo, memoryEmpty)
			return nil
		}
		labels := make([]string, len(items))
		for i, item := range items {
			labels[i] = fmt.Sprintf("%d. %s", i+1, item.label)
		}
		picked, ok := h.Select(ctx, memoryTitle, labels)
		if !ok {
			return nil
		}
		for i, label := range labels {
			if label != picked {
				continue
			}
			if answer, ok := h.Select(ctx, items[i].text, []string{memoryKeep, memoryForget}); ok && answer == memoryForget {
				if err := items[i].forget(); err != nil {
					return err
				}
			}
		}
	}
}
