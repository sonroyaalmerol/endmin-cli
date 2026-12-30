package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/chatlog"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/toolview"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// hands uses an App as a frontend does: it sees only the screen and sends
// only the actions on it.
type hands struct {
	t *testing.T
	*App
	run     *fakeRun
	backend *fakeBackend
	cfg     *fakeConfig
	effects []view.Patch
}

func newHands(t *testing.T, change func(*Options, *fakeBackend, *fakeConfig)) *hands {
	t.Helper()
	run, cfg := newFakeRun(), newFakeConfig()
	backend := &fakeBackend{run: run, models: []core.Model{{ID: "test/one", Name: "One"}, {ID: "test/two", Name: "Two"}}}
	options := Options{Backend: backend, Config: cfg, Cwd: "/home/tester/project", Home: "/home/tester", Model: "test/one", Effort: "medium",
		Files:  func(context.Context, string) ([]string, error) { return []string{"parser.go"}, nil },
		Branch: func(context.Context, string) string { return "main" }}
	if change != nil {
		change(&options, backend, cfg)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &hands{t: t, App: New(ctx, options), run: run, backend: backend, cfg: cfg}
	t.Cleanup(func() { cancel(); run.sendClosed() })
	h.settle(h.begin())
	return h
}

// settle does what there is to do, but for what waits: a run's next events
// and the clock.
func (h *hands) settle(cmd Cmd) {
	h.t.Helper()
	for todo := []Cmd{cmd}; len(todo) > 0; todo = todo[1:] {
		if todo[0] == nil {
			continue
		}
		done := make(chan Msg, 1)
		go func() { done <- todo[0]() }()
		select {
		case msg := <-done:
			switch msg := msg.(type) {
			case nil:
			case batchMsg:
				todo = append(todo, msg...)
			case sequenceMsg:
				todo = append(todo, msg...)
			default:
				todo = append(todo, h.step(msg))
			}
		case <-time.After(100 * time.Millisecond):
		}
	}
	h.paint()
	for _, p := range h.take() {
		if p.Op == view.Effect {
			h.effects = append(h.effects, p)
		}
	}
}

func (h *hands) do(do, value string) {
	h.t.Helper()
	h.settle(h.step(view.Event{Do: do, Value: value}))
}

func (h *hands) write(text string) { h.do(view.Send, text) }

func (h *hands) happen(kind string, data any) {
	h.t.Helper()
	if run, ok := h.App.run.(*fakeRun); ok {
		run.observe(data)
	}
	h.settle(h.step(eventsMsg{evs: []core.Event{{Type: kind, Data: data, Time: time.Now()}}}))
}

func (h *hands) dialog() view.Node {
	if nodes := h.scr.Slots[view.Dialog]; len(nodes) > 0 {
		return nodes[0]
	}
	return view.Node{}
}

func (h *hands) pick(label string) {
	h.t.Helper()
	for _, option := range h.dialog().Options {
		if strings.Contains(option.Label, label) {
			h.do(h.dialog().Do, option.ID)
			return
		}
	}
	h.t.Fatalf("no option %q in %+v", label, h.dialog())
}

// press does what a key does, with the cursor on the option on.
func (h *hands) press(key, on string) {
	h.t.Helper()
	for _, action := range append(slices.Clone(h.dialog().Actions), h.scr.Keys...) {
		if action.Key == key {
			h.do(action.Do, on)
			return
		}
	}
	h.t.Fatalf("nothing is on %s", key)
}

// openSavedModels goes to the saved models from /model.
func (h *hands) openSavedModels() {
	h.t.Helper()
	h.do("/model", "")
	h.pick("Edit saved models")
}

func (h *hands) screen() string {
	raw, err := json.Marshal(h.scr.Slots)
	if err != nil {
		h.t.Fatal(err)
	}
	return string(raw)
}

func (h *hands) sees(words ...string) {
	h.t.Helper()
	for _, word := range words {
		if !strings.Contains(h.screen(), word) {
			h.t.Errorf("no %q on the screen; the conversation is %+v, the dialog %+v", word, h.scr.Slots[view.Log], h.dialog())
		}
	}
}

func renderNodes(nodes []view.Node) string {
	var b strings.Builder
	var walk func([]view.Node)
	walk = func(nodes []view.Node) {
		for _, n := range nodes {
			b.WriteString(n.Label + " " + n.Text)
			for _, span := range n.Spans {
				b.WriteString(span.Text)
			}
			b.WriteString("\n")
			for _, row := range n.Rows {
				for _, c := range row {
					b.WriteString(c.Text + " ")
				}
				b.WriteString("\n")
			}
			walk(n.Children)
		}
	}
	walk(nodes)
	return b.String()
}

func (h *hands) foot() string {
	return renderNodes(h.scr.Slots[view.Foot])
}

func (h *hands) effect1(do string) view.Patch {
	for _, p := range slices.Backward(h.effects) {
		if p.Do == do {
			return p
		}
	}
	return view.Patch{}
}

func TestWhatIsWrittenWhileItWorksSteersOrWaits(t *testing.T) {
	h := newHands(t, nil)
	h.write("first")
	if starts := h.backend.starts(); len(starts) != 1 || starts[0].Text != "first" || !starts[0].Interactive || starts[0].Model != "test/one" {
		t.Fatalf("starts = %+v", starts)
	}
	h.run.setActivity(core.Activity{Busy: true})
	h.write("turn left")
	h.do(view.Later, "and then stop")
	h.run.setActivity(core.Activity{})
	h.write("after")
	steers, follows, _, _, _ := h.run.recorded()
	if !slices.Equal(steers, []string{"turn left"}) || !slices.Equal(follows, []string{"and then stop", "after"}) {
		t.Fatalf("steers %q, follow-ups %q", steers, follows)
	}
}

func TestInterruptingGivesTheQueueBack(t *testing.T) {
	h := newHands(t, nil)
	h.write("go")
	h.run.setActivity(core.Activity{Busy: true})
	h.run.setQueue(core.Queue{Steering: []string{"a"}, FollowUp: []string{"b"}})
	h.happen(eventQueueUpdate, core.Queue{Steering: []string{"a"}, FollowUp: []string{"b"}})
	h.sees("↳ Steering: a", "↳ Follow-up: b")
	h.press("esc", "")
	h.press("esc", "")
	if ops := h.run.recordedOps(); !slices.Equal(ops, []string{"clear", "abort"}) {
		t.Fatalf("ops = %v, want the queue taken before the run is stopped", ops)
	}
	if back := h.effect1(view.Draft); back.Text != "a\n\nb" || back.ID != "before" {
		t.Fatalf("the composer gets %+v", back)
	}
	if strings.Contains(h.screen(), "↳") {
		t.Error("the queue still shows")
	}
	h.run.setActivity(core.Activity{})
	h.settle(nil)
	if slices.ContainsFunc(h.scr.Keys, func(a view.Action) bool { return a.Key == "esc" }) {
		t.Error("there is nothing to interrupt, but esc still does")
	}
}

func permission(id string, kinds ...string) permissionPromptData {
	p := permissionPromptData{RequestID: id, ToolCall: toolview.ToolCall{Title: "rm " + id}}
	for _, kind := range kinds {
		p.Options = append(p.Options, permissionOptionData{OptionID: "o-" + kind, Name: kind, Kind: kind})
	}
	return p
}

func TestPermissionsAreAskedOneByOne(t *testing.T) {
	h := newHands(t, nil)
	h.write("go")
	h.happen(eventUIRequest, uiRequestData{RequestID: "u1", Kind: "select", Title: "Which?", Options: []string{"x", "y"}})
	h.happen(eventPermissionRequest, permission("p1", "allow_once", "reject_once"))
	h.happen(eventPermissionRequest, permission("p2", "allow_once"))
	if h.dialog().Text != "Which?" || !h.dialog().Numbered {
		t.Fatalf("dialog = %+v", h.dialog())
	}
	h.pick("y")
	if h.dialog().Label != "rm p1" {
		t.Fatalf("the permission does not come next: %+v", h.dialog())
	}
	h.press("esc", "")
	if h.dialog().Label != "rm p2" {
		t.Fatalf("dialog = %+v", h.dialog())
	}
	if slices.ContainsFunc(h.dialog().Actions, func(a view.Action) bool { return a.Key == "esc" }) {
		t.Error("a permission that cannot be rejected can be closed")
	}
	h.happen(eventPermissionResolved, permissionResolvedData{RequestID: "p2"})
	if h.dialog().ID != "" {
		t.Error("a permission answered elsewhere still shows")
	}
	if got := h.run.recordedPermissions(); len(got) != 1 || got[0] != [2]string{"p1", "o-reject_once"} {
		t.Errorf("answers = %v", got)
	}
	if got := h.run.recordedUI(); len(got) != 1 || got[0] != (fakeUICall{id: "u1", value: "y", ok: true}) {
		t.Errorf("answers = %v", got)
	}
}

func TestQuestionsTakeAnAnswerOfOnesOwn(t *testing.T) {
	h := newHands(t, nil)
	h.write("go")
	h.happen(eventUIRequest, uiRequestData{RequestID: "u1", Kind: "select", Title: "Which?", Options: []string{"x"}, Other: true})
	h.pick("Type your own answer")
	if h.dialog().Kind != view.Field || h.dialog().Lang == "" {
		t.Fatalf("dialog = %+v", h.dialog())
	}
	h.do(h.dialog().Do, "neither")
	h.happen(eventUIRequest, uiRequestData{RequestID: "u2", Kind: "secret", Title: "The password"})
	if !h.dialog().Secret {
		t.Error("a secret would show")
	}
	h.do(h.dialog().Do, "hunter2")
	h.happen(eventUIRequest, uiRequestData{RequestID: "u3", Kind: "select", Title: "Sure?", Options: []string{"yes"}})
	h.press("a", "")
	want := []fakeUICall{{"u1", "neither", true}, {"u2", "hunter2", true}}
	if got := h.run.recordedUI(); !slices.Equal(got, want) {
		t.Errorf("answers = %v, want %v", got, want)
	}
	if _, follows, _, _, _ := h.run.recorded(); !slices.Equal(follows, []string{"/afk on"}) {
		t.Errorf("going away sent %q", follows)
	}
	if strings.Contains(h.screen(), "hunter2") {
		t.Error("the secret is on the screen")
	}
	h.happen(eventUIResolved, uiResolvedData{RequestID: "u3"})
	if h.dialog().ID != "" {
		t.Error("a question that was answered still shows")
	}
}

func TestChoosingAModelPinsItAndAutomaticTakesItBack(t *testing.T) {
	h := newHands(t, nil)
	h.write("go")
	h.do("/model", "")
	auto := slices.IndexFunc(h.dialog().Options, func(o view.Option) bool { return o.ID == autoModelID })
	if h.dialog().Cursor != "test/one" || !h.dialog().Filter || auto < 0 || !h.dialog().Options[auto].Current {
		t.Fatalf("dialog = %+v", h.dialog())
	}
	h.pick("two")
	h.sees("(test) two")
	h.do("/model", "")
	h.do(h.dialog().Do, autoModelID)
	_, _, models, _, _ := h.run.recorded()
	if !slices.Equal(models, []string{"test/two"}) || h.run.recordedUnpins() != 1 {
		t.Errorf("models = %v, unpins = %d", models, h.run.recordedUnpins())
	}
	h.do("/model", "")
	h.press("ctrl+s", "test/two")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "setchain home=test/two") {
		t.Errorf("calls = %v", calls)
	}
}

