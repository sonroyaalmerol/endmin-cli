package glossary

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func TestNamesAreSplitIntoWords(t *testing.T) {
	for name, want := range map[string][]string{
		"parseJobStream": {"parse", "Job", "Stream"}, "job_stream": {"job", "stream"}, "JOB-STREAM": {"JOB", "STREAM"},
		"HTTPServer": {"HTTP", "Server"}, "userIDs": {"user", "IDs"}, "v2Client": {"v2", "Client"}, "URLsByID": {"URLs", "By", "ID"},
		"_x": {"x"}, "": {},
	} {
		if got := Words(name); !slices.Equal(got, want) {
			t.Errorf("%q = %q, want %q", name, got, want)
		}
	}
}

func TestReplaceKeepsCasingAndOtherWords(t *testing.T) {
	for _, c := range []struct{ from, to, name, want string }{
		{"job stream", "work stream", "GetJobStream", "GetWorkStream"},
		{"job stream", "work stream", "jobStream", "workStream"},
		{"job stream", "work stream", "job_stream_id", "work_stream_id"},
		{"job stream", "work stream", "JOB_STREAM", "WORK_STREAM"},
		{"job stream", "work stream", "job-streams", "work-streams"},
		{"job stream", "work stream", "JobStreamArchive", "WorkStreamArchive"},
		{"job stream", "work stream", "JobStreaming", "JobStreaming"},
		{"job stream", "work stream", "StreamJob", "StreamJob"},
		{"run", "job", "Runner", "Runner"},
		{"run", "job", "prune", "prune"},
		{"run", "job", "runs", "jobs"},
		{"run", "batch", "Runs", "Batches"},
		{"run", "job", "MaxRunes", "MaxRunes"},
		{"box", "crate", "boxes", "crates"},
		{"handoff", "handover note", "handoffSummary", "handoverNoteSummary"},
		{"handoff", "handover note", "ErrNoHandoffYet", "ErrNoHandoverNoteYet"},
		{"handoff", "handover note", "handoff_path", "handover_note_path"},
		{"handoff", "handover note", "HANDOFF_PATH", "HANDOVER_NOTE_PATH"},
		{"id", "key", "jobID", "jobKey"},
		{"link", "URL", "linkFor", "urlFor"},
		{"link", "URL", "jobLink", "jobURL"},
		{"link", "URL", "jobLinks", "jobURLs"},
		{"task channel", "stream", "newTaskChannel", "newStream"},
		{"job", "process", "jobs", "processes"},
	} {
		if got, _ := Replace(c.name, NewSwap(c.from, c.to)); got != c.want {
			t.Errorf("%s -> %s: %q became %q, want %q", c.from, c.to, c.name, got, c.want)
		}
	}
}

func TestProseKeepsItsOwnCasing(t *testing.T) {
	swap := []Swap{NewSwap("handoff", "handover note")}
	for text, want := range map[string]string{
		"a handoff is": "handover note", "Handoffs are": "Handover notes", "HANDOFF": "HANDOVER NOTE",
	} {
		if got := find(text, swap, true); len(got) != 1 || got[0].text != want {
			t.Errorf("%q: %+v, want %q", text, got, want)
		}
	}
	two := find("Job Stream, job stream and Job stream", []Swap{NewSwap("job stream", "work item")}, true)
	if len(two) != 3 || two[0].text != "Work Item" || two[1].text != "work item" || two[2].text != "Work item" {
		t.Errorf("%+v", two)
	}
}

func TestTheGlossaryKeepsNamesApart(t *testing.T) {
	root := t.TempDir()
	g := &Glossary{}
	if _, err := g.Define(Term{Canonical: "job stream", Aliases: []string{"TaskQueue"}, Scope: []string{"internal/**"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Define(Term{Canonical: "task queue"}); err == nil {
		t.Fatal("an alias was defined again")
	}
	if _, err := g.Define(Term{Canonical: "task channel"}); err != nil {
		t.Fatal(err)
	}
	term, _ := g.Find("JobStream")
	if err := g.Rename(term, "work stream"); err != nil || term.ID != "job-stream" || !slices.Equal(term.Aliases, []string{"TaskQueue", "job stream"}) {
		t.Fatalf("%+v, %v", term, err)
	}
	must.OK(t, g.Merge("work stream", "task channel"))
	must.OK(t, g.Save(root))
	again, err := Load(root)
	if err != nil || len(again.Terms) != 1 || !slices.Equal(again.Terms[0].Aliases, []string{"TaskQueue", "job stream", "task channel"}) {
		t.Fatalf("%+v, %v", again, err)
	}
	if !again.Terms[0].InScope("internal/a/b.go") || again.Terms[0].InScope("cmd/a.go") {
		t.Error("the scope does not hold")
	}
}
