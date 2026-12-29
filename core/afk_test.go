package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/away"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type awayFixture struct {
	*hostFixture
	t      *testing.T
	desk   *changeDesk
	model  *chatServer
	answer string
}

// newAwayFixture is a session whose primary model answers questions with
// answer. The desk never answers: it stands for an empty chair.
func newAwayFixture(t *testing.T, limit string) *awayFixture {
	t.Helper()
	f := &awayFixture{t: t, desk: &changeDesk{silent: true}, answer: `{"reason":"it is what they asked for","choice":1}`}
	model, srv := newChatServer(t, func(int, map[string]any) string { return chatReply(f.answer, false) })
	t.Setenv("TEST_API_KEY", "key")
	f.model = model
	f.hostFixture = newFixture(t, func(opts *Options) {
		opts.HasUI, opts.TypeChosen, opts.UITimeout = true, true, 20*time.Second
		opts.Events = f.desk.sink
		opts.Models = workerConfig(srv.URL)
		opts.Models.Roles = map[spec.Role][]string{spec.Home: {"test/worker-model"}}
		opts.AwayRisk = func() string { return limit }
	})
	f.desk.host = f.host
	return f
}

func (f *awayFixture) asked(index int) string {
	f.t.Helper()
	data, err := json.Marshal(f.model.request(index))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

func TestAwayThePrimaryModelAnswersWithinTheRiskLimit(t *testing.T) {
	f := newAwayFixture(t, "medium")
	f.host.setRequest("set up the linter")
	f.host.requestAway("")
	options := []string{"Install it", "Go on without it"}
	if answer, ok := f.host.Select(risk.With(t.Context(), risk.Medium), "Install golangci-lint?", options); !ok || answer != "Install it" {
		t.Fatalf("answer = %q, %v", answer, ok)
	}
	if asked := f.asked(0); !strings.Contains(asked, "Install golangci-lint?") || !strings.Contains(asked, "set up the linter") || !strings.Contains(asked, "2. Go on without it") {
		t.Fatalf("the model was asked %s", asked)
	}
	for _, ctx := range []context.Context{risk.With(t.Context(), risk.High), risk.With(t.Context(), risk.Extreme), t.Context()} {
		if answer, ok := f.host.Select(ctx, "Push to main?", options); ok {
			t.Fatalf("a riskier question was answered %q", answer)
		}
	}
	if f.model.count() != 1 {
		t.Fatalf("the model saw %d questions, want 1", f.model.count())
	}
	if notes := f.host.takeNotes(); !strings.Contains(notes, "The user went away") || !strings.Contains(notes, "“Push to main?” was declined") {
		t.Fatalf("notes = %q", notes)
	}
	f.host.requestAway("extreme")
	if _, ok := f.host.Select(risk.With(t.Context(), risk.Extreme), "Push to main?", options); !ok {
		t.Fatal("the limit for this absence was not used")
	}
	f.host.requestAway("off")
	report := f.desk.last(t, &f.desk.notices, "Welcome back")
	if !strings.Contains(report, "“Install golangci-lint?”: Install it. it is what they asked for") || !strings.Contains(report, "Push to main?: high risk") {
		t.Fatalf("report = %s", report)
	}
	f.host.requestAway("everything")
	f.desk.last(t, &f.desk.notices, away.Usage)
	if f.host.Away() {
		t.Fatal("an unknown level turned it on")
	}
}

func TestAwayAnswersOutsideReadsWithinTheRiskLimitOnly(t *testing.T) {
	f := newAwayFixture(t, "medium")
	outside := testkit.OutsideTempDir(t)
	notes := filepath.Join(outside, "notes.md")
	if err := os.WriteFile(notes, []byte("notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.host.requestAway("medium")
	if err := f.host.workspaces.Allowed(t.Context(), notes, guard.ReadAccess); err != nil {
		t.Fatalf("a read within the limit was declined: %v", err)
	}
	if f.model.count() != 1 {
		t.Fatalf("the model saw %d questions for the read, want 1", f.model.count())
	}
	if err := f.host.workspaces.Allowed(t.Context(), filepath.Join(outside, "out.md"), guard.WriteAccess); err == nil {
		t.Fatal("a write above the limit was answered, want it declined")
	}
	if f.model.count() != 1 {
		t.Fatalf("the model saw %d questions after a write above the limit, want still 1", f.model.count())
	}
}

func TestAwayNoModelIsAskedAboutSecrets(t *testing.T) {
	f := newAwayFixture(t, "extreme")
	f.host.requestAway("on")
	for range 5 {
		if err := f.host.vault.Ask(t.Context(), "db_password", "to log in"); !errors.Is(err, secrets.ErrSecretAway) {
			t.Fatalf("err = %v", err)
		}
	}
	if _, ok := (operator{f.host}).Select(t.Context(), "Is this a secret? ghp_…f3k2", []string{"Hide it", "It is not a secret"}); ok {
		t.Fatal("someone answered whether it is a secret")
	}
	if f.model.count() != 0 {
		t.Fatalf("the model was asked: %s", f.asked(0))
	}
	f.host.requestAway("")
	report := f.desk.last(t, &f.desk.notices, "Welcome back")
	if strings.Count(report, "db_password") != 1 || !strings.Contains(report, "1 question whether something is a secret") {
		t.Fatalf("report = %s", report)
	}
}

func TestAwayDoesNotAnswerTheSameQuestionForEver(t *testing.T) {
	f := newAwayFixture(t, "extreme")
	f.host.requestAway("on")
	answered := 0
	for range 10 {
		if _, ok := f.host.Select(t.Context(), "Try again?", []string{"Yes", "No"}); ok {
			answered++
		}
	}
	if answered != away.Same || f.model.count() != away.Same {
		t.Fatalf("answered %d times, asked %d", answered, f.model.count())
	}
	f.answer = "I would rather not say"
	if _, ok := f.host.Select(t.Context(), "Something else?", []string{"Yes", "No"}); ok {
		t.Fatal("an answer was made up")
	}
	// The model asking the user is told to decide, at no cost.
	before := f.model.count()
	text, err := askUserTool(f.host).Run(t.Context(), json.RawMessage(`{"question":"Tabs or spaces?","options":["Tabs","Spaces"]}`))
	if err != nil || !strings.Contains(text, "left this decision to you") || f.model.count() != before {
		t.Fatalf("ask_user = %q, %v", text, err)
	}
}

// The model hears that the user left within the turn it is in, with its next
// tool result, and the news never starts a turn of its own.
func TestAwayTakesOverInTheMiddleOfATurn(t *testing.T) {
	f := newAwayFixture(t, "high")
	answers := make(chan string, 1)
	told := make(chan []string, 1)
	f.fake.SetScript(testkit.Script{PromptHook: func(ctx context.Context, prompt acp.PromptParams) {
		if strings.Contains(testkit.PromptText(prompt), "work") {
			answer, _ := f.host.Select(ctx, "Apply the plan?", []string{"Apply it", "Reject it"})
			answers <- answer
			told <- f.host.takeSteering(f.host.SessionID())
		}
	}})
	if err := f.host.Input(t.Context(), "work", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.desk.last(t, &f.desk.shown, "Apply the plan?")
	if err := f.host.Input(t.Context(), "/afk", DeliverAsSteer); err != nil {
		t.Fatal(err)
	}
	select {
	case answer := <-answers:
		if answer != "Apply it" {
			t.Fatalf("answer = %q", answer)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the question on screen was not taken over")
	}
	f.desk.last(t, &f.desk.dropped, "ui-")
	if texts := <-told; !strings.Contains(strings.Join(texts, "\n"), "The user went away") {
		t.Fatalf("the next tool result carried %q, want the model told the user went away", texts)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return !f.host.queue.Busy() }, "the turn to end")
	if prompts := f.prompts(); len(prompts) != 1 {
		t.Fatalf("prompts = %q, want no turn started only to tell the model", prompts)
	}
}

func TestAwayATurnThatEndsWithAQuestionGoesOn(t *testing.T) {
	f := newAwayFixture(t, "high")
	f.fake.SetScript(testkit.Script{MessageChunks: []string{"I can also fix the tests. **Shall I?**"}})
	f.host.requestAway("on")
	if err := f.host.Input(t.Context(), "look at it", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	nudges := func() int {
		n := 0
		for _, prompt := range f.prompts() {
			if strings.Contains(prompt, away.Nudge) {
				n++
			}
		}
		return n
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return nudges() == 1 && !f.host.queue.Busy() }, "the model to be told to go on")
	if len(f.prompts()) != 2 {
		t.Fatalf("prompts = %q, want the start prompt and one nudge", f.prompts())
	}
}

func TestAwayCompletedToolRearmsTheNudge(t *testing.T) {
	f := newAwayFixture(t, "high")
	f.host.requestAway("on")
	if !f.host.away.TakeNudge() {
		t.Fatal("the first nudge was refused")
	}
	completed := acp.ToolCallUpdate{ToolCallID: "call-done", Kind: acp.ToolKindRead, Status: acp.ToolStatusCompleted}
	f.host.observe(agent.Event{Type: agent.EventToolCallUpdate, SessionID: f.host.SessionID(), Data: completed})
	if !f.host.away.TakeNudge() {
		t.Fatal("a completed tool call did not re-arm the away nudge")
	}
}

func TestAwayUnfinishedOrFailedToolDoesNotRearmTheNudge(t *testing.T) {
	f := newAwayFixture(t, "high")
	f.host.requestAway("on")
	if !f.host.away.TakeNudge() {
		t.Fatal("the first nudge was refused")
	}
	session := f.host.SessionID()
	pending := acp.ToolCallUpdate{ToolCallID: "call-pending", Kind: acp.ToolKindExecute, Status: acp.ToolStatusPending}
	f.host.observe(agent.Event{Type: agent.EventToolCall, SessionID: session, Data: pending})
	inProgress := acp.ToolCallUpdate{ToolCallID: "call-running", Kind: acp.ToolKindExecute, Status: acp.ToolStatusInProgress}
	f.host.observe(agent.Event{Type: agent.EventToolCallUpdate, SessionID: session, Data: inProgress})
	failed := acp.ToolCallUpdate{ToolCallID: "call-denied", Kind: acp.ToolKindExecute, Status: acp.ToolStatusFailed}
	f.host.observe(agent.Event{Type: agent.EventToolCallUpdate, SessionID: session, Data: failed})
	if f.host.away.TakeNudge() {
		t.Fatal("an unfinished or refused tool call re-armed the away nudge")
	}
}

func TestAwayAnswersPermissionPrompts(t *testing.T) {
	f := newAwayFixture(t, "low")
	f.host.requestAway("on")
	request := agent.PermissionRequest{Request: acp.PermissionRequest{ToolCall: acp.ToolCallUpdate{Title: "make", Kind: acp.ToolKindExecute}}}
	if decision := f.host.away.DecidePermission(t.Context(), request); decision.Verdict != agent.VerdictReject || f.model.count() != 0 {
		t.Fatalf("decision = %+v", decision)
	}
	f.host.requestAway("medium")
	if decision := f.host.away.DecidePermission(t.Context(), request); decision.Verdict != agent.VerdictAllow {
		t.Fatalf("decision = %+v", decision)
	}
}

func (f *awayFixture) prompts() []string {
	var out []string
	for _, prompt := range f.fake.Prompts() {
		out = append(out, testkit.PromptText(prompt))
	}
	return out
}

func TestComingBackIsNotedForTheNextPromptAndAnUndoneAbsenceSaysNothing(t *testing.T) {
	f := newAwayFixture(t, "high")
	f.host.requestAway("on")
	f.host.requestAway("off")
	if notes := f.host.takeNotes(); notes != "" {
		t.Fatalf("notes = %q, want nothing for an absence the model never heard of", notes)
	}
	f.host.requestAway("on")
	if notes := f.host.takeNotes(); !strings.Contains(notes, "The user went away") {
		t.Fatalf("notes = %q, want the absence", notes)
	}
	f.host.requestAway("off")
	if notes := f.host.takeNotes(); !strings.Contains(notes, strings.TrimSpace(away.BackNote)[:20]) {
		t.Fatalf("notes = %q, want the return", notes)
	}
	if prompts := f.prompts(); len(prompts) != 0 {
		t.Fatalf("prompts = %q, want no turn started by a note", prompts)
	}
}

func TestAwayComingBackBeforeTheModelChoseGivesTheQuestionBack(t *testing.T) {
	asking, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	desk := &changeDesk{silent: true}
	_, srv := newChatServer(t, func(int, map[string]any) string {
		asking <- struct{}{}
		<-release
		return chatReply(`{"reason":"it is what they asked for","choice":1}`, false)
	})
	t.Setenv("TEST_API_KEY", "key")
	f := newFixture(t, func(opts *Options) {
		opts.HasUI, opts.TypeChosen, opts.UITimeout = true, true, 20*time.Second
		opts.Events = desk.sink
		opts.Models = workerConfig(srv.URL)
		opts.Models.Roles = map[spec.Role][]string{spec.Home: {"test/worker-model"}}
		opts.AwayRisk = func() string { return "high" }
	})
	desk.host = f.host
	answers := make(chan string, 1)
	f.fake.SetScript(testkit.Script{PromptHook: func(ctx context.Context, prompt acp.PromptParams) {
		if strings.Contains(testkit.PromptText(prompt), "work") {
			answer, _ := f.host.Select(ctx, "Apply the plan?", []string{"Apply it", "Reject it"})
			answers <- answer
		}
	}})
	if err := f.host.Input(t.Context(), "work", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	desk.last(t, &desk.shown, "Apply the plan?")
	if err := f.host.Input(t.Context(), "/afk on", DeliverAsSteer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-asking:
	case <-time.After(10 * time.Second):
		t.Fatal("the model was not asked")
	}
	desk.mu.Lock()
	desk.silent = false
	desk.mu.Unlock()
	if err := f.host.Input(t.Context(), "/afk off", DeliverAsSteer); err != nil {
		t.Fatal(err)
	}
	select {
	case answer := <-answers:
		if answer != "Reject it" {
			t.Fatalf("answer = %q, want the user's own", answer)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the question did not come back to the user")
	}
	desk.mu.Lock()
	defer desk.mu.Unlock()
	for _, notice := range desk.notices {
		if strings.HasPrefix(notice, "While you are away:") {
			t.Fatalf("the model's late choice was announced: %q", notice)
		}
	}
}

func TestAnAnswerTheModelGaveWhileTheUserWasAwayIsNotLearnedAsTheirs(t *testing.T) {
	f := newAwayFixture(t, "high")
	type result struct {
		text string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		text, err := askUserTool(f.host).Run(t.Context(), json.RawMessage(`{"question":"Wine or a native shim?","options":["Windows Python under Wine","A shim for native Python"]}`))
		done <- result{text, err}
	}()
	f.desk.last(t, &f.desk.shown, "Wine or a native shim?")
	f.host.requestAway("on")
	var got result
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the question on screen was not taken over")
	}
	if got.err != nil || !strings.HasPrefix(got.text, "Windows Python under Wine") || !strings.Contains(got.text, "a model chose this for them") {
		t.Fatalf("ask_user = %q, %v; want the model's choice, marked as such", got.text, got.err)
	}
	if heard := f.host.listener.Take(); len(heard) != 0 {
		t.Fatalf("heard %q, want nothing of the model's choice", heard)
	}
}

// A turn that ends before any tool result leaves the news for the next prompt
// rather than starting one of its own.
func TestAwayNewsAfterTheLastToolResultWaitsForTheNextPrompt(t *testing.T) {
	f := newAwayFixture(t, "high")
	f.fake.SetScript(testkit.Script{PromptHook: func(ctx context.Context, prompt acp.PromptParams) {
		if strings.Contains(testkit.PromptText(prompt), "work") {
			f.host.requestAway("on")
		}
	}})
	if err := f.host.Input(t.Context(), "work", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.prompts()) == 1 && !f.host.queue.Busy() }, "the turn to end")
	time.Sleep(50 * time.Millisecond)
	if prompts := f.prompts(); len(prompts) != 1 {
		t.Fatalf("prompts = %q, want no turn started only to tell the model", prompts)
	}
	if err := f.host.Input(t.Context(), "go on", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.prompts()) == 2 }, "the next prompt")
	if prompt := f.prompts()[1]; !strings.Contains(prompt, "The user went away") || strings.Count(prompt, "The user went away") != 1 {
		t.Fatalf("next prompt = %q, want the news once", prompt)
	}
}

type anthropicBlockBody struct {
	Text string `json:"text"`
}

type anthropicRequestBody struct {
	System []anthropicBlockBody `json:"system"`
}

func TestAwayAnswersThroughAnthropicWireWithStructuredOutput(t *testing.T) {
	var mu sync.Mutex
	var bodies []anthropicRequestBody
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			return
		}
		var decoded anthropicRequestBody
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Errorf("decode body: %v", err)
		}
		mu.Lock()
		bodies = append(bodies, decoded)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, `{"content":[{"type":"text","text":"{\"reason\":\"it is what they asked for\",\"choice\":1}"}],"stop_reason":"end_turn"}`); err != nil {
			t.Errorf("write reply: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("TEST_API_KEY", "key")
	desk := &changeDesk{silent: true}
	models := workerConfig(srv.URL)
	models.Providers["test"] = spec.Provider{BaseURL: srv.URL, API: spec.DialectAnthropicMessages, Tools: spec.BoolPtr(true)}
	models.Roles = map[spec.Role][]string{spec.Home: {"test/worker-model"}}
	f := newFixture(t, func(opts *Options) {
		opts.HasUI, opts.TypeChosen, opts.UITimeout = true, true, 20*time.Second
		opts.Events = desk.sink
		opts.Models = models
		opts.AwayRisk = func() string { return "high" }
	})
	desk.host = f.host
	f.host.requestAway("high")
	answer, ok := f.host.Select(risk.With(t.Context(), risk.High), "Apply the plan?", []string{"Apply it", "Reject it"})
	if !ok || answer != "Apply it" {
		t.Fatalf("answer = %q, %v, want the model's answer carried back", answer, ok)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("the Anthropic endpoint saw %d calls, want 1", len(bodies))
	}
	foundSchema := slices.ContainsFunc(bodies[0].System, func(block anthropicBlockBody) bool {
		return strings.Contains(block.Text, `"properties"`)
	})
	if !foundSchema {
		t.Fatalf("system = %+v, want the answer schema carried over the Anthropic wire", bodies[0].System)
	}
}