func TestEffortsAreCycledAndKept(t *testing.T) {
	h := newHands(t, nil)
	h.press("shift+tab", "")
	if !strings.Contains(h.foot(), "• high") {
		t.Errorf("foot = %s", h.foot())
	}
	h.do("/thinking", "")
	h.press("ctrl+s", "low")
	if got := h.cfg.value("default.effort"); got != "low" {
		t.Errorf("default.effort = %q", got)
	}
}

func TestSettingsAreChangedInPlace(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.seed("fs.advertise", "false").seed("default.effort", "medium").seed("add_dirs", `["/a","/b"]`).
			seedDefault("afk.risk").seedFlag("log.level", "info", "--log-level")
	})
	h.do("/settings", "")
	h.do(h.dialog().Do, "fs.advertise")
	if h.cfg.value("fs.advertise") != "true" || h.dialog().Cursor != "fs.advertise" {
		t.Errorf("fs.advertise = %q, cursor at %q", h.cfg.value("fs.advertise"), h.dialog().Cursor)
	}
	h.press("ctrl+r", "default.effort")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "unset default.effort") {
		t.Errorf("calls = %v", calls)
	}

	h.do(h.dialog().Do, "afk.risk")
	if d := h.dialog(); d.Cursor != "high" {
		t.Fatalf("a choice opens its options: %+v", d)
	}
	h.pick("low")
	if h.cfg.value("afk.risk") != "low" || h.dialog().Cursor != "afk.risk" {
		t.Errorf("afk.risk = %q, cursor at %q", h.cfg.value("afk.risk"), h.dialog().Cursor)
	}

	h.do(h.dialog().Do, "add_dirs")
	h.pick("/a")
	if got := h.cfg.value("add_dirs"); got != `["/b"]` {
		t.Errorf("add_dirs after removing /a = %s", got)
	}
	h.pick("add")
	h.do(h.dialog().Do, "/c, /d")
	if got := h.cfg.value("add_dirs"); got != `["/b","/c","/d"]` {
		t.Errorf("add_dirs after adding = %s", got)
	}
	h.press("esc", "")
	if d := h.dialog(); d.Label != "Settings" || d.Cursor != "add_dirs" {
		t.Fatalf("esc goes back to the settings: %+v", d)
	}

	h.do(h.dialog().Do, "log.level")
	h.pick("debug")
	h.sees("for this process; the saved value applies next start")
}

