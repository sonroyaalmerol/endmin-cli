package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// learner is a provider with a decision model and one that writes.
type learner struct {
	writes string             // the writer's reply
	yes    map[string]float64 // the decision model's answers, by question
	choice map[string]string
	asked  []string // what the writer was asked
	// noDecisions leaves the writer as the only model.
	noDecisions bool
	// writes2 is what a classifier that writes replies.
	writes2 string
}

func (l *learner) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		State     string         `json:"state"`
		Questions map[string]any `json:"questions"`
		Model     string         `json:"model"`
		Messages  []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if strings.HasSuffix(r.URL.Path, "/systemone") {
		answers := map[string]any{}
		for name := range body.Questions {
			if choice, ok := l.choice[name]; ok {
				answers[name] = map[string]any{"choice": choice, "probabilities": map[string]float64{choice: 1}}
				continue
			}
			answers[name] = map[string]any{"noul": l.yes[name]}
		}
		reply(w, map[string]any{"answers": answers})
		return
	}
	if body.Model == "classifier" {
		answers := []any{}
		for name := range strings.FieldsSeq(l.writes2) {
			question, answer, _ := strings.Cut(name, "=")
			if strings.Contains(string(body.Messages[len(body.Messages)-1].Content), question+":") {
				answers = append(answers, map[string]any{"question": question, "answer": answer, "sure": true})
			}
		}
		text, err := json.Marshal(map[string]any{"answers": answers})
		if err != nil {
			panic(err)
		}
		reply(w, map[string]any{"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": string(text)}}}})
		return
	}
	l.asked = append(l.asked, string(body.Messages[len(body.Messages)-1].Content))
	reply(w, map[string]any{"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": l.writes}}}})
}

func reply(w http.ResponseWriter, v any) {
	if err := json.NewEncoder(w).Encode(v); err != nil {
		panic(err)
	}
}

func learningHost(t *testing.T, l *learner) *Host {
	server := httptest.NewServer(l)
	t.Cleanup(server.Close)
	t.Setenv("LEARN_KEY", "key")
	f := newFixture(t, func(o *Options) {
		o.AgentDir = t.TempDir()
		o.Models.Providers = map[string]spec.Provider{"p": {BaseURL: server.URL + "/v1", APIKeyEnv: "LEARN_KEY"}}
		o.Models.Roles = map[spec.Role][]string{spec.Classifier: {"p/clef"}, spec.Compactor: {"p/writer"}}
		if l.noDecisions {
			o.Models.Roles = map[spec.Role][]string{spec.Primary: {"p/writer"}}
		}
		if l.writes2 != "" {
			o.Models.Roles[spec.Classifier] = []string{"p/classifier"}
		}
	})
	return f.host
}

func proposal(scope, category, name, content string) string {
	return fmt.Sprintf(`{"remember":[{"scope":%q,"category":%q,"name":%q,"content":%q}],"forget":[]}`, scope, category, name, content)
}

