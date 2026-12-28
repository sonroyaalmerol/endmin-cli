package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/history"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/toolbridge"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// answerer answers questions about secrets: replies are tried in order, each
// as a prefix of an option; the last one repeats.
type answerer struct {
	mu        sync.Mutex
	host      *Host
	replies   []string
	typed     string
	questions []string
	hold      bool
}

func (o *answerer) sink(event HostEvent) {
	request, ok := event.Data.(uiRequest)
	if event.Type != EventUIRequest || !ok {
		return
	}
	o.mu.Lock()
	o.questions = append(o.questions, request.Title)
	host, reply, hold := o.host, o.replies[0], o.hold
	if request.Kind == "select" && len(o.replies) > 1 {
		o.replies = o.replies[1:]
	}
	o.mu.Unlock()
	if hold {
		return
	}
	answer, given := o.typed, true
	if request.Kind == "select" {
		answer, given = "", false
		for _, option := range request.Options {
			if strings.HasPrefix(option, reply) {
				answer, given = option, true
			}
		}
	}
	if err := host.RespondUI(request.RequestID, answer, given); err != nil {
		panic(err)
	}
}

func (o *answerer) asked() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.questions)
}

func (o *answerer) reply(replies ...string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.replies = replies
}

// The answers, as the questions offer them.
const (
	hideOne          = "Hide it from the model"
	allowOne         = "It is not a secret"
	askEach          = "Decide one by one"
	useSecret        = "Allow it in commands"
	keepHidden       = "Don't allow it"
	secretsShow      = "Let the model see it"
	secretsHide      = "Hide it from the model"
	secretsAddOption = "Hide another string"
	secretsDone      = "Done"
	notSecretsFile   = "not-secrets.json"
)

func screened(t *testing.T, mutate func(*Options), replies ...string) (*hostFixture, *answerer) {
	t.Helper()
	o := &answerer{replies: replies}
	f := newFixture(t, func(opts *Options) {
		opts.HasUI, opts.Events = true, o.sink
		if mutate != nil {
			mutate(opts)
		}
	})
	o.mu.Lock()
	o.host = f.host
	o.mu.Unlock()
	return f, o
}