func TestSettingsListsByOwnSection(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.seedDefault("tui.mouse").seedDefault("default.effort").seedDefault("storage.keep_logs")
	})
	h.do("/settings", "")
	var groups, labels []string
	for _, option := range h.dialog().Options {
		if option.Group != "" {
			groups = append(groups, option.Group)
		}
		labels = append(labels, option.Label+"="+option.Detail)
	}
	if want := []string{"Models", "Storage and backups", "Interface"}; !slices.Equal(groups, want) {
		t.Errorf("groups = %q, want %q", groups, want)
	}
	if !slices.Contains(labels, "Keep logs for=30 days") || !slices.Contains(labels, "Model=auto") {
		t.Errorf("rows = %q", labels)
	}
}

func TestKeysAreStoredAndNeverShown(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{{Name: "openai", Label: "OpenAI", Kind: "api", EnvVar: "OPENAI_API_KEY"}}
	})
	h.do("/login", "")
	h.pick("OpenAI")
	if !h.dialog().Secret {
		t.Fatalf("dialog = %+v", h.dialog())
	}
	h.do(h.dialog().Do, "sk-very-secret")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "login openai") {
		t.Errorf("calls = %v", calls)
	}
	if strings.Contains(h.screen(), "sk-very-secret") {
		t.Error("the key is on the screen")
	}
	h.do("/logout", "")
	h.pick("openai")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "logout openai") {
		t.Errorf("calls = %v", calls)
	}
}

