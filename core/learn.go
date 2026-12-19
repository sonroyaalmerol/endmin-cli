package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// Models rarely write to memory on their own, however they are told to: they
// have a task to finish. So the harness listens to the user itself. After a
// turn, the classifier says whether a message holds something for later
// sessions, and only then is a model asked to write it down, as rules of the
// user or of the project.

const (
	// LearnSetting turns the listening off.
	LearnSetting = "memory.learn"

	heardBytes    = 4 << 10 // of one message
	heardMessages = 8       // of one turn
	learnedItems  = 5       // from one turn
	learnedBytes  = 320     // of one memory
	learnTokens   = 2000
	// learnedSure is how sure the decision model has to be of a memory.
	learnedSure = 0.5
	// knownSure is how sure it has to be that a memory says nothing new.
	knownSure = 0.7

	learnedFmt   = "Remembered for %s: %s (/" + CmdMemory + " shows and removes it)"
	forgottenFmt = "Forgotten for %s: %s"
)

// learnSystem is what decides between the two scopes; there are no others.
var learnSystem = prompt.New("core/learnSystem", `You keep the long-term memory of a coding and operations assistant. From what the user just said, write down what they would otherwise have to say again in a later session.

Keep:
- how they want things done, and what they do not want
- their taste, as their adjustments show it: when they change, reject or pick between things that were made, write what they prefer over what. "That padding is too big, make it tighter" shows that they prefer compact layouts
- a correction of how the assistant works
- a decision that binds later work, with its reason when they gave one
- a fact about their systems or setup that the project's files do not tell

Leave out:
- the task itself, bug reports, and wishes that are over once they are done
- what the project's code, Git history or documents say
- general knowledge that any expert has
- what their words do not show: never go further than one step from them
- passwords, keys and other secrets

Most messages hold nothing to keep: answer with empty lists then. Few good memories are worth more than many.

Each memory has a scope. Ask: if the user opened an unrelated project tomorrow, should the assistant still act on this?
- Yes: "user". Their taste, their way of working, and the systems they run: machines, hosts, clusters and accounts, which belong to them and not to one folder.
- No, or it is not clear: "repo". This project's code, conventions, design and releases. What they say about "this", "our" or "the" code or tool is about the project.

Each memory has one category:
{{memoryCategories}}
Write each memory as one or {{lit "two"}} short sentences that make sense without the conversation, on one matter only. Its name is {{lit "two to four"}} lowercase words joined by dashes that say the matter, such as commit-messages.
When an existing memory is on the same matter, reuse its name and scope and write what holds now, all of it in those one or {{lit "two"}} sentences. Never write a second memory on a matter. List under "forget" only existing memories the user took back.

Reply with JSON only: {"remember":[{"scope":"user"|"repo","category":"...","name":"...","content":"..."}],"forget":[{"scope":"user"|"repo","name":"..."}]}`)

func categoryList() string {
	out := ""
	for _, c := range memory.Categories {
		out += "- \"" + c.Name + "\": " + c.About + "\n"
	}
	return out
}

func categoryNames() []string {
	out := make([]string, len(memory.Categories))
	for i, c := range memory.Categories {
		out[i] = c.Name
	}
	return out
}

var learnSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["remember","forget"],"properties":{` +
	`"remember":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["scope","category","name","content"],"properties":{"scope":{"type":"string","enum":["user","repo"]},"category":{"type":"string","enum":["` + strings.Join(categoryNames(), `","`) + `"]},"name":{"type":"string"},"content":{"type":"string"}}}},` +
	`"forget":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["scope","name"],"properties":{"scope":{"type":"string","enum":["user","repo"]},"name":{"type":"string"}}}}}}`)

var (
	// cues are how people say that something is meant to last, also within a
	// task.
	cues = regexp.MustCompile(`(?i)\b(always|never|from now on|in (the )?future|going forward|every time|by default|prefer|remember|don'?t|do not|stop \w+ing|make sure|should(n'?t)?|must(n'?t)?|i (want|like|hate|expect|need)|we (use|never|always)|instead|rather|too \w+|looks?|feels?|better|like (this|that|before))\b`)
	// passing is a question, or a task that says nothing beside it.
	passing = regexp.MustCompile(`(?is)^\W*((ok(ay)?|yes|yeah|now|then|and|also|please|can you|could you|let'?s)\b\W*)*((what|why|how|when|where|who|which|is|are|does|do|did|can|could|will|was|were)\b|(add|apply|build|bump|change|check|clean|continue|create|debug|delete|deploy|do it|explain|find|finish|fix|go (on|ahead)|implement|install|investigate|list|look|make|merge|move|open|proceed|push|read|redo|refactor|release|remove|rename|restart|retry|revert|review|run|search|show|ssh|start|stop|tell|test|try|undo|update|upgrade|write)\b)`)
)