func (f *hostFixture) callTool(t *testing.T, name string, args map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.host.toolHandler().Call(t.Context(), name, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return result.Text
}

func (f *hostFixture) file(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(f.host.opts.Cwd, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// held is the placeholder in text whose name starts so.
func held(t *testing.T, text, name string) string {
	t.Helper()
	found := regexp.MustCompile(`\{\{secret:` + name + `_x[0-9a-f]{6}\}\}`).FindString(text)
	if found == "" {
		t.Fatalf("no placeholder of %s in:\n%s", name, text)
	}
	return found
}

const envFile = "PORT=8080\nDB_PASSWORD=tr0ub4dor-3x\n"

func TestAToolResultIsHiddenUntilTheUserDecides(t *testing.T) {
	f, o := screened(t, nil, hideOne)
	f.file(t, ".env", envFile)
	got := f.callTool(t, "read_file", map[string]any{"path": ".env"})
	if strings.Contains(got, "tr0ub4dor") || !strings.Contains(got, "DB_PASSWORD="+held(t, got, "db_password")) || !strings.Contains(got, "PORT=8080") {
		t.Fatalf("the model got:\n%s", got)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return len(o.asked()) != 0 }, "classification question")
	asked := o.asked()
	if len(asked) != 1 || !strings.Contains(asked[0], "read_file .env") || !strings.Contains(asked[0], "DB_PASSWORD=••••") || strings.Contains(asked[0], "tr0ub4dor-3x") {
		t.Fatalf("questions = %q", asked)
	}
	// Once decided: no second question, and hidden in every form and place.
	f.file(t, "notes.txt", "the pass is tr0ub4dor-3x, or dHIwdWI0ZG9yLTN4 in base64\n")
	if got := f.callTool(t, "read_file", map[string]any{"path": "notes.txt"}); strings.Contains(got, "tr0ub4dor") || strings.Contains(got, "dHIwdWI0") {
		t.Fatalf("the model got:\n%s", got)
	}
	if got := len(o.asked()); got != 1 {
		t.Fatalf("asked %d times", got)
	}
}

type screenNote struct {
	Text string `cbor:"text" json:"text"`
}

func TestHistoryToolResultIsScreened(t *testing.T) {
	f, o := screened(t, nil, hideOne)
	log, err := runs.OpenLog(f.host.opts.AgentDir, "run-screen1", nil)
	if err != nil {
		t.Fatal(err)
	}
	var h runs.History
	h.StartLog(log)
	h.Publish(runs.Event{Type: string(runs.EventUserMessage), Time: time.Unix(1, 0).UTC(), Data: screenNote{Text: "DB_PASSWORD=tr0ub4dor-3x"}}, pubsub.New[runs.Event](0), true)
	h.Publish(runs.Event{Type: "tool_call", Time: time.Unix(2, 0).UTC(), Data: acp.ToolCallUpdate{
		ToolCallID: "call-1",
		Name:       "bash",
		RawInput:   json.RawMessage(`{"command":"mysql -p'tr0ub4dor-3x'"}`),
	}}, pubsub.New[runs.Event](0), true)
	if err := log.Close(&h, false); err != nil {
		t.Fatal(err)
	}
	result, err := newBridgeHandler(f.host).Call(t.Context(), history.Name, []byte(`{"action":"events","session":"run-screen1"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("history call failed: %s", result.Text)
	}
	if strings.Contains(result.Text, "tr0ub4dor") || !strings.Contains(result.Text, "DB_PASSWORD="+held(t, result.Text, "db_password")) {
		t.Fatalf("the model got:\n%s", result.Text)
	}
	if !strings.Contains(result.Text, `"command":"mysql -p'`+held(t, result.Text, "db_password")+`'"`) {
		t.Fatalf("the tool call input was hidden or garbled:\n%s", result.Text)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return len(o.asked()) != 0 }, "classification question")
	if asked := o.asked(); len(asked) != 1 || strings.Contains(asked[0], "tr0ub4dor-3x") {
		t.Fatalf("questions = %q", asked)
	}
}

func TestNotASecretIsRememberedAcrossSessionsWithoutItsValue(t *testing.T) {
	dir := t.TempDir()
	inDir := func(opts *Options) { opts.AgentDir = dir }
	f, _ := screened(t, inDir, allowOne)
	f.file(t, ".env", envFile)
	f.callTool(t, "read_file", map[string]any{"path": ".env"})
	testkit.WaitFor(t, 5*time.Second, func() bool {
		return strings.Contains(f.host.vault.ToModel(t.Context(), modelio.Input{Text: "DB_PASSWORD=tr0ub4dor-3x", Urgent: true}), "tr0ub4dor-3x")
	}, "allowed value")
	if got := f.callTool(t, "read_file", map[string]any{"path": ".env"}); !strings.Contains(got, "tr0ub4dor-3x") {
		t.Fatalf("an allowed string is still hidden:\n%s", got)
	}
	saved, err := os.ReadFile(filepath.Join(dir, notSecretsFile))
	if err != nil || strings.Contains(string(saved), "tr0ub4dor") {
		t.Fatalf("saved %s, %v", saved, err)
	}
	vault := newVault(f.host) // what the next session starts with
	if got := vault.ToModel(t.Context(), modelio.Input{Text: envFile, Urgent: true}); got != envFile {
		t.Fatalf("the next session hides it again: %q", got)
	}
}

func TestSeveralStringsAreOneQuestion(t *testing.T) {
	f, o := screened(t, nil, askEach, hideOne, allowOne)
	f.file(t, ".env", "DB_PASSWORD=tr0ub4dor-3x\nAPI_KEY=k3y-9fA2bC7dQ\n")
	f.callTool(t, "read_file", map[string]any{"path": ".env"})
	testkit.WaitFor(t, 5*time.Second, func() bool {
		return strings.Contains(f.host.vault.ToModel(t.Context(), modelio.Input{Text: "API_KEY=k3y-9fA2bC7dQ", Urgent: true}), "k3y-9fA2bC7dQ")
	}, "allowed value")
	got := f.callTool(t, "read_file", map[string]any{"path": ".env"})
	if strings.Contains(got, "tr0ub4dor") || !strings.Contains(got, "k3y-9fA2bC7dQ") {
		t.Fatalf("the model got:\n%s", got)
	}
	if asked := o.asked(); len(asked) != 3 || !strings.Contains(asked[0], "Are these 2 strings secrets?") {
		t.Fatalf("questions = %q", asked)
	}
}

func TestAWorkersTimeStandsStillWhileTheUserIsAsked(t *testing.T) {
	f, o := screened(t, nil, allowOne)
	o.hold = true
	const limit = 200 * time.Millisecond
	ctx, cancel := base.WithPatience(t.Context(), limit)
	defer cancel()
	got := make(chan string, 1)
	go func() { got <- f.host.vault.ToModel(ctx, modelio.Input{Source: "a diff", Text: envFile}) }()
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(o.asked()) == 1 }, "the question")
	time.Sleep(2 * limit)
	if err := ctx.Err(); err != nil {
		t.Fatalf("the worker ran out of time over a question: %v", err)
	}
	if err := f.host.RespondUI("ui-1", allowOne, true); err != nil {
		t.Fatal(err)
	}
	if text := <-got; text != envFile {
		t.Fatalf("the model got %q", text)
	}
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the time never went on")
	}
}

func TestNoAnswerMeansHidden(t *testing.T) {
	t.Run("nobody to ask", func(t *testing.T) {
		f := newFixture(t, nil)
		f.file(t, ".env", envFile)
		if got := f.callTool(t, "read_file", map[string]any{"path": ".env"}); strings.Contains(got, "tr0ub4dor") {
			t.Fatalf("the model got:\n%s", got)
		}
	})
	t.Run("question left open, answered later", func(t *testing.T) {
		f, o := screened(t, nil, allowOne)
		o.hold = true
		f.host.callBudget = 50 * time.Millisecond
		f.file(t, ".env", envFile)
		if got := f.callTool(t, "read_file", map[string]any{"path": ".env"}); strings.Contains(got, "tr0ub4dor") {
			t.Fatalf("the model got:\n%s", got)
		}
		var id string
		testkit.WaitFor(t, 5*time.Second, func() bool {
			f.host.ui.mu.Lock()
			defer f.host.ui.mu.Unlock()
			for id = range f.host.ui.wait {
			}
			return id != ""
		}, "the question to be asked")
		if err := f.host.RespondUI(id, allowOne, true); err != nil {
			t.Fatal(err)
		}
		testkit.WaitFor(t, 5*time.Second, func() bool {
			return strings.Contains(f.callTool(t, "read_file", map[string]any{"path": ".env"}), "tr0ub4dor-3x")
		}, "the late answer to count")
	})
	t.Run("oversized file with the question left open", func(t *testing.T) {
		f, o := screened(t, nil, allowOne)
		o.hold = true
		f.host.callBudget = 50 * time.Millisecond
		secret := strings.Repeat("Ab3-", 497)
		lines := make([]string, 30)
		for i := range lines {
			lines[i] = strings.Repeat("a", 2000)
		}
		lines[17] = "DB_PASSWORD=" + secret
		f.file(t, "big.txt", strings.Join(lines, "\n")+"\n")
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		result, err := f.host.toolHandler().Call(ctx, "read_file", json.RawMessage(`{"path":"big.txt"}`), nil)
		if ctx.Err() != nil {
			t.Fatalf("an oversized result waited for the unanswered question past its call budget: %v", ctx.Err())
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(result.Text, "Ab3-") {
			t.Fatal("the clipped reply kept a piece of the secret beyond the cut")
		}
		if !strings.Contains(result.Text, "{{secret:db_password") {
			t.Fatalf("the clipped reply holds no placeholder for the secret it cut: %q", result.Text)
		}
		_, rest, ok := strings.Cut(result.Text, "is saved at `")
		if !ok {
			t.Fatalf("clipped result lacks the save path: %q", result.Text)
		}
		path, _, _ := strings.Cut(rest, "`")
		saved, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(saved), "Ab3-") {
			t.Fatal("the saved whole text holds the secret in clear")
		}
	})
}

func TestErrorsAndPromptsAreScreenedToo(t *testing.T) {
	f, o := screened(t, func(opts *Options) { opts.TypeChosen = true }, hideOne)
	if got := f.callTool(t, "read_file", map[string]any{"path": "password=tr0ub4dor-3x"}); strings.Contains(got, "tr0ub4dor") {
		t.Fatalf("an error reached the model with the value: %s", got)
	}
	if err := f.host.Input(t.Context(), "log in with password: hunter-22-x", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "the prompt to reach the agent")
	raw, err := json.Marshal(f.fake.Prompts())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "hunter-22-x") || !strings.Contains(string(raw), "{{secret:password") {
		t.Fatalf("the agent was prompted with %s", raw)
	}
	if asked := o.asked(); !slices.ContainsFunc(asked, func(question string) bool { return strings.Contains(question, "your message") }) {
		t.Fatalf("questions = %q", asked)
	}
}