func TestSignInOpensThePageAndTakesTheCode(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.agyReady, cfg.agyURL, cfg.agyEmail = true, "https://accounts.example.test/auth?x=1", "me@example.com"
	})
	h.do("/login", "antigravity")
	if d := h.dialog(); d.URL != "https://accounts.example.test/auth?x=1" || !d.Open {
		t.Fatalf("dialog = %+v", d)
	}
	h.do(h.dialog().Do, "the-code")
	h.sees("Connected as me@example.com")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "agycomplete the-code") {
		t.Errorf("calls = %v", calls)
	}
}

func TestClaudeLoginRoutesByWay(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.claudeReady = true
		cfg.providers = []settings.ProviderStatus{{Name: "anthropic", Label: "Anthropic", Kind: "api", EnvVar: "ANTHROPIC_API_KEY"}}
	})
	h.do("/login", "")
	if opts := h.dialog().Options; slices.ContainsFunc(opts, func(o view.Option) bool { return o.ID == "claude-oauth" }) {
		t.Fatalf("/login lists a separate claude-oauth row: %+v", opts)
	}
	claude := 0
	for _, o := range h.dialog().Options {
		if o.ID == "claude" {
			claude++
			if o.Label != "Sign in: Claude" {
				t.Errorf("claude row labelled %q, want Sign in: Claude", o.Label)
			}
		}
	}
	if claude != 1 {
		t.Fatalf("/login lists %d Claude rows, want one: %+v", claude, h.dialog().Options)
	}
	h.do(h.dialog().Do, "claude")
	if h.dialog().Kind != view.List {
		t.Fatalf("/login claude opened %+v, want a way picker", h.dialog())
	}
	var labels []string
	for _, o := range h.dialog().Options {
		labels = append(labels, o.Label)
	}
	if !slices.Contains(labels, "Claude subscription") || !slices.Contains(labels, "Claude OAuth token") {
		t.Fatalf("ways = %q, want both Claude ways", labels)
	}
}

func TestLoginRoutesClaudeTokenAndAnthropicKey(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.claudeReady = true
		cfg.providers = []settings.ProviderStatus{{Name: "anthropic", Label: "Anthropic", Kind: "api", EnvVar: "ANTHROPIC_API_KEY"}}
	})
	h.do("/login", "claude-oauth-token")
	if d := h.dialog(); d.Kind != view.Field || !d.Secret || d.Label != "Sign in: Claude OAuth token" {
		t.Fatalf("dialog = %+v, want a secret ask for the Claude OAuth token", d)
	}
	h.do("/login", "anthropic")
	if d := h.dialog(); d.Kind != view.Field || !d.Secret || d.Label != "Anthropic API key" {
		t.Fatalf("dialog = %+v, want the Anthropic API key prompt", d)
	}
}

func TestPoolsOfModelsAreEdited(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.seedChain("home", "test/one")
	})
	h.openSavedModels()
	h.pick("Home")
	h.pick("+ Add a model")
	h.pick("two")
	h.pick("session effort")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "setchain home=test/one,test/two") {
		t.Errorf("calls = %v", calls)
	}
	if h.dialog().Kind != view.List {
		t.Errorf("the pool's menu does not come back: %+v", h.dialog())
	}
}