// mayLast is the rule that finds what may be worth remembering: all but plain
// questions and tasks. It finds too much, which the models strike out.
func mayLast(text string) bool { return cues.MatchString(text) || !passing.MatchString(text) }

// listener keeps what the user said in the turn.
type listener struct {
	mu    sync.Mutex
	heard []string
	busy  bool
}

func (l *listener) hear(text string) {
	text = strings.TrimSpace(text)
	// A command is for the harness, and a word or two hold no rule.
	if len(text) < 12 || strings.HasPrefix(text, "/") {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.heard) < heardMessages {
		l.heard = append(l.heard, base.ClipBytes(text, heardBytes))
	}
}

// take returns what was heard, for one caller at a time; none while another
// works.
func (l *listener) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.busy || len(l.heard) == 0 {
		return nil
	}
	heard := l.heard
	l.heard, l.busy = nil, true
	return heard
}

func (l *listener) done() {
	l.mu.Lock()
	l.busy = false
	l.mu.Unlock()
}

// learnFromTurn looks, beside the session, for something to remember in what
// the user said.
func (h *Host) learnFromTurn() {
	if h.mem == nil || h.opts.Setting == nil || h.opts.Setting(LearnSetting) != "true" {
		return
	}
	heard := h.listener.take()
	if heard == nil {
		return
	}
	if !h.spawn(func() {
		defer h.listener.done()
		if err := h.learn(h.driverCtx, heard); err != nil && h.driverCtx.Err() == nil {
			h.log.Warn("memory: learn from what the user said", "error", err)
		}
	}) {
		h.listener.done()
	}
}