func TestWhatTheModelWritesHasTheRealValues(t *testing.T) {
	f, _ := screened(t, nil, hideOne)
	f.host.setEntries(stageEntries(3)) // Execute, where files may change
	path := f.file(t, ".env", envFile)
	secret := held(t, f.callTool(t, "read_file", map[string]any{"path": ".env"}), "db_password")

	f.callTool(t, "edit_file", map[string]any{"path": ".env", "old": "PORT=8080\nDB_PASSWORD=" + secret, "new": "PORT=9090\nDB_PASSWORD=" + secret})
	if data, err := os.ReadFile(path); err != nil || string(data) != "PORT=9090\nDB_PASSWORD=tr0ub4dor-3x\n" {
		t.Fatalf(".env is now %q, %v", data, err)
	}
	f.callTool(t, "write", map[string]any{"path": "copy.env", "content": "DB_PASSWORD=" + secret + "\n"})
	if data, err := os.ReadFile(filepath.Join(f.host.opts.Cwd, "copy.env")); err != nil || string(data) != "DB_PASSWORD=tr0ub4dor-3x\n" {
		t.Fatalf("copy.env is %q, %v", data, err)
	}
	f.file(t, "same.sh", "sort -u .env copy.env | awk -v \"want=DB_PASSWORD=$1\" '$0 == want {print \"same\"}'; echo \"now $1\"\n")
	got := f.callTool(t, "run_program", map[string]any{"argv": []string{"sh", "./same.sh", secret}})
	if !strings.Contains(got, "same") || !strings.Contains(got, "now "+secret) || strings.Contains(got, "tr0ub4dor") {
		t.Fatalf("run_program gave:\n%s", got)
	}
}