func TestAPoolEntryRunsAtTheEffortChosenForIt(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.seedChain("reviewer", "test/one")
	})
	h.openSavedModels()
	h.pick("Reviewer")
	h.pick("+ Add a model")
	h.pick("two")
	if d := h.dialog(); d.Label != "Effort for two" || d.Options[0].Label != "model default" || !d.Options[0].Current {
		t.Fatalf("dialog = %+v, want the effort asked with the model's default first", d)
	}
	h.pick("xhigh")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "setchain reviewer=test/one,test/two:xhigh") {
		t.Fatalf("calls = %v", calls)
	}
	h.pick("2. two")
	h.pick("Change effort")
	if d := h.dialog(); !slices.ContainsFunc(d.Options, func(o view.Option) bool { return o.ID == "xhigh" && o.Current }) {
		t.Fatalf("dialog = %+v, want xhigh marked as the level now", d)
	}
	h.pick("low")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "setchain reviewer=test/one,test/two:low") {
		t.Fatalf("calls = %v", calls)
	}
	h.do(h.dialog().Actions[len(h.dialog().Actions)-1].Do, "")
	if !strings.Contains(h.screen(), "one → two · low") {
		t.Errorf("the pool does not show its efforts: %s", h.screen())
	}
}

func TestAPoolIsReorderedAndTrimmedByKeys(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.seedChain("home", "test/one", "test/two")
	})
	h.openSavedModels()
	h.pick("Home")
	h.press("alt+up", "entry:1")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "setchain home=test/two,test/one") {
		t.Fatalf("calls = %v", calls)
	}
	if d := h.dialog(); d.Label != "Home models" || d.Cursor != "entry:0" {
		t.Fatalf("dialog = %+v, want the pool again with the cursor on the moved model", d)
	}
	h.press("ctrl+x", "entry:1")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "setchain home=test/two") {
		t.Fatalf("calls = %v", calls)
	}
	h.press("esc", "")
	if d := h.dialog(); d.Label != "Models" {
		t.Fatalf("esc led to %+v, want the list of every part", d)
	}
	h.press("esc", "")
	if d := h.dialog(); d.Label != modelSelectorTitle {
		t.Fatalf("esc led to %+v, want /model again", d)
	}
}

func TestEachScopeOfModelsIsHeadedOnce(t *testing.T) {
	h := newHands(t, nil)
	h.openSavedModels()
	seen := map[string]bool{}
	for _, o := range h.dialog().Options {
		if o.Group == "" {
			continue
		}
		if seen[o.Group] {
			t.Fatalf("%q heads more than one row: %+v", o.Group, h.dialog().Options)
		}
		seen[o.Group] = true
	}
	if len(seen) < 2 {
		t.Fatalf("groups = %v, want one per scope", seen)
	}
}

func TestToolsShowWhatTheyDid(t *testing.T) {
	h := newHands(t, nil)
	h.write("go")
	h.happen(eventToolCall, map[string]any{"toolCallId": "t1", "title": "Run mcp_workflow_edit_file", "status": "in_progress", "rawInput": map[string]string{"path": "a.go"}})
	tool := func() view.Node { return h.scr.Slots[view.Log][len(h.scr.Slots[view.Log])-1] }
	if tool().State != view.Running || tool().Label != "edit_file" || tool().Detail != "a.go" || tool().Since == 0 {
		t.Fatalf("tool = %+v", tool())
	}
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,2 @@\n one\n-two\n+three\n"
	h.happen(eventToolCallUpdate, map[string]any{"toolCallId": "t1", "status": "completed", "rawOutput": diff})
	if n := tool(); n.State != view.Done || len(n.Children) != 1 || n.Children[0].Kind != view.Diff || len(n.Children[0].Lines) != 3 || n.Children[0].Label != "Updated a.go with 1 addition and 1 removal" {
		t.Fatalf("tool = %+v", n)
	}
	h.happen(eventToolCall, map[string]any{"toolCallId": "t2", "title": "shell", "status": "failed", "rawOutput": diff})
	if n := tool(); n.State != view.Failed || n.Children[0].Kind != view.Code || n.Children[0].Tone != view.Error {
		t.Fatalf("a failure shows as %+v", n)
	}
	h.happen(eventToolCall, map[string]any{"toolCallId": "t3", "title": "lost", "status": "in_progress"})
	h.settle(h.step(statusPollMsg{gen: h.gen}))
	h.settle(h.step(statusPollMsg{gen: h.gen}))
	if n := tool(); n.State != view.Failed {
		t.Errorf("what never ended still runs: %+v", n)
	}
}

