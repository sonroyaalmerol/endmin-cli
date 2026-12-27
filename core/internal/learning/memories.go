package learning

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
)

const CmdMemory = "memory"

const (
	memoryTitle  = "What the models remember. Pick one to read or remove it."
	memoryEmpty  = "Nothing is remembered yet. What you say that should last is kept here, and you can tell the model to remember something."
	memoryKeep   = "Keep it"
	memoryForget = "Forget it"
	memoryShown  = 110
)

func (m *Memory) Request() {
	if !m.host.HasUI() || m.host.MemoryStore() == nil {
		m.host.EmitError(m.host.SessionID(), "/"+CmdMemory+" needs someone to answer, and a memory to show")
		return
	}
	if !m.recalling.CompareAndSwap(false, true) {
		return
	}
	if !m.host.Spawn(func() {
		defer m.recalling.Store(false)
		if err := m.review(m.host.ForUser(m.host.DriverContext())); err != nil {
			m.host.EmitError(m.host.SessionID(), err.Error())
		}
	}) {
		m.recalling.Store(false)
	}
}

type memoryItem struct {
	label, text string
	forget      func() error
}

func (m *Memory) memoryItems() ([]memoryItem, error) {
	var out []memoryItem
	rules := m.Rules()
	order := func(r ScopedRule) int {
		at := slices.IndexFunc(memory.Categories, func(c memory.Category) bool { return c.Name == r.Rule.Category })
		if at < 0 {
			at = len(memory.Categories)
		}
		if r.Scope != memory.ScopeUser {
			at += len(memory.Categories) + 1
		}
		return at
	}
	slices.SortStableFunc(rules, func(a, b ScopedRule) int { return order(a) - order(b) })
	for _, r := range rules {
		scope, rule := r.Scope, r.Rule
		out = append(out, memoryItem{
			label:  fmt.Sprintf("[%s · %s] %s", scopeTitle(scope), cmp.Or(rule.Category, "other"), base.Clip(base.OneLine(rule.Content), memoryShown)),
			text:   rule.Content,
			forget: func() error { return m.host.MemoryStore().DeleteRule(scope, rule.Name) },
		})
	}
	for _, scope := range []string{memory.ScopeUser, memory.ScopeRepo} {
		topics, err := m.host.MemoryStore().Topics(scope)
		if err != nil {
			return nil, err
		}
		for _, topic := range topics {
			out = append(out, memoryItem{
				label:  fmt.Sprintf("[%s] topic: %s", scopeTitle(scope), topic.Title),
				text:   topic.Title + "\n\n" + topic.Content,
				forget: func() error { return m.host.MemoryStore().DeleteTopic(scope, topic.Slug) },
			})
		}
	}
	return out, nil
}

func (m *Memory) review(ctx context.Context) error {
	for {
		items, err := m.memoryItems()
		if err != nil {
			return err
		}
		if len(items) == 0 {
			m.host.Notify(spec.LevelInfo, memoryEmpty)
			return nil
		}
		labels := make([]string, len(items))
		for i, item := range items {
			labels[i] = fmt.Sprintf("%d. %s", i+1, item.label)
		}
		picked, ok := m.host.Select(ctx, memoryTitle, labels)
		if !ok {
			return nil
		}
		for i, label := range labels {
			if label != picked {
				continue
			}
			if answer, ok := m.host.Select(ctx, items[i].text, []string{memoryKeep, memoryForget}); ok && answer == memoryForget {
				if err := items[i].forget(); err != nil {
					return err
				}
			}
		}
	}
}