func TestWhatTheUserSaysIsFiledWhereTheDecisionModelPutsIt(t *testing.T) {
	l := &learner{
		writes: proposal("repo", "code", "Commit Messages", "One line, no co-author."),
		yes:    map[string]float64{"lasting": 0.9, "keep_1": 0.9},
		choice: map[string]string{"scope_1": "user", "category_1": "workflow"},
	}
	h := learningHost(t, l)
	if err := h.learn(t.Context(), []string{"never add a co-author to commits"}); err != nil {
		t.Fatal(err)
	}
	rules, err := h.mem.Rules(memory.ScopeUser)
	if err != nil || len(rules) != 1 || rules[0].Name != "commit-messages" || rules[0].Category != "workflow" {
		t.Fatalf("rules = %+v, %v", rules, err)
	}

	// A change of mind replaces it, also when the two scopes are mixed up.
	l.writes = proposal("user", "workflow", "commit-messages", "Conventional commits, no co-author.")
	l.choice["scope_1"] = "project"
	if err := h.learn(t.Context(), []string{"from now on use conventional commits"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(l.asked[1], "One line, no co-author.") {
		t.Fatalf("the writer does not know what is remembered: %s", l.asked[1])
	}
	if rules := h.memoryRules(); len(rules) != 1 || rules[0].rule.Content != "Conventional commits, no co-author." {
		t.Fatalf("rules = %+v", rules)
	}
}

func TestOnlyWhatIsNewAndLastsIsKept(t *testing.T) {
	for name, yes := range map[string]map[string]float64{
		"a plain task":   {"lasting": 0.1, "keep_1": 1},
		"over once done": {"lasting": 0.9, "keep_1": 0.2},
		"already known":  {"lasting": 0.9, "keep_1": 0.9, "known_1": 0.9},
	} {
		l := &learner{writes: proposal("user", "design", "flat", "Flat."), yes: yes, choice: map[string]string{"scope_1": "user", "category_1": "design"}}
		h := learningHost(t, l)
		if err := h.learn(t.Context(), []string{"make the hero flat please"}); err != nil {
			t.Fatal(err)
		}
		if rules := h.memoryRules(); len(rules) != 0 {
			t.Errorf("%s: kept %+v", name, rules)
		}
		if yes["lasting"] < lastingLeast && len(l.asked) != 0 {
			t.Errorf("%s: a model was asked to write", name)
		}
	}
}

// lastingLeast is below what the decision model has to say for a closer look.
const lastingLeast = 0.15

func TestTheListenerHearsThePersonOnly(t *testing.T) {
	var l listener
	for _, text := range []string{"/undo everything", "ok", "use pnpm, not npm"} {
		l.hear(text)
	}
	heard := l.take()
	if len(heard) != 1 || heard[0] != "use pnpm, not npm" {
		t.Fatalf("heard %q", heard)
	}
	l.hear("always run the linter")
	if l.take() != nil {
		t.Fatal("two passes at once")
	}
	l.done()
	if len(l.take()) != 1 {
		t.Fatal("what was said meanwhile is lost")
	}
}

func TestAllButPlainTasksAndQuestionsMayLast(t *testing.T) {
	for text, want := range map[string]bool{
		"don't use emojis in headings": true, "we use pnpm in this repo": true, "from now on squash commits": true,
		"commit messages are one line": true, "answer in dutch": true, "tabs, not spaces": true, "shorter please": true,
		"that padding is too big": true, "web-1 is our staging box": true, "skip the summary at the end": true,
		"fix the header, and never use that blue again": true,
		"fix the failing lint and push":                 false, "what is a mutex": false, "ok, continue": false,
		"can you run the tests again": false, "why does the parser crash on empty input?": false,
	} {
		if mayLast(text) != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
}

func TestMemoryWorksWithoutADecisionModel(t *testing.T) {
	l := &learner{noDecisions: true, writes: proposal("repo", "workflow", "package-manager", "Use pnpm, not npm.")}
	h := learningHost(t, l)
	if err := h.learn(t.Context(), []string{"fix the failing lint and push"}); err != nil || len(l.asked) != 0 {
		t.Fatalf("a plain task was looked at: %v, %d calls", err, len(l.asked))
	}
	if err := h.learn(t.Context(), []string{"we use pnpm in this repo, not npm"}); err != nil {
		t.Fatal(err)
	}
	if rules := h.memoryRules(); len(rules) != 1 || rules[0].scope != memory.ScopeRepo || rules[0].rule.Category != "workflow" {
		t.Fatalf("rules = %+v", rules)
	}
}

func TestAClassifierThatWritesAnswersTheSameQuestions(t *testing.T) {
	l := &learner{noDecisions: true, writes: proposal("repo", "code", "short-answers", "Answer briefly."), writes2: "lasting=yes keep_1=yes known_1=no scope_1=user category_1=workflow"}
	h := learningHost(t, l)
	if err := h.learn(t.Context(), []string{"please keep it short with me"}); err != nil {
		t.Fatal(err)
	}
	if rules := h.memoryRules(); len(rules) != 1 || rules[0].scope != memory.ScopeUser || rules[0].rule.Category != "workflow" {
		t.Fatalf("rules = %+v", rules)
	}
}

func TestSensesAreToldByAModelThatWritesToo(t *testing.T) {
	l := &learner{noDecisions: true, writes: `{"answers":[{"question":"case_1","answer":"sense_1","sure":true},{"question":"case_2","answer":"other","sure":true},{"question":"case_3","answer":"sense_1","sure":false}]}`}
	h := learningHost(t, l)
	cases := []classifier.SenseCase{{What: "type Run"}, {What: "func RunNow"}, {What: "field run"}}
	got, err := classifier.NewScopeChecker(h.opts.Models, h).Senses(t.Context(), "run", []classifier.Sense{{Name: "run"}}, cases)
	if err != nil || len(got) != 3 || got[0].Sense != 0 || got[0].Sure < 0.6 || got[1].Sense != -1 || got[1].Sure < 0.6 || got[2].Sure >= 0.6 {
		t.Fatalf("%+v, %v", got, err)
	}
	for _, reply := range []string{"no idea", `{"answers":[]}`, `{"answers":[{"question":"case_1","answer":"maybe","sure":true}]}`} {
		l.writes = reply
		if _, err := classifier.NewScopeChecker(h.opts.Models, h).Senses(t.Context(), "run", []classifier.Sense{{Name: "run"}}, cases[:1]); err == nil {
			t.Errorf("%s: an answer was made up", reply)
		}
	}
}

func TestSecretsAreScreenedByAnyClassifier(t *testing.T) {
	cases := []classifier.SecretCase{{ID: 1, Context: "a"}, {ID: 2, Context: "b"}}
	for name, l := range map[string]*learner{
		"decides": {yes: map[string]float64{"case_1": 0.05, "case_2": 0.9}},
		"writes":  {noDecisions: true, writes2: "case_1=no case_2=yes"},
	} {
		h := learningHost(t, l)
		got, err := classifier.NewScopeChecker(h.opts.Models, h).Secrets(t.Context(), cases)
		if err != nil || len(got) != 2 || got[0].Secret != "no" || got[1].Secret != "yes" {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	h := learningHost(t, &learner{})
	h.opts.Models.Roles = map[spec.Role][]string{}
	if _, err := classifier.NewScopeChecker(h.opts.Models, h).AnswerAll(t.Context(), []classifier.Case{{}}); err == nil {
		t.Error("nobody was asked, and there is an answer")
	}
}