func TestWorkersKeepToTheirOwnBlock(t *testing.T) {
	h := newHands(t, nil)
	h.write("go")
	var events []core.Event
	step := func(worker string, data workerActivityData) {
		data.Worker, data.Label = worker, "Scout "+worker
		h.run.observe(data)
		events = append(events, core.Event{Type: eventWorkerActivity, Data: data, Time: time.Now()})
	}
	step("a", workerActivityData{Kind: "thinking", Text: "hm", Model: "cheap/mini"})
	step("b", workerActivityData{Kind: "text", Text: "found it"})
	step("a", workerActivityData{Kind: "tool", ID: "1", Name: "grep", Text: `{"pattern":"x"}`})
	step("a", workerActivityData{Kind: "result", ID: "1", Text: "x.go:1"})
	for i := range chatlog.MaxSteps + 1 {
		step("a", workerActivityData{Kind: "text", Text: fmt.Sprint("step ", i)})
	}
	step("b", workerActivityData{Done: true, Summary: "all good"})
	h.settle(h.step(eventsMsg{evs: events}))
	log := h.scr.Slots[view.Log]
	a, b := log[len(log)-2], log[len(log)-1]
	if a.State != view.Running || a.Detail != "1 tool use" || len(a.Children) != chatlog.MaxSteps || a.Children[chatlog.MaxSteps-1].Text != fmt.Sprint("step ", chatlog.MaxSteps) {
		t.Errorf("a = %q %q with %d steps", a.State, a.Detail, len(a.Children))
	}
	if b.State != view.Done || b.Text != "all good" || len(b.Children) != 1 {
		t.Errorf("b = %+v", b)
	}
}

func TestTheFootSaysWhereAndHowMuch(t *testing.T) {
	h := newHands(t, func(_ *Options, b *fakeBackend, _ *fakeConfig) {
		b.quota = []core.Quota{{Model: "test/one", Group: "test/plan", Buckets: []agent.QuotaBucket{{Window: "weekly", Remaining: 0.5}, {Window: "5h", Remaining: 0.08}}}}
	})
	h.write("go")
	h.run.setActivity(core.Activity{Busy: true, Usage: core.Usage{Input: 12_300, Output: 900, Context: 80, Window: 100}})
	h.settle(nil)
	foot := h.foot()
	for _, want := range []string{"~/project (main)", "↑12.3k", "↓900", "80%/100", "(test) one • medium", "Test plan: 92% of 5-hour limit used"} {
		if !strings.Contains(foot, want) {
			t.Errorf("no %q in %s", want, foot)
		}
	}
	h.sees("Approaching the 5h usage limit")
}

func TestThePlaceAndTheWorkflowFollowTheRun(t *testing.T) {
	h := newHands(t, nil)
	h.write("/ops look at the server")
	if starts := h.backend.starts(); starts[0].WorkflowType != "ops" || starts[0].Text != "look at the server" {
		t.Errorf("task = %+v", starts[0])
	}
	h.happen(eventTransition, transitionData{Active: true, Label: "Execute"})
	h.run.setActivity(core.Activity{Busy: true})
	h.settle(nil)
	h.sees("Transitioning to Execute…")
	h.happen(eventStageUpdate, stageUpdateData{Name: "Execute"})
	h.happen(eventTurnStart, turnStartData{Model: "test/two"})
	h.happen(eventMessageChunk, agent.TextChunk{Content: acp.TextBlock("hi")})
	h.sees("Stage: Execute", "◆ (test) two", workVerb(h.workStart)+"…")
	if foot := h.foot(); !strings.Contains(foot, "◆ Ops") || !strings.Contains(foot, "• Execute") {
		t.Errorf("foot = %s, want the run's workflow and stage", foot)
	}
	h.run.setActivity(core.Activity{Busy: true, WaitingForUser: true})
	h.settle(nil)
	h.sees("Your turn: answer the question above")
}

func TestAMixedCaseWorkflowCommandWithATaskStartsHome(t *testing.T) {
	h := newHands(t, nil)
	h.write("/Coding fix x")
	starts := h.backend.starts()
	if len(starts) != 1 || starts[0].WorkflowType != "" || starts[0].Text != "/Coding fix x" {
		t.Fatalf("starts = %+v; want one home task with text %q because /Coding is not a workflow", starts, "/Coding fix x")
	}
}