func (h *Host) learn(ctx context.Context, heard []string) error {
	checker := classifier.NewScopeChecker(h.models(), h)
	before := h.said.Render()
	var texts, lasting []string
	for _, text := range heard {
		text = h.toModel.ToModel(ctx, modelio.Input{Source: "your message", Text: text})
		texts = append(texts, text)
	}
	// Without a classifier, the model that writes it down strikes out alone.
	stands, err := classifier.Screen(texts, mayLast, func(found []string) ([]bool, error) {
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
		h.log.Warn("memory: the classifier could not check what the user said", "error", err)
	}
	for i, ok := range stands {
		if ok {
			lasting = append(lasting, texts[i])
		}
	}
	if len(lasting) == 0 {
		return nil
	}
	plan, err := h.askWhatToKeep(ctx, before, lasting)
	if err != nil {
		return err
	}
	h.judge(ctx, checker, before, strings.Join(lasting, "\n\n"), &plan)
	return h.keep(plan)
}

// judge has the decision model drop what is not worth keeping and set the
// scope of the rest. Without one, the plan stays as it was written.
func (h *Host) judge(ctx context.Context, checker *classifier.ScopeChecker, before, said string, plan *learnPlan) {
	plan.Remember = plan.Remember[:min(len(plan.Remember), learnedItems)]
	if len(plan.Remember) == 0 {
		return
	}
	texts := make([]string, len(plan.Remember))
	for i, one := range plan.Remember {
		texts[i] = one.Content
	}
	rules := h.memoryRules()
	known := make([]string, len(rules))
	for i, r := range rules {
		known[i] = base.OneLine(r.rule.Content)
	}
	categories := make([][2]string, len(memory.Categories))
	for i, c := range memory.Categories {
		categories[i] = [2]string{c.Name, c.About}
	}
	rulings, err := checker.JudgeMemories(ctx, classifier.MemoryCase{Project: h.Cwd(), Before: before, Said: said, Known: known, Categories: categories, Proposed: texts})
	if err != nil {
		if !errors.Is(err, classifier.ErrNoClassifier) {
			h.log.Warn("memory: the decision model could not check what to remember", "error", err)
		}
		return
	}
	kept := plan.Remember[:0]
	for i, one := range plan.Remember {
		if rulings[i].Keep < learnedSure || rulings[i].Known >= knownSure {
			continue
		}
		one.Category = rulings[i].Category
		// A memory that changes stays where it is.
		if !slices.ContainsFunc(rules, func(r scopedRule) bool { return r.scope == one.Scope && r.rule.Name == memory.Slug(one.Name) }) {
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

func (h *Host) askWhatToKeep(ctx context.Context, before string, lasting []string) (learnPlan, error) {
	var text base.TextBuffer
	text.Addf("The project: %s\n\nExisting memories:\n", h.Cwd())
	rules := h.memoryRules()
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
	reply, err := h.writeJSON(ctx, learnSystem.Text(), text.String(), learnSchema, func(body string) error {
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
		return learnPlan{}, fmt.Errorf("%w (reply %q)", err, base.Clip(reply, 200))
	}
	return plan, nil
}

// keep writes a plan to memory and tells the user.
func (h *Host) keep(plan learnPlan) error {
	var errs []error
	for _, one := range plan.Forget {
		if !slices.ContainsFunc(h.memoryRules(), func(r scopedRule) bool { return r.scope == one.Scope && r.rule.Name == one.Name }) {
			continue
		}
		if err := h.mem.DeleteRule(one.Scope, one.Name); err != nil {
			errs = append(errs, err)
			continue
		}
		h.Notify(LevelInfo, fmt.Sprintf(forgottenFmt, scopeTitle(one.Scope), one.Name))
	}
	for _, one := range plan.Remember[:min(len(plan.Remember), learnedItems)] {
		name, content := memory.Slug(one.Name), base.ClipBytes(base.OneLine(one.Content), learnedBytes)
		if name == "" || content == "" || !memory.KnownCategory(one.Category) || one.Scope != memory.ScopeUser && one.Scope != memory.ScopeRepo {
			continue
		}
		rule := memory.Rule{Name: name, Category: one.Category, Content: content}
		for _, old := range h.memoryRules() {
			if old.scope == one.Scope && old.rule.Name == name {
				if base.OneLine(old.rule.Content) == content {
					name = ""
				}
				// The paths it holds for were set on purpose.
				rule.Globs = old.rule.Globs
			}
		}
		if name == "" {
			continue
		}
		if err := h.mem.SetRule(one.Scope, rule); err != nil {
			errs = append(errs, err)
			continue
		}
		h.Notify(LevelInfo, fmt.Sprintf(learnedFmt, scopeTitle(one.Scope), content))
	}
	return errors.Join(errs...)
}

func scopeTitle(scope string) string {
	if scope == memory.ScopeUser {
		return "every project"
	}
	return "this project"
}

// textModels are the models that can write, cheapest duty first: those of the
// compactor, then of the classifier, then the session's own. Agents such as
// agy are among them.
func (h *Host) textModels() []string {
	var out []string
	// Not primaryList, which has agy's models under agy's own names.
	models := h.models()
	for _, list := range [][]string{models.Chain(spec.Compactor), models.Chain(spec.Classifier), models.Chain(spec.Primary), {h.Current().ModelKey()}} {
		for _, model := range list {
			if model == "" || spec.IsPattern(model) || spec.IsDecisionModel(model) || slices.Contains(out, model) {
				continue
			}
			out = append(out, model)
		}
	}
	return out
}

// writeJSON has the first model that can answer with the JSON object accept
// takes. The reply it returns with an error is the last one.
func (h *Host) writeJSON(ctx context.Context, system prompt.Text, prompt string, schema json.RawMessage, accept func(body string) error) (reply string, err error) {
	err = errors.New("no model that writes text is configured")
	for _, model := range h.textModels() {
		if reply, err = h.completeJSON(ctx, model, system, prompt, schema); err == nil {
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

func (h *Host) completeJSON(ctx context.Context, model string, system prompt.Text, prompt string, schema json.RawMessage) (string, error) {
	provider, id, _ := strings.Cut(model, "/")
	ctx, cancel := context.WithTimeout(ctx, awayTimeout)
	defer cancel()
	req := spec.CompleteRequest{
		Model: spec.ModelRef{Provider: provider, ID: id}, SystemPrompt: system,
		Messages: []spec.Message{{Role: "user", Content: prompt}}, MaxTokens: learnTokens, Reasoning: "low",
	}
	if schema != nil {
		req.ResponseFormat = &spec.ResponseFormat{Type: "json_schema", Name: "answer", Schema: schema, Strict: true}
	}
	response, err := h.Complete(ctx, req)
	if err != nil {
		return "", err
	}
	body := ""
	for _, block := range response.Content {
		body += block.Text
	}
	return body, nil
}

// hostCompleter lets a consolidation of memory use the host's models.
type hostCompleter struct{ h *Host }

func (c hostCompleter) CompleteJSON(ctx context.Context, model string, system prompt.Text, user string) (string, error) {
	return c.h.completeJSON(ctx, model, system, user, nil)
}