func TestProviderKeysAreHiddenWithoutAsking(t *testing.T) {
	t.Setenv("ZAI_API_KEY", "plainlookingkeyvalue")
	f, o := screened(t, nil, allowOne)
	f.file(t, "log.txt", "sent plainlookingkeyvalue\n")
	if got := f.callTool(t, "read_file", map[string]any{"path": "log.txt"}); strings.Contains(got, "plainlooking") || len(o.asked()) != 0 {
		t.Fatalf("the model got %q after %d questions", got, len(o.asked()))
	}
}

func TestAFoundSecretIsNotUsableInCommandsUntilAllowed(t *testing.T) {
	f, o := screened(t, nil, hideOne)
	masked := f.host.vault.ToModel(t.Context(), modelio.Input{Source: "x", Text: envFile})
	name := strings.TrimSuffix(strings.TrimPrefix(held(t, masked, "db_password"), "{{secret:"), "}}")
	if _, ok := f.host.vault.Value(name); ok {
		t.Fatal("a value found in output can be used in commands")
	}
	o.reply(keepHidden)
	if err := f.host.vault.Ask(t.Context(), name, "log in"); err == nil {
		t.Fatal("declined, yet usable")
	}
	o.reply(useSecret)
	if err := f.host.vault.Ask(t.Context(), name, "log in"); err != nil {
		t.Fatal(err)
	}
	if value, ok := f.host.vault.Value(name); !ok || value != "tr0ub4dor-3x" {
		t.Fatalf("Value = %q, %v", value, ok)
	}
}

func TestSecretsCommandChangesADecision(t *testing.T) {
	f, o := screened(t, nil, hideOne)
	screen := func() string {
		return f.host.vault.ToModel(context.Background(), modelio.Input{Source: "x", Text: envFile})
	}
	screen()
	run := func(replies ...string) {
		t.Helper()
		before := len(o.asked())
		o.reply(append(replies, secretsDone)...)
		if err := f.host.Input(t.Context(), "/secrets", DeliverAsFollowUp); err != nil {
			t.Fatal(err)
		}
		testkit.WaitFor(t, 5*time.Second, func() bool { return len(o.asked()) > before && !f.host.reviewing.Load() }, "/secrets to close")
	}
	run("db_password", secretsShow)
	if got := screen(); got != envFile {
		t.Fatalf("shown again, yet the model gets %q", got)
	}
	run("db_password", secretsHide)
	if got := screen(); strings.Contains(got, "tr0ub4dor") {
		t.Fatalf("hidden again, yet the model gets %q", got)
	}
	if newVault(f.host).ToModel(t.Context(), modelio.Input{Text: envFile, Urgent: true}) == envFile {
		t.Fatal("the earlier answer is still remembered")
	}
	o.typed = "Project Bluebird"
	run(secretsAddOption)
	if got := f.host.vault.Redact("codename Project Bluebird"); got != "codename {{secret:hidden}}" {
		t.Fatalf("a string hidden by hand: %q", got)
	}
}

func TestParallelReadersWaitForOneAnswer(t *testing.T) {
	f, o := screened(t, nil, allowOne)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got := f.host.vault.ToModel(t.Context(), modelio.Input{Source: "x", Text: envFile}); got != envFile {
				t.Errorf("got %q", got)
			}
		})
	}
	wg.Wait()
	if n := len(o.asked()); n != 1 {
		t.Fatalf("asked %d times", n)
	}
}