func TestAMixedCaseWorkflowCommandWithoutATaskStartsHome(t *testing.T) {
	h := newHands(t, nil)
	h.write("/Coding")
	starts := h.backend.starts()
	if len(starts) != 1 || starts[0].WorkflowType != "" || starts[0].Text != "/Coding" {
		t.Fatalf("starts = %+v; want one home task with text %q because /Coding is not a workflow", starts, "/Coding")
	}
}

func TestAProjectWorkflowStartsFromTheFirstMessage(t *testing.T) {
	const (
		name  = "release-check"
		title = "Release check"
		task  = "check the release"
	)
	t.Setenv("HOME", t.TempDir())
	project := t.TempDir()
	manifest := "document:\n  dsl: 2.0.0\n  name: release-check\n  title: Release check\n  summary: Check a release.\nprompt: Check the release.\ntools: [read_file]\n"
	must.OK(t, os.MkdirAll(filepath.Join(project, ".endmin", "workflows"), 0o755))
	must.OK(t, os.WriteFile(filepath.Join(project, ".endmin", "workflows", name+".workflow.yaml"), []byte(manifest), 0o600))
	h := newHands(t, func(o *Options, _ *fakeBackend, _ *fakeConfig) {
		o.Cwd = project
	})
	if !slices.ContainsFunc(h.commands(), func(c command) bool { return c.name == "/"+name && strings.Contains(c.desc, title) }) {
		t.Fatalf("commands = %+v; want /%s with the title %q", h.commands(), name, title)
	}
	h.write("/" + name + " " + task)
	starts := h.backend.starts()
	if len(starts) != 1 || starts[0].WorkflowType != name || starts[0].Text != task {
		t.Fatalf("starts = %+v; want one task in %s with text %q", starts, name, task)
	}
	h.happen(eventTurnEnd, nil)
	h.run.setActivity(core.Activity{})
	h.settle(nil)
	if foot := h.foot(); !strings.Contains(foot, title) {
		t.Fatalf("foot = %q; want the workflow title %q", foot, title)
	}
	h.do("/session", "")
	h.sees("workflow: " + title)
}

func TestARunThatGoesOnIsContinued(t *testing.T) {
	info := core.RunInfo{Text: "Fix the parser", Cwd: "/home/tester/project", Started: time.Now()}
	h := newHands(t, func(o *Options, b *fakeBackend, _ *fakeConfig) {
		o.Continue = true
		b.live = []core.State{{RunID: "run-1", Info: info}, {RunID: "other", Info: core.RunInfo{Cwd: "/elsewhere"}}}
		b.run.past = []core.Event{{Type: eventMessageChunk, Data: agent.TextChunk{Content: acp.TextBlock("It is fixed.")}}}
	})
	h.sees("Fix the parser", "It is fixed.")
	if n := len(h.backend.starts()); n != 0 {
		t.Errorf("%d runs were started", n)
	}
	h.run.state = core.State{RunID: "run-1"}
	h.do("/resume", "")
	h.sees("Resume session (all folders)", "/elsewhere")
	h.press("esc", "")
	h.do("/new", "")
	if h.run.closeCalls != 1 {
		t.Errorf("the run was closed %d times", h.run.closeCalls)
	}
	if strings.Contains(h.screen(), "It is fixed.") {
		t.Error("the old conversation still shows")
	}
}

func TestSavedRunsAreListedWithThoseGoingOn(t *testing.T) {
	h := newHands(t, func(o *Options, b *fakeBackend, _ *fakeConfig) {
		o.Resume, o.Prompt = true, "go on"
		b.live = []core.State{{RunID: "live", Info: core.RunInfo{Text: "Now", Cwd: o.Cwd}}}
		b.stored = []core.StoredRun{{ID: "kept", Title: "Before", Info: core.RunInfo{Cwd: o.Cwd}, Updated: time.Now()}}
	})
	d := h.dialog()
	if len(d.Options) != 2 || d.Options[0].ID != "run:live" || d.Options[1].ID != "saved:kept" {
		t.Fatalf("options = %+v", d.Options)
	}
	h.pick("Before")
	if _, follows, _, _, _ := h.run.recorded(); !slices.Equal(follows, []string{"go on"}) {
		t.Errorf("the prompt went as %q", follows)
	}
}

func TestAStartThatFailsSaysWhy(t *testing.T) {
	h := newHands(t, func(_ *Options, b *fakeBackend, _ *fakeConfig) { b.startErr = errors.New("no runnable model") })
	h.write("go")
	h.sees("no runnable model")
	if len(h.scr.Slots[view.Doing]) != 0 {
		t.Error("it still says it works")
	}
}

