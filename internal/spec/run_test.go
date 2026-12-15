package spec

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func newRun(t *testing.T, graph StageGraph) *StageRun {
	t.Helper()
	return &StageRun{Dir: t.TempDir(), Graph: graph}
}

func acceptStage(t *testing.T, run *StageRun, stage StageID, outcome Outcome) string {
	t.Helper()
	schema, err := run.Schema(stage)
	if err != nil {
		t.Fatal(err)
	}
	violations, path, err := run.Accept(StageOutput{Stage: stage, Outcome: outcome, Markdown: validMarkdown(schema)})
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 0 {
		t.Fatalf("%s/%s: violations = %+v", stage, outcome, violations)
	}
	return path
}

func TestAcceptWritesAtomicallyAndLoadRoundTrips(t *testing.T) {
	run := newRun(t, MainStageGraph())
	schema, err := run.Schema(StageResearch)
	if err != nil {
		t.Fatal(err)
	}
	markdown := validMarkdown(schema) + "\nTrailing prose."
	wantPath := filepath.Join(run.Dir, "01_research", "output", "research.md")
	violations, path, err := run.Accept(StageOutput{Stage: StageResearch, Outcome: OutcomeAdvance, Markdown: markdown})
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 0 {
		t.Fatalf("violations = %+v", violations)
	}
	if path != wantPath {
		t.Fatalf("path = %q, want %q", path, wantPath)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("mode = %v, want 0600", perm)
	}
	loaded, err := run.Load(StageResearch)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Stage != StageResearch || loaded.Outcome != OutcomeAdvance {
		t.Fatalf("loaded = %+v", loaded)
	}
	if loaded.Markdown != strings.TrimSpace(markdown)+"\n" {
		t.Fatalf("markdown = %q", loaded.Markdown)
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
}

func TestAcceptReturnsViolationsWithoutWriting(t *testing.T) {
	run := newRun(t, MainStageGraph())
	path, err := run.OutputPath(StageDesign)
	if err != nil {
		t.Fatal(err)
	}
	violations, gotPath, err := run.Accept(StageOutput{Stage: StageDesign, Outcome: OutcomeAdvance, Markdown: "## Risks\n\nProse.\n"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(violations, ViolationMissingHeading) {
		t.Fatalf("violations = %+v, want a missing heading", violations)
	}
	if gotPath != "" {
		t.Fatalf("path = %q, want none", gotPath)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat = %v, want not exist", err)
	}
}

func TestAdvanceRequiresAStoredOutput(t *testing.T) {
	run := newRun(t, MainStageGraph())
	if _, err := run.Advance(StageResearch, VerdictAccept); !errors.Is(err, ErrMissingOutput) {
		t.Fatalf("missing output error = %v, want %v", err, ErrMissingOutput)
	}
	acceptStage(t, run, StageResearch, OutcomeAdvance)
	if next, err := run.Advance(StageResearch, VerdictAccept); err != nil || next != StageDesign {
		t.Fatalf("advance = %q, %v, want %q", next, err, StageDesign)
	}
	if next, err := run.Advance(StageDesign, VerdictAccept); !errors.Is(err, ErrMissingOutput) {
		t.Fatalf("design before its output: next = %q, err = %v, want %v", next, err, ErrMissingOutput)
	}
}

func TestAdvanceRejectsCorruptStoredOutput(t *testing.T) {
	run := newRun(t, MainStageGraph())
	path, err := run.OutputPath(StageResearch)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("## Evidence\n\nProse.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Advance(StageResearch, VerdictAccept); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("no outcome sidecar: error = %v, want %v", err, ErrInvalidOutput)
	}
	if err := os.WriteFile(path+outcomeFileSuffix, []byte("advance\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Advance(StageResearch, VerdictAccept); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("missing heading: error = %v, want %v", err, ErrInvalidOutput)
	}
	if err := os.WriteFile(path, []byte("# Findings\n\n## Findings\n\nProse.\n\n## Evidence\n\nProse.\n\n## Open questions\n\nProse.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+outcomeFileSuffix, []byte("changes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Advance(StageResearch, VerdictAccept); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("invalid outcome: error = %v, want %v", err, ErrInvalidOutput)
	}
	if _, err := run.Load(StageResearch); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("Load error = %v, want %v", err, ErrInvalidOutput)
	}
}

func TestAdvanceRoutesTheOutcomeRoute(t *testing.T) {
	run := newRun(t, MainStageGraph())
	acceptStage(t, run, StageResearch, OutcomeDone)
	if next, err := run.Advance(StageResearch, VerdictAccept); err != nil || next != stageEnd {
		t.Fatalf("research done = %q, %v, want the end", next, err)
	}
	acceptStage(t, run, StagePlan, OutcomeBlocked)
	if next, err := run.Advance(StagePlan, VerdictAccept); err != nil || next != StageResearch {
		t.Fatalf("plan blocked = %q, %v, want research", next, err)
	}
	acceptStage(t, run, StageDesign, OutcomeAdvance)
	if next, err := run.Advance(StageDesign, VerdictRecover); err != nil || next != StageResearch {
		t.Fatalf("recover = %q, %v, want research", next, err)
	}
	if next, err := run.Advance(StageDesign, VerdictHalt); err != nil || next != stageEnd {
		t.Fatalf("halt = %q, %v, want the end", next, err)
	}
}

func TestAdvanceCapsRevisionsAndFallsBackToTheOutcome(t *testing.T) {
	run := newRun(t, MainStageGraph())
	acceptStage(t, run, StageResearch, OutcomeAdvance)
	for i := 1; i <= ReviseCap; i++ {
		next, err := run.Advance(StageResearch, VerdictRevise)
		if err != nil || next != StageResearch {
			t.Fatalf("revision %d = %q, %v, want %q", i, next, err, StageResearch)
		}
		if got := run.ReviseCount(StageResearch); got != i {
			t.Fatalf("revision %d count = %d", i, got)
		}
	}
	next, err := run.Advance(StageResearch, VerdictRevise)
	if err != nil || next != StageDesign {
		t.Fatalf("over-cap revision = %q, %v, want %q", next, err, StageDesign)
	}
	if got := run.ReviseCount(StageResearch); got != 0 {
		t.Fatalf("revision count after leaving the stage = %d, want 0", got)
	}
}

func TestAdvanceCappedRevisionUsesTheDoneOutcome(t *testing.T) {
	run := newRun(t, MainStageGraph())
	acceptStage(t, run, StageResearch, OutcomeDone)
	for range ReviseCap {
		if next, err := run.Advance(StageResearch, VerdictRevise); err != nil || next != StageResearch {
			t.Fatalf("revision = %q, %v, want %q", next, err, StageResearch)
		}
	}
	next, err := run.Advance(StageResearch, VerdictRevise)
	if err != nil || next != stageEnd {
		t.Fatalf("over-cap revision = %q, %v, want the end", next, err)
	}
}

func TestAdvanceRejectsUnknownVerdictBeforeReadingTheOutput(t *testing.T) {
	run := newRun(t, MainStageGraph())
	if _, err := run.Advance(StageResearch, Verdict("bogus")); !errors.Is(err, ErrUnknownVerdict) {
		t.Fatalf("error = %v, want %v", err, ErrUnknownVerdict)
	}
}

func TestRunRejectsUnknownStagesAndMissingDir(t *testing.T) {
	run := newRun(t, MainStageGraph())
	if _, err := run.Load(StageID("nope")); !errors.Is(err, ErrUnknownStage) {
		t.Fatalf("Load error = %v, want %v", err, ErrUnknownStage)
	}
	if _, err := run.OutputPath(StageID("nope")); !errors.Is(err, ErrUnknownStage) {
		t.Fatalf("OutputPath error = %v, want %v", err, ErrUnknownStage)
	}
	if _, _, err := run.Accept(StageOutput{Stage: StageID("nope"), Outcome: OutcomeAdvance, Markdown: "x"}); !errors.Is(err, ErrUnknownStage) {
		t.Fatalf("Accept error = %v, want %v", err, ErrUnknownStage)
	}
	schema, ok := LookupSchema(StageResearch)
	if !ok {
		t.Fatal("research schema missing")
	}
	bare := &StageRun{}
	if _, _, err := bare.Accept(StageOutput{Stage: StageResearch, Outcome: OutcomeAdvance, Markdown: validMarkdown(schema)}); !errors.Is(err, ErrNoDir) {
		t.Fatalf("Accept without a dir error = %v, want %v", err, ErrNoDir)
	}
}

func TestRunUsesCustomSchemas(t *testing.T) {
	run := &StageRun{
		Dir: t.TempDir(),
		Schemas: Schemas{
			StageBrief: {
				Name:     "brief",
				File:     "brief.md",
				MaxBytes: 4,
				Outcomes: []Outcome{OutcomeAdvance},
			},
		},
		Graph: MainStageGraph(),
	}
	violations, path, err := run.Accept(StageOutput{Stage: StageBrief, Outcome: OutcomeAdvance, Markdown: "too long"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(violations, ViolationOversize) || path != "" {
		t.Fatalf("violations = %+v, path = %q", violations, path)
	}
	if _, _, err := run.Accept(StageOutput{Stage: StageResearch, Outcome: OutcomeAdvance, Markdown: validMarkdown(mustSchema(t, StageResearch))}); err != nil {
		t.Fatalf("research fell through to the default schema: %v", err)
	}
}

func mustSchema(t *testing.T, stage StageID) Schema {
	t.Helper()
	schema, ok := LookupSchema(stage)
	if !ok {
		t.Fatalf("Lookup(%q) missing", stage)
	}
	return schema
}

func TestRunHandlesConcurrentRevisions(t *testing.T) {
	run := newRun(t, MainStageGraph())
	acceptStage(t, run, StageResearch, OutcomeAdvance)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			next, err := run.Advance(StageResearch, VerdictRevise)
			if err != nil {
				t.Errorf("Advance error = %v", err)
			}
			if next != StageResearch && next != StageDesign {
				t.Errorf("Advance next = %q, want %q or %q", next, StageResearch, StageDesign)
			}
			if count := run.ReviseCount(StageResearch); count > ReviseCap {
				t.Errorf("revision count = %d, want at most %d", count, ReviseCap)
			}
		})
	}
	wg.Wait()
}