func BenchmarkScreenCleanHistory(b *testing.B) {
	vault := secrets.NewKeeper(nil, b.TempDir(), slog.New(slog.DiscardHandler))
	text := strings.Repeat("plain output line 42 with nothing of note in it at all\n", 1000)
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	for b.Loop() {
		vault.ToModel(b.Context(), modelio.Input{Text: text, Urgent: true})
	}
}

func TestHelperCallsAndTheSystemPromptAreScreened(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		body = string(raw)
		if _, err := io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("HELPER_KEY", "k")
	f, _ := screened(t, func(opts *Options) {
		opts.SystemPrompt = "Use password: tr0ub4dor-3x to log in."
		opts.Models = spec.ModelConfig{Providers: map[string]spec.Provider{"helper": {BaseURL: srv.URL, APIKeyEnv: "HELPER_KEY"}}}
	}, hideOne)
	if _, err := f.host.Complete(t.Context(), spec.CompleteRequest{Model: spec.ModelRef{Provider: "helper", ID: "m"}, Messages: []spec.Message{{Role: "user", Content: "summarise password: hunter-22-x"}}}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "hunter-22-x") || !strings.Contains(body, "{{secret:") {
		t.Fatalf("the helper model was sent %s", body)
	}
	raw, err := json.Marshal(f.fake.NewSessions())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "tr0ub4dor") || !strings.Contains(string(raw), "{{secret:") {
		t.Fatalf("the session was opened with %s", raw)
	}
}

// leaky is a tool handler whose progress, result and error all hold a secret.
type leaky struct{ mcp.Handler }

func (leaky) Call(_ context.Context, _ string, _ json.RawMessage, progress func(string)) (mcp.Result, error) {
	progress("trying password=hunter-22-x")
	return mcp.Result{Text: "used password=hunter-22-x"}, errors.New("password=hunter-22-x was refused")
}

func TestEverythingAToolCallReturnsIsScreened(t *testing.T) {
	f, _ := screened(t, nil, hideOne)
	tools := toolbridge.NewGated(leaky{}, f.host.toModel, f.host.callBudgetValue)
	var progress string
	result, err := tools.Call(t.Context(), "x", nil, func(text string) { progress = text })
	for what, got := range map[string]string{"progress": progress, "result": result.Text, "error": err.Error()} {
		if strings.Contains(got, "hunter-22-x") || !strings.Contains(got, "{{secret:") {
			t.Errorf("%s = %q", what, got)
		}
	}
}

func TestAStringHiddenInAHurryIsAskedAboutLater(t *testing.T) {
	f, o := screened(t, nil, allowOne)
	hurried := f.host.vault.ToModel(t.Context(), modelio.Input{Text: envFile, Urgent: true})
	if strings.Contains(hurried, "tr0ub4dor") || len(o.asked()) != 0 {
		t.Fatalf("got %q after %d questions", hurried, len(o.asked()))
	}
	if got := f.host.vault.ToModel(t.Context(), modelio.Input{Source: "x", Text: envFile}); got != envFile {
		t.Fatalf("allowed, yet the model gets %q", got)
	}
}

// TestAWorkflowTypeGetsTheGate keeps a type's workers from running without one.
func TestAWorkflowTypeGetsTheGate(t *testing.T) {
	f := newFixture(t, nil)
	var got adapter.Deps
	if _, err := f.host.newDriver(adapter.Type{New: func(deps adapter.Deps) (adapter.Driver, error) { got = deps; return &opsDriver{}, nil }}, nil); err != nil {
		t.Fatal(err)
	}
	if got.ToModel == nil || got.ToModel != f.host.toModel {
		t.Fatal("the type has no gate to the models")
	}
	if got.AgentLoop == nil {
		t.Fatal("the type cannot run workers on agent models")
	}
}

func TestRecoverScreenedObservation(t *testing.T) {
	f, _ := screened(t, func(opts *Options) { opts.WorkflowType = TypeHome }, hideOne)
	f.file(t, ".env", envFile)
	f.callTool(t, "read_file", map[string]any{"path": ".env"})
	got := f.callTool(t, "history_search", map[string]any{"query": "PORT=8080"})
	if !strings.Contains(got, "obs1") || strings.Contains(got, "tr0ub4dor") {
		t.Fatal(got)
	}
	got = f.callTool(t, "read_result", map[string]any{"id": "obs1"})
	if !strings.Contains(got, "PORT=8080") || strings.Contains(got, "tr0ub4dor") {
		t.Fatal(got)
	}
}
