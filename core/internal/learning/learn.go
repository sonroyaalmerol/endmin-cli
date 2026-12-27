package learning

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/away"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
)

const (
	LearnSetting = "memory.learn"

	learnedItems = 5
	learnedBytes = 320
	learnTokens  = 2000
	learnedSure  = 0.5
	knownSure    = 0.7

	learnedFmt   = "Remembered for %s: %s (/" + CmdMemory + " shows and removes it)"
	forgottenFmt = "Forgotten for %s: %s"
	replyClip    = 200
	logError     = "error"
)

func (m *Memory) LearnFromTurn() {
	if m.host.MemoryStore() == nil || m.host.Setting(LearnSetting) != "true" {
		return
	}
	heard := m.host.Listener().Take()
	if heard == nil {
		return
	}
	if !m.host.Spawn(func() {
		defer m.host.Listener().Done()
		if err := m.Learn(m.host.DriverContext(), heard); err != nil && m.host.DriverContext().Err() == nil {
			m.host.Logger().Warn("memory: learn from a turn", logError, err)
		}
	}) {
		m.host.Listener().Done()
	}
}

func (m *Memory) Learn(ctx context.Context, heard []string) error {
	checker := classifier.NewScopeChecker(m.host.ModelConfig(), m.host.Models())
	before := m.host.Conversation()
	var texts, lasting []string
	for _, text := range heard {
		text = m.host.ToModelText(ctx, text)
		texts = append(texts, text)
	}
	stands, err := classifier.Screen(texts, MayLast, func(found []string) ([]bool, error) {
		struck := make([]bool, len(found))
		for i, text := range found {
			keep, err := checker.Lasting(ctx, before, text)
			if err != nil {
				return nil, err
			}
			struck[i] = !keep
		}
		return struck, nil
	})
	if err != nil && !errors.Is(err, classifier.ErrNoClassifier) {
		m.host.Logger().Warn("memory: the classifier could not check a turn", logError, err)
	}
	for i, ok := range stands {
		if ok {
			lasting = append(lasting, texts[i])
		}
	}
	if len(lasting) == 0 {
		return nil
	}
	plan, err := m.askWhatToKeep(ctx, before, lasting)
	if err != nil {
		return err
	}
	m.judge(ctx, checker, before, strings.Join(lasting, "\n\n"), &plan)
	return m.keep(plan)
}

func (m *Memory) judge(ctx context.Context, checker *classifier.ScopeChecker, before, said string, plan *learnPlan) {
	plan.Remember = plan.Remember[:min(len(plan.Remember), learnedItems)]
	if len(plan.Remember) == 0 {
		return
	}
	texts := make([]string, len(plan.Remember))
	for i, one := range plan.Remember {
		texts[i] = one.Content
	}
	rules := m.Rules()
	known := make([]string, len(rules))
	for i, r := range rules {
		known[i] = base.OneLine(r.Rule.Content)
	}
	categories := make([][2]string, len(memory.Categories))
	for i, c := range memory.Categories {
		categories[i] = [2]string{c.Name, c.About}
	}
	rulings, err := checker.JudgeMemories(ctx, classifier.MemoryCase{Project: m.host.Cwd(), Before: before, Said: said, Known: known, Categories: categories, Proposed: texts})
	if err != nil {
		if !errors.Is(err, classifier.ErrNoClassifier) {
			m.host.Logger().Warn("memory: the decision model could not check what to remember", logError, err)
		}
		return
	}
	kept := plan.Remember[:0]
	for i, one := range plan.Remember {
		if rulings[i].Keep < learnedSure || rulings[i].Known >= knownSure {
			continue
		}
		one.Category = rulings[i].Category
		if !slices.ContainsFunc(rules, func(r ScopedRule) bool { return r.Scope == one.Scope && r.Rule.Name == memory.Slug(one.Name) }) {
			one.Scope = memory.ScopeRepo
			if rulings[i].User {
				one.Scope = memory.ScopeUser
			}
		}
		kept = append(kept, one)
	}
	plan.Remember = kept
}

type learned struct {
	Scope    string `json:"scope"`
	Category string `json:"category"`
	Name     string `json:"name"`
	Content  string `json:"content"`
}

type learnPlan struct {
	Remember []learned `json:"remember"`
	Forget   []learned `json:"forget"`
}

