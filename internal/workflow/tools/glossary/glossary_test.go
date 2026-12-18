package glossary

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
)

// judge rules by what the name or line has in it.
type judge struct {
	by    map[string]int
	sure  float64
	cases int
}

func (j *judge) Senses(_ context.Context, _ string, _ []classifier.Sense, cases []classifier.SenseCase) ([]classifier.SenseRuling, error) {
	j.cases += len(cases)
	out := make([]classifier.SenseRuling, len(cases))
	for i, c := range cases {
		out[i] = classifier.SenseRuling{Sense: -1, Sure: j.sure}
		for text, sense := range j.by {
			if strings.Contains(c.What, text) {
				out[i].Sense = sense
			}
		}
	}
	return out, nil
}

type user struct {
	answer string
	asked  string
}

func (u *user) Select(_ context.Context, title string, _ []string) (string, bool) {
	u.asked = title
	return u.answer, u.answer != ""
}

func setUp(t *testing.T, files map[string]string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files["go.mod"] = "module example.test/app\n\ngo 1.26\n"
	for name, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func use(t *testing.T, deps Deps, args string) (string, bool) {
	t.Helper()
	result, err := Run(t.Context(), deps, json.RawMessage(args), nil)
	if err != nil {
		t.Fatal(err)
	}
	return result.Text, result.IsError
}

func text(t *testing.T, root, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

const runs = `package app

// Run is one run of the program.
type Run struct{ ID string }

// RunNow runs it at once.
func RunNow(run Run) {}
`

func TestAPlainWordIsChangedWhereItStandsForTheTerm(t *testing.T) {
	root := setUp(t, map[string]string{"app.go": runs})
	j := &judge{by: map[string]int{"type Run": 0, "var run": 0, "one run": 0}, sure: 0.9}
	out, failed := use(t, Deps{Root: root, Judge: j}, `{"action":"rename","term":"run","to":"session","definition":"One execution and its record"}`)
	if failed || !strings.Contains(out, "1 names use the word for something else and stay, such as func RunNow in .") {
		t.Fatalf("%v\n%s", failed, out)
	}
	if got := text(t, root, "app.go"); !strings.Contains(got, "// Session is one session of the program.\ntype Session struct") || !strings.Contains(got, "// RunNow runs it at once.\nfunc RunNow(session Session) {}") {
		t.Fatalf("app.go:\n%s", got)
	}
	if got := text(t, root, "glossary.toml"); !strings.Contains(got, `canonical = "session"`) || !strings.Contains(got, `definition = "One execution and its record"`) {
		t.Fatalf("glossary:\n%s", got)
	}
}

func TestWithoutAJudgeTheModelDecides(t *testing.T) {
	root := setUp(t, map[string]string{"app.go": runs})
	out, failed := use(t, Deps{Root: root}, `{"action":"rename","term":"run","to":"session"}`)
	if !failed || !strings.Contains(out, "func RunNow in . (app.go:7") || text(t, root, "app.go") != runs {
		t.Fatalf("%v\n%s", failed, out)
	}
	// Only those it names, and the word in texts.
	other := setUp(t, map[string]string{"app.go": runs})
	if out, failed := use(t, Deps{Root: other}, `{"action":"rename","term":"run","to":"session","change":["Run"],"texts":true}`); failed || !strings.Contains(text(t, other, "app.go"), "// Session is one session of the program.\ntype Session struct") || !strings.Contains(text(t, other, "app.go"), "func RunNow(run Session)") {
		t.Fatalf("%v\n%s\n%s", failed, out, text(t, other, "app.go"))
	}
	if out, failed = use(t, Deps{Root: root}, `{"action":"rename","term":"run","to":"session","keep":["RunNow"]}`); failed || !strings.Contains(text(t, root, "app.go"), "func RunNow(session Session)") {
		t.Fatalf("%v\n%s", failed, out)
	}
}

func TestTermsOfSeveralWordsNeedNoJudge(t *testing.T) {
	root := setUp(t, map[string]string{"app.go": "package app\n\ntype JobStream struct{}\n\ntype TaskChannel interface{ Send(s JobStream) }\n\nfunc newTaskChannel() TaskChannel { return nil }\n"})
	j := &judge{}
	out, failed := use(t, Deps{Root: root, Judge: j}, `{"action":"merge","terms":["task channel"],"to":"job stream"}`)
	if !failed || !strings.Contains(out, "JobStream redeclared") || j.cases != 0 {
		t.Fatalf("two types became one: %v\n%s", failed, out)
	}
	if out, failed = use(t, Deps{Root: root, Judge: j}, `{"action":"merge","terms":["task channel"],"to":"outlet"}`); failed || !strings.Contains(text(t, root, "app.go"), "func newOutlet() Outlet") {
		t.Fatalf("%v\n%s", failed, out)
	}
	out, _ = use(t, Deps{Root: root}, `{"action":"show"}`)
	if !strings.Contains(out, "- outlet (outlet) Formerly task channel.") {
		t.Fatalf("show:\n%s", out)
	}
}

func TestASplitAsksForWhatIsNotPlain(t *testing.T) {
	files := map[string]string{
		"in/in.go":   "package in\n\ntype Event struct{}\n",
		"out/out.go": "package out\n\ntype EventSink struct{}\n\nfunc eventKind() {}\n",
	}
	root := setUp(t, files)
	const args = `{"action":"split","term":"event","parts":[{"canonical":"ingress event","definition":"What comes in","scope":["in"]},{"canonical":"domain event","definition":"What happened"}]`
	j := &judge{by: map[string]int{"EventSink": 1}, sure: 0.5}
	out, failed := use(t, Deps{Root: root, Judge: j}, args+`}`)
	if !failed || !strings.Contains(out, "func eventKind in out") || strings.Contains(out, "type Event in") || text(t, root, "in/in.go") != files["in/in.go"] {
		t.Fatalf("%v\n%s", failed, out)
	}
	if out, failed = use(t, Deps{Root: root, Judge: j}, args+`,"keep":["eventKind"],"assign":{"EventSink":"domain event"}}`); failed {
		t.Fatal(out)
	}
	if !strings.Contains(text(t, root, "in/in.go"), "type IngressEvent struct") || !strings.Contains(text(t, root, "out/out.go"), "type DomainEventSink struct{}\n\nfunc eventKind()") {
		t.Fatalf("%s\n%s", text(t, root, "in/in.go"), text(t, root, "out/out.go"))
	}
}

func TestOtherLanguagesAreTheUsersToApprove(t *testing.T) {
	files := func() map[string]string {
		return map[string]string{
			"app.go":     "package app\n\ntype JobStream struct{}\n",
			"web/app.ts": "class JobStream { jobStreamId = \"job_stream\"; }\nconst jobStream = new JobStream();\nsend({ jobStream, other: api.jobStreamState });\n",
		}
	}
	const args = `{"action":"rename","term":"job stream","to":"work stream"}`
	root := setUp(t, files())
	asked := &user{answer: optionNo}
	if out, failed := use(t, Deps{Root: root, Asker: asked}, args); failed || !strings.Contains(out, "did not approve") || text(t, root, "web/app.ts") != files()["web/app.ts"] || !strings.Contains(text(t, root, "app.go"), "WorkStream") {
		t.Fatalf("%v\n%s", failed, out)
	}
	root = setUp(t, files())
	asked = &user{answer: optionYes}
	out, failed := use(t, Deps{Root: root, Asker: asked}, args)
	if failed || !strings.Contains(asked.asked, "JobStream to WorkStream") {
		t.Fatalf("%v, asked %q\n%s", failed, asked.asked, out)
	}
	got := text(t, root, "web/app.ts")
	for _, want := range []string{"class WorkStream", `"job_stream"`, "const workStream = new WorkStream();", "{ jobStream: workStream, other: api.jobStreamState }"} {
		if !strings.Contains(got, want) {
			t.Errorf("app.ts lacks %q:\n%s", want, got)
		}
	}
	var _ risk.Asker = asked
}

func TestPreviewsAndAuditsWriteNothing(t *testing.T) {
	const code = "package app\n\n// A job stream.\ntype JobStream struct{}\n\ntype Workstream struct{}\n"
	root := setUp(t, map[string]string{"app.go": code})
	if out, failed := use(t, Deps{Root: root}, `{"action":"rename","term":"job stream","to":"work stream","preview":true}`); failed || !strings.Contains(out, "type JobStream in . is WorkStream") {
		t.Fatalf("%v\n%s", failed, out)
	}
	if _, err := os.Stat(filepath.Join(root, "glossary.toml")); err == nil || text(t, root, "app.go") != code {
		t.Fatal("a preview wrote something")
	}
	for _, args := range []string{`{"action":"define","term":"work stream","definition":"Jobs in order"}`, `{"action":"deprecate","term":"work stream","alias":"JobStream"}`, `{"action":"define","term":"ghost"}`} {
		if out, failed := use(t, Deps{Root: root}, args); failed {
			t.Fatal(out)
		}
	}
	out, _ := use(t, Deps{Root: root}, `{"action":"audit"}`)
	for _, want := range []string{"app.go:3: \"job stream\" is a former name", "app.go:4: JobStream has a former name", "app.go:6: Workstream writes the words", `nothing uses "ghost"`} {
		if !strings.Contains(out, want) {
			t.Errorf("the audit lacks %q:\n%s", want, out)
		}
	}
	if text(t, root, "app.go") != code {
		t.Fatal("an audit wrote something")
	}
	if Changes(map[string]any{"action": "audit"}) || Changes(map[string]any{"action": "rename", "preview": true}) || !Changes(map[string]any{"action": "rename"}) {
		t.Error("what changes files is told wrong")
	}
}