func TestARunStartedForASessionThatIsGoneIsClosed(t *testing.T) {
	h := newHands(t, nil)
	_, sub := h.run.Attach()
	h.settle(h.step(runStartedMsg{run: h.run, sub: sub, gen: h.gen - 1}))
	if h.run.closeCalls != 1 || h.App.run != nil {
		t.Errorf("closed %d times; the app shows it: %v", h.run.closeCalls, h.App.run != nil)
	}
}

func TestNamesAndCommands(t *testing.T) {
	h := newHands(t, nil)
	h.write("/name")
	h.sees("usage: /name")
	h.write("/name Parser work")
	h.write("go")
	if !slices.Equal(h.run.titles, []string{"Parser work"}) {
		t.Errorf("titles = %q", h.run.titles)
	}
	if h.scr.Title != "Parser work · endmin" {
		t.Errorf("title = %q", h.scr.Title)
	}
	h.write("/hotkeys")
	h.sees("ctrl+l", "/model")
	h.write("/copy")
	h.sees("there is no answer to copy")
	h.write("/mouse")
	if h.effect1(view.Mouse).Text != "off" {
		t.Error("the mouse is still on")
	}
	h.write("/quit")
	if h.effect1(view.Quit).Do == "" {
		t.Error("/quit does not quit")
	}
	if h.run.closeCalls != 0 {
		t.Error("quitting ends the run")
	}
}

func TestSettingsOpenTheModelDialogsAndComeBack(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.seedDefault("tui.mouse")
		cfg.providers = []settings.ProviderStatus{{Name: "openai", Label: "OpenAI", Kind: "api", Configured: true}}
	})
	h.do("/settings", "")
	h.do(h.dialog().Do, linkLogin)
	if d := h.dialog(); d.Label == "Settings" {
		t.Fatalf("sign in did not open: %+v", d)
	}
	h.press("esc", "")
	if d := h.dialog(); d.Label != "Settings" || d.Cursor != linkLogin {
		t.Fatalf("esc goes back to the settings: %+v", d)
	}
	h.press("esc", "")
	if d := h.dialog(); d.Label != "" {
		t.Fatalf("esc on the settings closes them: %+v", d)
	}
}

func TestTheUserIsToldWhenTheWorkWaitsOrStops(t *testing.T) {
	h := newHands(t, nil)
	notes := func() []string {
		var out []string
		for _, p := range h.effects {
			if p.Do == view.Notify {
				out = append(out, p.Text)
			}
		}
		h.effects = nil
		return out
	}
	h.write("fix the parser")
	h.run.setActivity(core.Activity{Busy: true})
	h.settle(nil)
	if got := notes(); len(got) != 0 {
		t.Errorf("told %q when the work started", got)
	}
	h.run.setActivity(core.Activity{Busy: true, WaitingForUser: true})
	h.settle(nil)
	h.settle(nil)
	if got := notes(); !slices.Equal(got, []string{"Waiting for your answer"}) {
		t.Errorf("told %q while waiting", got)
	}
	h.run.setActivity(core.Activity{})
	h.settle(nil)
	if got := notes(); !slices.Equal(got, []string{"Done"}) {
		t.Errorf("told %q when it stopped", got)
	}
}

// The foot shows the workflows waiting below the one in front, and how many
// leases the harness keeps, which opens /leases.
func TestTheFootShowsTheStackAndTheLeases(t *testing.T) {
	h := newHands(t, nil)
	h.write("go")
	h.run.setActivity(core.Activity{Workflow: "ops", Leases: 2, Stack: []core.StackFrame{{Workflow: "home", Title: "Home"}, {Workflow: "coding", Title: "Coding"}, {Workflow: "ops", Title: "Ops"}}})
	h.settle(nil)
	foot := h.foot()
	for _, want := range []string{"◆ Home › Coding › Ops", "2 leases"} {
		if !strings.Contains(foot, want) {
			t.Errorf("no %q in %s", want, foot)
		}
	}
}

func TestInterruptingTakesEscTwice(t *testing.T) {
	h := newHands(t, nil)
	now := time.Now()
	h.App.now = func() time.Time { return now }
	h.write("go")
	h.run.setActivity(core.Activity{Busy: true})
	h.settle(nil)
	aborts := func() int { _, _, _, _, n := h.run.recorded(); return n }
	h.press("esc", "")
	if aborts() != 0 {
		t.Fatal("one esc interrupted the run")
	}
	h.sees(interruptAgain)
	now = now.Add(interruptWindow + time.Second)
	h.press("esc", "")
	if aborts() != 0 {
		t.Fatal("an esc long after the first interrupted the run")
	}
	h.press("esc", "")
	if aborts() != 1 {
		t.Fatalf("aborts = %d after esc twice, want 1", aborts())
	}
}
