package memory_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/cold"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	memorytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const (
	notesURI     = "artifact://team/notes/design/plan.md"
	userTopicURI = "artifact://user/memory/topic/secretive.md"
)

func openStore(t *testing.T) *memory.Store {
	t.Helper()
	store, err := memory.Open(t.Context(), t.TempDir(), memory.RepoIdentity{ID: "repo1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func session(t *testing.T) memorytool.Session {
	return memorytool.Session{Store: openStore(t)}
}

func call(t *testing.T, s memorytool.Session, tool, params string) string {
	t.Helper()
	text, err := s.Call(t.Context(), tool, json.RawMessage(params))
	if err != nil {
		t.Fatalf("%s %s: %v", tool, params, err)
	}
	return text
}

func refusal(t *testing.T, s memorytool.Session, tool, params string) string {
	t.Helper()
	text, err := s.Call(t.Context(), tool, json.RawMessage(params))
	if err == nil {
		t.Fatalf("%s %s = %q, want a refusal", tool, params, text)
	}
	return err.Error()
}

func twoRevisions(t *testing.T) memorytool.Session {
	t.Helper()
	s := session(t)
	call(t, s, memorytool.CommitName, `{"uri":"`+notesURI+`","content":"# Plan\n\n## Steps\n\nfirst\n"}`)
	call(t, s, memorytool.CommitName, `{"uri":"`+notesURI+`","content":"# Plan\n\n## Steps\n\nsecond\n","expected_rev":1}`)
	return s
}

func TestACommitAgainstAnOldRevisionIsRefused(t *testing.T) {
	s := twoRevisions(t)
	got := refusal(t, s, memorytool.CommitName, `{"uri":"`+notesURI+`","content":"third","expected_rev":1}`)
	if !strings.Contains(got, "revision has moved on") {
		t.Fatalf("refusal = %q, want a revision conflict", got)
	}
}

func TestAnArtifactReadsAtAPinnedRevisionAndHeading(t *testing.T) {
	s := twoRevisions(t)
	got := call(t, s, memorytool.ReadName, `{"uri":"`+notesURI+`","rev":1,"heading":"Steps"}`)
	if !strings.Contains(got, "rev 1,") || !strings.HasSuffix(got, "## Steps\n\nfirst\n") {
		t.Fatalf("read = %q, want the Steps section of revision 1", got)
	}
}

func TestALineWindowDropsCarriageReturnsAndLinesOutsideIt(t *testing.T) {
	s := session(t)
	call(t, s, memorytool.CommitName, `{"uri":"`+notesURI+`","content":"first\r\nsecond\r\nthird\r\n"}`)
	got := call(t, s, memorytool.ReadName, `{"uri":"`+notesURI+`","offset":2,"limit":1}`)
	if !strings.HasSuffix(got, "\n\nsecond") {
		t.Fatalf("read = %q, want only the second line without its carriage return", got)
	}
}

func TestADiffWithoutRevisionsComparesTheLastTwo(t *testing.T) {
	got := call(t, twoRevisions(t), memorytool.DiffName, `{"uri":"`+notesURI+`"}`)
	if !strings.Contains(got, "-first") || !strings.Contains(got, "+second") {
		t.Fatalf("diff = %q, want first replaced by second", got)
	}
}

func TestADiffAcrossURIsComparesTheirContent(t *testing.T) {
	s := twoRevisions(t)
	call(t, s, memorytool.CommitName, `{"uri":"artifact://team/notes/design/other.md","content":"# Other\n"}`)
	got := call(t, s, memorytool.DiffName, `{"uri":"`+notesURI+`","other_uri":"artifact://team/notes/design/other.md"}`)
	if !strings.Contains(got, "-# Plan") || !strings.Contains(got, "+# Other") {
		t.Fatalf("diff = %q, want Plan replaced by Other", got)
	}
}

func TestCommittingAHandoffURIIsRefused(t *testing.T) {
	got := refusal(t, session(t), memorytool.CommitName, `{"uri":"artifact://workflow/run-abc123/design/design.md","content":"x"}`)
	if !strings.Contains(got, "its own tool") {
		t.Fatalf("refusal = %q, want the reserved URI refusal", got)
	}
}

func TestAReadOnlySessionCannotChangeMemory(t *testing.T) {
	for name, attempt := range map[string]struct{ tool, params string }{
		"commit": {memorytool.CommitName, `{"uri":"` + notesURI + `","content":"x"}`},
		"set":    {memorytool.StateName, `{"op":"set","bucket":"state","key":"k","value":"v"}`},
		"delete": {memorytool.StateName, `{"op":"delete","bucket":"topic","key":"k"}`},
	} {
		t.Run(name, func(t *testing.T) {
			s := session(t)
			s.ReadOnly = true
			if got := refusal(t, s, attempt.tool, attempt.params); got != memorytool.ErrReadOnly {
				t.Fatalf("refusal = %q, want %q", got, memorytool.ErrReadOnly)
			}
		})
	}
}

func TestAReadOnlySessionCannotReadUserMemory(t *testing.T) {
	s := session(t)
	call(t, s, memorytool.StateName, `{"op":"set","scope":"user","bucket":"topic","key":"secretive","value":{"content":"zebra habits"}}`)
	if got := call(t, s, memorytool.ReadName, `{"uri":"`+userTopicURI+`"}`); !strings.Contains(got, "zebra") {
		t.Fatalf("writable read = %q, want the user topic", got)
	}
	if got := call(t, s, memorytool.RecallName, `{"query":"zebra","scope":"user"}`); !strings.Contains(got, "secretive") {
		t.Fatalf("writable recall = %q, want the user topic", got)
	}
	s.ReadOnly = true
	for name, attempt := range map[string]struct{ tool, params, want string }{
		"state":  {memorytool.StateName, `{"op":"get","scope":"user","bucket":"topic","key":"secretive"}`, memorytool.ErrUserScope},
		"read":   {memorytool.ReadName, `{"uri":"` + userTopicURI + `"}`, fmt.Sprintf(memorytool.ErrHidden, userTopicURI)},
		"diff":   {memorytool.DiffName, `{"uri":"` + userTopicURI + `"}`, fmt.Sprintf(memorytool.ErrHidden, userTopicURI)},
		"recall": {memorytool.RecallName, `{"query":"zebra","scope":"user"}`, memorytool.ErrUserScope},
	} {
		t.Run(name, func(t *testing.T) {
			if got := refusal(t, s, attempt.tool, attempt.params); got != attempt.want {
				t.Errorf("refusal = %q, want %q", got, attempt.want)
			}
		})
	}
	if got := call(t, s, memorytool.RecallName, `{"query":"zebra"}`); strings.Contains(got, "secretive") {
		t.Errorf("recall = %q, want no user topic", got)
	}
}

func TestCommittingATopicURIIsRefused(t *testing.T) {
	got := refusal(t, session(t), memorytool.CommitName, `{"uri":"`+userTopicURI+`","content":"x"}`)
	if want := fmt.Sprintf(memorytool.ErrReserved, userTopicURI); got != want {
		t.Fatalf("refusal = %q, want %q", got, want)
	}
}

func writeGlossary(t *testing.T, dir, canonical string) {
	t.Helper()
	terms := "[[term]]\nid = \"one\"\ncanonical = \"" + canonical + "\"\n"
	if err := os.WriteFile(filepath.Join(dir, glossary.File), []byte(terms), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAReadReportsWhetherTheGlossaryChangedSinceTheCommit(t *testing.T) {
	s := session(t)
	s.Root = t.TempDir()
	writeGlossary(t, s.Root, "account")
	call(t, s, memorytool.CommitName, `{"uri":"`+notesURI+`","content":"x"}`)
	if got := call(t, s, memorytool.ReadName, `{"uri":"`+notesURI+`"}`); !strings.Contains(got, "glossary current") {
		t.Fatalf("read = %q, want the glossary reported current", got)
	}
	writeGlossary(t, s.Root, "profile")
	if got := call(t, s, memorytool.ReadName, `{"uri":"`+notesURI+`"}`); !strings.Contains(got, "glossary stale") {
		t.Fatalf("read = %q, want the glossary reported stale", got)
	}
}

type cwdHost struct {
	spec.Host
	dir string
}

func (h cwdHost) Cwd() string { return h.dir }

func hostTool(t *testing.T, tools []toolkit.Tool, name string) toolkit.Tool {
	t.Helper()
	at := slices.IndexFunc(tools, func(tool toolkit.Tool) bool { return tool.Spec.Name == name })
	if at < 0 {
		t.Fatalf("no tool %s was offered", name)
	}
	return tools[at]
}

func TestHostToolsOfferEverythingButTheHandoff(t *testing.T) {
	var names []string
	for _, tool := range memorytool.Tools(openStore(t), nil) {
		names = append(names, tool.Spec.Name)
	}
	want := []string{memorytool.ReadName, memorytool.DiffName, memorytool.CommitName, memorytool.StateName, memorytool.RecallName}
	if !slices.Equal(names, want) {
		t.Fatalf("tools = %q, want %q", names, want)
	}
}

func TestAHostToolBindsCommitsToTheGlossaryOfTheWorkingDirectory(t *testing.T) {
	host := cwdHost{dir: t.TempDir()}
	tools := memorytool.Tools(openStore(t), host)
	writeGlossary(t, host.dir, "account")
	if _, err := hostTool(t, tools, memorytool.CommitName).Run(t.Context(), json.RawMessage(`{"uri":"`+notesURI+`","content":"x"}`), nil); err != nil {
		t.Fatal(err)
	}
	writeGlossary(t, host.dir, "profile")
	got, err := hostTool(t, tools, memorytool.ReadName).Run(t.Context(), json.RawMessage(`{"uri":"`+notesURI+`"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Text, "glossary stale") {
		t.Fatalf("read = %q, want the glossary reported stale", got.Text)
	}
}

func TestACancelledHostToolReturnsTheCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	tool := hostTool(t, memorytool.Tools(openStore(t), nil), memorytool.ReadName)
	if _, err := tool.Run(ctx, json.RawMessage(`{"uri":"`+notesURI+`"}`), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want %v", err, context.Canceled)
	}
}

func TestAStateListKeepsOnlyKeysWithThePrefix(t *testing.T) {
	s := session(t)
	for _, key := range []string{"hostname", "host", "ghost"} {
		call(t, s, memorytool.StateName, `{"op":"set","bucket":"state","value":"v","key":"`+key+`"}`)
	}
	if got := call(t, s, memorytool.StateName, `{"op":"list","bucket":"state","key":"host"}`); got != "host\nhostname\n" {
		t.Fatalf("list = %q, want only the keys starting with host, in order", got)
	}
}

func TestStateValuesAreSetListedReadAndDeleted(t *testing.T) {
	s := session(t)
	call(t, s, memorytool.StateName, `{"op":"set","bucket":"state","key":"host","value":"alpha"}`)
	if got := call(t, s, memorytool.StateName, `{"op":"list","bucket":"state"}`); got != "host\n" {
		t.Fatalf("list = %q, want the key", got)
	}
	if got := call(t, s, memorytool.StateName, `{"op":"get","bucket":"state","key":"host"}`); got != "alpha" {
		t.Fatalf("get = %q, want alpha", got)
	}
	call(t, s, memorytool.StateName, `{"op":"delete","bucket":"state","key":"host"}`)
	refusal(t, s, memorytool.StateName, `{"op":"get","bucket":"state","key":"host"}`)
}

func TestOneStateValueMoreThanTheScopeHoldsIsRefused(t *testing.T) {
	s := session(t)
	for i := range memory.MaxTopics {
		if err := s.Store.SetState(memory.ScopeRepo, strings.Repeat("k", i+1), "v"); err != nil {
			t.Fatal(err)
		}
	}
	call(t, s, memorytool.StateName, `{"op":"set","bucket":"state","key":"k","value":"replaced"}`)
	got := refusal(t, s, memorytool.StateName, `{"op":"set","bucket":"state","key":"one-more","value":"v"}`)
	if !strings.Contains(got, "exceeds the store cap") {
		t.Fatalf("refusal = %q, want the cap", got)
	}
}

func TestClearingAScopeDropsItsState(t *testing.T) {
	s := session(t)
	call(t, s, memorytool.StateName, `{"op":"set","bucket":"state","key":"host","value":"alpha"}`)
	if err := s.Store.Clear(memory.ScopeRepo); err != nil {
		t.Fatal(err)
	}
	refusal(t, s, memorytool.StateName, `{"op":"get","bucket":"state","key":"host"}`)
}

func TestAStateValueOfTheLargestSizeIsKeptAndOneByteMoreIsRefused(t *testing.T) {
	s := session(t)
	largest := strings.Repeat("v", memory.MaxTopicBytes)
	call(t, s, memorytool.StateName, `{"op":"set","bucket":"state","key":"k","value":"`+largest+`"}`)
	got := refusal(t, s, memorytool.StateName, `{"op":"set","bucket":"state","key":"k","value":"`+largest+`v"}`)
	if !strings.Contains(got, "exceeds the store cap") {
		t.Fatalf("refusal = %q, want the cap", got)
	}
}

func TestAStateKeyOfTheLongestLengthIsKeptAndOneByteMoreIsRefused(t *testing.T) {
	s := session(t)
	longest := strings.Repeat("k", memory.RuleNameMax)
	call(t, s, memorytool.StateName, `{"op":"set","bucket":"state","key":"`+longest+`","value":"v"}`)
	got := refusal(t, s, memorytool.StateName, `{"op":"set","bucket":"state","key":"`+longest+`k","value":"v"}`)
	if !strings.Contains(got, "exceeds the store cap") {
		t.Fatalf("refusal = %q, want the cap", got)
	}
}

func withHandoff(t *testing.T) memorytool.Session {
	t.Helper()
	s := session(t)
	s.Handoffs = s.Store.Artifacts()
	uri := workflow.HandoffURI("run-abc123", workflow.Stages[workflow.StagePlan])
	if _, err := s.Handoffs.Commit(t.Context(), artifact.Change{URI: uri, Content: []byte("# Chosen approach\n")}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestNamingARunReadsItsLatestHandoff(t *testing.T) {
	got := call(t, withHandoff(t), memorytool.HandoffName, `{"run_id":"run-abc123"}`)
	if !strings.Contains(got, "- # Chosen approach") {
		t.Fatalf("handoff = %q, want the outline of the design handoff", got)
	}
}

const repeatedURI = "artifact://team/notes/design/repeated.md"

func repeatedHeadings(t *testing.T) memorytool.Session {
	t.Helper()
	s := session(t)
	call(t, s, memorytool.CommitName, `{"uri":"`+repeatedURI+`","content":"# A\n## Notes\nfirst\n# B\n## Notes\nsecond\n"}`)
	return s
}

func TestAnOutlineListsRepeatedHeadingsByOccurrenceWithoutTheText(t *testing.T) {
	got := call(t, repeatedHeadings(t), memorytool.ReadName, `{"uri":"`+repeatedURI+`","rev":1,"outline":true}`)
	if !strings.Contains(got, "- ## Notes (lines 5-6, occurrence 2)") || strings.Contains(got, "second") {
		t.Fatalf("outline = %q, want the second Notes heading marked and no body text", got)
	}
}

func TestAnOccurrenceReadsThatSectionAndSaysWhichItIs(t *testing.T) {
	got := call(t, repeatedHeadings(t), memorytool.ReadName, `{"uri":"`+repeatedURI+`","heading":"Notes","occurrence":2}`)
	if !strings.Contains(got, "occurs 2 times: this is occurrence 2, lines 5-6") || !strings.HasSuffix(got, "\n\n## Notes\nsecond\n") {
		t.Fatalf("read = %q, want the second Notes section, named as occurrence 2 of 2", got)
	}
}

func TestAnOutlineOfAHeadingIsRefused(t *testing.T) {
	got := refusal(t, repeatedHeadings(t), memorytool.ReadName, `{"uri":"`+repeatedURI+`","outline":true,"heading":"Notes"}`)
	if got != memorytool.ErrOutlineOfHeading {
		t.Fatalf("refusal = %q, want %q", got, memorytool.ErrOutlineOfHeading)
	}
}

func TestAnOccurrenceWithoutAHeadingIsRefused(t *testing.T) {
	got := refusal(t, repeatedHeadings(t), memorytool.ReadName, `{"uri":"`+repeatedURI+`","occurrence":2}`)
	if got != memorytool.ErrOccurrenceAlone {
		t.Fatalf("refusal = %q, want %q", got, memorytool.ErrOccurrenceAlone)
	}
}

func TestAHandoffSectionComesWithTheOutlineOfTheWholeHandoff(t *testing.T) {
	s := withHandoff(t)
	uri := workflow.HandoffURI("run-abc123", workflow.Stages[workflow.StageExecute])
	if _, err := s.Handoffs.Commit(t.Context(), artifact.Change{URI: uri, Content: []byte("# Steps\none\n# Risks\ntwo\n")}); err != nil {
		t.Fatal(err)
	}
	got := call(t, s, memorytool.HandoffName, `{"run_id":"run-abc123","stage":"execute","heading":"Risks"}`)
	if !strings.Contains(got, "- # Steps (lines 1-2)") || !strings.HasSuffix(got, "\n\n# Risks\ntwo\n") || strings.Contains(got, "one") {
		t.Fatalf("handoff = %q, want every heading listed and only the Risks text", got)
	}
}

func TestAHandoffOutlineLeavesTheTextOut(t *testing.T) {
	got := call(t, withHandoff(t), memorytool.HandoffName, `{"run_id":"run-abc123","outline":true}`)
	if !strings.HasSuffix(got, "1 heading\n\n- # Chosen approach (lines 1-1)") {
		t.Fatalf("handoff = %q, want only the outline", got)
	}
}

func TestAHandoffWithoutARunIsRefused(t *testing.T) {
	if got := refusal(t, withHandoff(t), memorytool.HandoffName, `{}`); got != memorytool.ErrNoRun {
		t.Fatalf("refusal = %q, want %q", got, memorytool.ErrNoRun)
	}
}

func TestAMalformedRunIDIsRefused(t *testing.T) {
	got := refusal(t, withHandoff(t), memorytool.HandoffName, `{"run_id":"../other"}`)
	if !strings.Contains(got, "is not a run id") {
		t.Fatalf("refusal = %q, want the run id refusal", got)
	}
}

func TestRecallFindsArtifactsTopicsAndRulesByKind(t *testing.T) {
	s := session(t)
	call(t, s, memorytool.CommitName, `{"uri":"`+notesURI+`","content":"# Quokka plan\n"}`)
	call(t, s, memorytool.StateName, `{"op":"set","bucket":"topic","key":"quokka-care","value":{"content":"quokka diet"}}`)
	call(t, s, memorytool.StateName, `{"op":"set","bucket":"rule","key":"quokka-rule","value":{"category":"code","content":"feed the quokka"}}`)
	for kind, want := range map[string]string{"artifact": notesURI, "topic": "quokka-care.md", "rule": "quokka-rule"} {
		got := call(t, s, memorytool.RecallName, `{"query":"quokka","kinds":["`+kind+`"]}`)
		if !strings.Contains(got, want) || strings.Count(got, "\n") != 1 {
			t.Errorf("recall of %s = %q, want only the line holding %s", kind, got, want)
		}
	}
}

func TestRecallPutsWhatFitsThePathsOfTheWorkFirst(t *testing.T) {
	s := session(t)
	call(t, s, memorytool.StateName, `{"op":"set","bucket":"rule","key":"a-docs","value":{"category":"code","content":"retry wording","globs":["docs/**"]}}`)
	call(t, s, memorytool.StateName, `{"op":"set","bucket":"topic","key":"z-client","value":{"title":"Client","content":"retry backoff","applicability":["internal/**"]}}`)
	got := call(t, s, memorytool.RecallName, `{"query":"retry","paths":["internal/client.go"],"limit":1}`)
	if !strings.Contains(got, "z-client") {
		t.Fatalf("recall = %q, want the topic that applies to the path ahead of the rule", got)
	}
}

func TestRecallOfTopicsAloneSkipsTheRepoScopeOutsideARepository(t *testing.T) {
	store, err := memory.Open(t.Context(), t.TempDir(), memory.RepoIdentity{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	s := memorytool.Session{Store: store}
	call(t, s, memorytool.StateName, `{"op":"set","scope":"user","bucket":"topic","key":"quokka-care","value":{"content":"quokka diet"}}`)
	got := call(t, s, memorytool.RecallName, `{"query":"quokka","kinds":["topic"]}`)
	if !strings.Contains(got, "quokka-care.md") {
		t.Fatalf("recall = %q, want the user topic, since a missing repository only empties the repo scope", got)
	}
}

func embeddingSession(t *testing.T, url string) memorytool.Session {
	t.Helper()
	s := session(t)
	embedder, err := cold.NewOpenAIEmbedder(cold.OpenAIConfig{BaseURL: url, Model: "small"})
	if err != nil {
		t.Fatal(err)
	}
	s.Store.SetEmbedder(embedder)
	return s
}

func TestACommittedArtifactIsRecalledByVector(t *testing.T) {
	s := embeddingSession(t, testkit.EmbeddingServer(t).URL)
	call(t, s, memorytool.CommitName, `{"uri":"`+notesURI+`","content":"# Quokka plan\n"}`)
	got := call(t, s, memorytool.RecallName, `{"query":"zebra","kinds":["artifact"]}`)
	if !strings.Contains(got, notesURI) {
		t.Fatalf("recall = %q, want %s although it shares no word with the query", got, notesURI)
	}
}

func TestACommitIsKeptWithAWarningWhenTheEmbedderFails(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	s := embeddingSession(t, server.URL)
	got := call(t, s, memorytool.CommitName, `{"uri":"`+notesURI+`","content":"# Quokka plan\n"}`)
	if !strings.Contains(got, "rev 1. Warning: it is not indexed") {
		t.Fatalf("commit = %q, want the revision and a warning that it is not indexed", got)
	}
	if read := call(t, s, memorytool.ReadName, `{"uri":"`+notesURI+`"}`); !strings.Contains(read, "Quokka plan") {
		t.Fatalf("read = %q, want the committed content kept", read)
	}
}

func workerTool(t *testing.T, tools []toolloop.Tool, name string) toolloop.Tool {
	t.Helper()
	at := slices.IndexFunc(tools, func(tool toolloop.Tool) bool { return tool.Name == name })
	if at < 0 {
		t.Fatalf("no tool %s was offered", name)
	}
	return tools[at]
}

func offeredValues(t *testing.T, tool toolloop.Tool, property string) []string {
	t.Helper()
	var schema struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	return schema.Properties[property].Enum
}

func TestWorkersAreOfferedNoWritingTool(t *testing.T) {
	tools := memorytool.WorkerTools(openStore(t), "")
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	want := []string{memorytool.ReadName, memorytool.DiffName, memorytool.StateName, memorytool.RecallName}
	if !slices.Equal(names, want) {
		t.Fatalf("worker tools = %q, want %q", names, want)
	}
	state := workerTool(t, tools, memorytool.StateName)
	if got := offeredValues(t, state, "op"); !slices.Equal(got, []string{"get", "list"}) {
		t.Errorf("worker state ops = %q, want only get and list", got)
	}
	if _, err := state.Run(t.Context(), json.RawMessage(`{"op":"delete","bucket":"state","key":"k"}`)); err == nil || err.Error() != memorytool.ErrReadOnly {
		t.Errorf("worker delete error = %v, want %q", err, memorytool.ErrReadOnly)
	}
}

func TestWorkersAreOfferedOnlyRepositoryScope(t *testing.T) {
	tools := memorytool.WorkerTools(nil, "")
	for _, name := range []string{memorytool.StateName, memorytool.RecallName} {
		if got := offeredValues(t, workerTool(t, tools, name), "scope"); !slices.Equal(got, []string{memory.ScopeRepo}) {
			t.Errorf("worker %s scopes = %q, want only the repository", name, got)
		}
	}
}

func TestSavingARuleNamesTheRulesItMayContradict(t *testing.T) {
	s := session(t)
	set := func(key, content string) string {
		return call(t, s, memorytool.StateName, fmt.Sprintf(`{"op":"set","bucket":"rule","key":%q,"value":{"category":"code","content":%q}}`, key, content))
	}
	set("commits", "Write one line commit messages without a body.")
	set("errors", "Wrap errors with the operation that failed.")
	if got := set("commit-body", "Write commit messages with a body that explains why."); !strings.Contains(got, "commits") || strings.Contains(got, "Wrap errors") {
		t.Fatalf("answer = %q, want the earlier commit rule alone", got)
	}
	if got := set("errors", "Wrap errors with the operation and its input."); strings.Contains(got, "same thing") {
		t.Fatalf("answer = %q, want no rule set against its own earlier version", got)
	}
}