func (m *Memory) askWhatToKeep(ctx context.Context, before string, lasting []string) (learnPlan, error) {
	var text base.TextBuffer
	text.Addf("The project: %s\n\nExisting memories:\n", m.host.Cwd())
	rules := m.Rules()
	for _, rule := range rules {
		text.Addf("%s\n", rule.line())
	}
	if len(rules) == 0 {
		text.Add("(none)\n")
	}
	if before != "" {
		text.Add("\nThe conversation, only to understand what the user means:\n" + before)
	}
	text.Add("\nWhat the user just said:\n")
	for _, one := range lasting {
		text.Add("<message>\n" + one + "\n</message>\n")
	}
	var plan learnPlan
	reply, err := m.writeJSON(ctx, System.Text(), text.String(), Schema, func(body string) error {
		plan = learnPlan{}
		if err := json.Unmarshal([]byte(body), &plan); err != nil {
			return err
		}
		if plan.Remember == nil {
			return errors.New("the reply does not say what to remember")
		}
		return nil
	})
	if err != nil {
		return learnPlan{}, fmt.Errorf("%w (reply %q)", err, base.Clip(reply, replyClip))
	}
	return plan, nil
}

func (m *Memory) keep(plan learnPlan) error {
	var errs []error
	for _, one := range plan.Forget {
		if !slices.ContainsFunc(m.Rules(), func(r ScopedRule) bool { return r.Scope == one.Scope && r.Rule.Name == one.Name }) {
			continue
		}
		if err := m.host.MemoryStore().DeleteRule(one.Scope, one.Name); err != nil {
			errs = append(errs, err)
			continue
		}
		m.host.Notify(spec.LevelInfo, fmt.Sprintf(forgottenFmt, scopeTitle(one.Scope), one.Name))
	}
	for _, one := range plan.Remember[:min(len(plan.Remember), learnedItems)] {
		name, content := memory.Slug(one.Name), base.ClipBytes(base.OneLine(one.Content), learnedBytes)
		if name == "" || content == "" || !memory.KnownCategory(one.Category) || one.Scope != memory.ScopeUser && one.Scope != memory.ScopeRepo {
			continue
		}
		rule := memory.Rule{Name: name, Category: one.Category, Content: content}
		for _, old := range m.Rules() {
			if old.Scope == one.Scope && old.Rule.Name == name {
				if base.OneLine(old.Rule.Content) == content {
					name = ""
				}
				rule.Globs = old.Rule.Globs
				rule.Basis, rule.Applicability = old.Rule.Basis, old.Rule.Applicability
			}
		}
		if name == "" {
			continue
		}
		if err := m.host.MemoryStore().SetRule(one.Scope, rule); err != nil {
			errs = append(errs, err)
			continue
		}
		m.host.Notify(spec.LevelInfo, fmt.Sprintf(learnedFmt, scopeTitle(one.Scope), content))
	}
	return errors.Join(errs...)
}

func scopeTitle(scope string) string {
	if scope == memory.ScopeUser {
		return "every project"
	}
	return "this project"
}

func (m *Memory) textModels() []string {
	var out []string
	models := m.host.ModelConfig()
	for _, list := range [][]string{models.Chain(spec.Compactor), models.Chain(spec.Classifier), models.Chain(spec.Home), {m.host.Models().Current().ModelKey()}} {
		for _, model := range list {
			if model == "" || spec.IsPattern(model) || spec.IsDecisionModel(model) || slices.Contains(out, model) {
				continue
			}
			out = append(out, model)
		}
	}
	return out
}

func (m *Memory) writeJSON(ctx context.Context, system prompt.Text, prompt string, schema json.RawMessage, accept func(body string) error) (reply string, err error) {
	err = errors.New("no model that writes text is configured")
	for _, model := range m.textModels() {
		if reply, err = m.completeJSON(ctx, model, system, prompt, schema); err == nil {
			body := reply
			if start, end := strings.IndexByte(body, '{'), strings.LastIndexByte(body, '}'); start >= 0 && end > start {
				body = body[start : end+1]
			}
			if err = accept(body); err == nil {
				return reply, nil
			}
		}
		if ctx.Err() != nil {
			return reply, ctx.Err()
		}
		err = fmt.Errorf("%s: %w", model, err)
	}
	return reply, err
}

func (m *Memory) completeJSON(ctx context.Context, model string, system prompt.Text, prompt string, schema json.RawMessage) (string, error) {
	provider, id, _ := strings.Cut(model, "/")
	ctx, cancel := context.WithTimeout(ctx, away.Timeout)
	defer cancel()
	req := spec.CompleteRequest{
		Model: spec.ModelRef{Provider: provider, ID: id}, SystemPrompt: system,
		Messages: []spec.Message{{Role: "user", Content: prompt}}, MaxTokens: learnTokens, Reasoning: "low",
	}
	if schema != nil {
		req.ResponseFormat = &spec.ResponseFormat{Type: "json_schema", Name: "answer", Schema: schema, Strict: true}
	}
	response, err := m.host.Complete(ctx, req)
	if err != nil {
		return "", err
	}
	body := ""
	for _, block := range response.Content {
		body += block.Text
	}
	return body, nil
}

type hostCompleter struct{ m *Memory }

func (c hostCompleter) CompleteJSON(ctx context.Context, model string, system prompt.Text, user string) (string, error) {
	return c.m.completeJSON(ctx, model, system, user, nil)
}
