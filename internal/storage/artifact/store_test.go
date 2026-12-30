package artifact_test

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
)

const document = "# Plan\n\nintro\n\n## Steps\n\none\n\n### Detail\n\ntwo\n\nRisks\n-----\n\n```\n# not a heading\n```\n"

var plan = artifact.URI{Scope: "repo", RunID: "run1", Stage: "plan", Name: "plan"}

func openEngine(t testing.TB) *storage.Engine {
	t.Helper()
	engine, err := storage.OpenEngine(t.Context(), t.TempDir())
	if err != nil {
		t.Fatalf("open the engine: %v", err)
	}
	t.Cleanup(func() {
		if err := engine.Close(); err != nil {
			t.Errorf("close the engine: %v", err)
		}
	})
	return engine
}

func commit(t testing.TB, store *artifact.Store, change artifact.Change) artifact.Revision {
	t.Helper()
	revision, err := store.Commit(t.Context(), change)
	if err != nil {
		t.Fatalf("commit %s: %v", change.URI, err)
	}
	return revision
}

func writeGlossary(t *testing.T, root, canonical string) {
	t.Helper()
	file := "[[term]]\nid = \"a\"\ncanonical = \"" + canonical + "\"\n"
	if err := os.WriteFile(filepath.Join(root, glossary.File), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestParsedURIsPrintAsTheyWereWritten(t *testing.T) {
	for _, raw := range []string{"artifact://repo/run1/plan/plan.md", "artifact://user/memory/topic/go-build.md"} {
		uri, err := artifact.ParseURI(raw)
		if err != nil || uri.String() != raw {
			t.Errorf("ParseURI(%q) = %q, %v; want it unchanged", raw, uri, err)
		}
	}
}

func TestURIsThatAreNotCanonicalAreRefused(t *testing.T) {
	for _, raw := range []string{
		"file://repo/run1/plan/plan.md",
		"repo/run1/plan/plan.md",
		"artifact://repo/run1/plan.md",
		"artifact://repo/run1/plan/sub/plan.md",
		"artifact://repo/run1/plan/plan.txt",
		"artifact://repo/../plan/plan.md",
		"artifact://repo//plan/plan.md",
		"artifact://repo/run1/plan/.md",
	} {
		if uri, err := artifact.ParseURI(raw); !errors.Is(err, artifact.ErrBadURI) {
			t.Errorf("ParseURI(%q) = %q, %v; want ErrBadURI", raw, uri, err)
		}
	}
}

func TestCommittingAURIWithAnEscapingPartWritesNothing(t *testing.T) {
	engine := openEngine(t)
	escaping := artifact.URI{Scope: "repo", RunID: "..", Stage: "plan", Name: "plan"}
	if _, err := engine.Artifacts.Commit(t.Context(), artifact.Change{URI: escaping}); !errors.Is(err, artifact.ErrBadURI) {
		t.Fatalf("commit %s: %v; want ErrBadURI", escaping, err)
	}
	var records int
	err := engine.DB.View(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM stream_index`).Scan(&records)
	})
	if err != nil || records != 0 {
		t.Fatalf("%d records, %v; want none", records, err)
	}
}

func TestAnIndentedHeadingStartsItsSectionAtTheLineStart(t *testing.T) {
	store := openEngine(t).Artifacts
	commit(t, store, artifact.Change{URI: plan, Content: []byte("intro\n\n  ## Steps\none\n")})
	read, err := store.ReadHeading(t.Context(), plan, 0, "Steps")
	if err != nil || string(read.Content) != "  ## Steps\none\n" {
		t.Fatalf("section = %q, %v; want the whole heading line", read.Content, err)
	}
}

func TestTheOutlineNamesEachHeadingAndTheLinesItCovers(t *testing.T) {
	var got []artifact.Heading
	for _, h := range artifact.Outline([]byte(document)) {
		got = append(got, artifact.Heading{Level: h.Level, Title: h.Title, StartLine: h.StartLine, EndLine: h.EndLine})
	}
	want := []artifact.Heading{
		{Level: 1, Title: "Plan", StartLine: 1, EndLine: 18},
		{Level: 2, Title: "Steps", StartLine: 5, EndLine: 12},
		{Level: 3, Title: "Detail", StartLine: 9, EndLine: 12},
		{Level: 2, Title: "Risks", StartLine: 13, EndLine: 18},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("outline = %+v; want %+v, without the fenced line", got, want)
	}
}

func TestAHeadingWithoutATitleStillHasItsLines(t *testing.T) {
	got := artifact.Outline([]byte("text\n\n##\nbody"))
	if len(got) != 1 || got[0].Title != "" || got[0].StartLine != 3 || got[0].EndLine != 4 {
		t.Fatalf("outline = %+v; want one untitled heading on lines 3 to 4", got)
	}
}

func TestACommittedDocumentReadsBackWithItsRevision(t *testing.T) {
	store := openEngine(t).Artifacts
	written := commit(t, store, artifact.Change{URI: plan, Content: []byte(document)})
	read, err := store.Read(t.Context(), plan, 0)
	if err != nil {
		t.Fatal(err)
	}
	if written.Rev != 1 || read.Revision != written || string(read.Content) != document {
		t.Fatalf("read %+v %q; want revision %+v with the committed content", read.Revision, read.Content, written)
	}
}

func TestACommitAgainstAnOldRevisionChangesNothing(t *testing.T) {
	store := openEngine(t).Artifacts
	commit(t, store, artifact.Change{URI: plan, Content: []byte("one\n")})
	commit(t, store, artifact.Change{URI: plan, ExpectedRev: 1, Content: []byte("two\n")})
	for _, expected := range []int64{0, 1, 3} {
		_, err := store.Commit(t.Context(), artifact.Change{URI: plan, ExpectedRev: expected, Content: []byte("lost\n")})
		if !errors.Is(err, artifact.ErrRevConflict) {
			t.Errorf("commit expecting revision %d: %v; want ErrRevConflict", expected, err)
		}
	}
	read, err := store.Read(t.Context(), plan, 0)
	if err != nil || read.Rev != 2 || string(read.Content) != "two\n" {
		t.Fatalf("read = %d %q, %v; want revision 2 untouched", read.Rev, read.Content, err)
	}
}

func TestOnlyOneOfConcurrentCommitsOfARevisionWins(t *testing.T) {
	store := openEngine(t).Artifacts
	results := make(chan error, 8)
	var writers sync.WaitGroup
	for range cap(results) {
		writers.Go(func() {
			_, err := store.Commit(t.Context(), artifact.Change{URI: plan, Content: []byte("mine\n")})
			results <- err
		})
	}
	writers.Wait()
	close(results)
	won, lost := 0, 0
	for err := range results {
		if err == nil {
			won++
		} else if errors.Is(err, artifact.ErrRevConflict) {
			lost++
		}
	}
	if won != 1 || lost != cap(results)-1 {
		t.Fatalf("%d won and %d conflicted; want one winner and the rest conflicting", won, lost)
	}
}

func TestReadingAHeadingGivesItsSectionOnly(t *testing.T) {
	store := openEngine(t).Artifacts
	commit(t, store, artifact.Change{URI: plan, Content: []byte(document)})
	read, err := store.ReadHeading(t.Context(), plan, 0, "steps")
	if err != nil {
		t.Fatal(err)
	}
	if want := "## Steps\n\none\n\n### Detail\n\ntwo\n\n"; string(read.Content) != want {
		t.Fatalf("section = %q; want %q", read.Content, want)
	}
}

func TestReadingAHeadingOfAnEarlierRevisionGivesThatRevisionsSection(t *testing.T) {
	store := openEngine(t).Artifacts
	commit(t, store, artifact.Change{URI: plan, Content: []byte("## Steps\nfirst\n")})
	commit(t, store, artifact.Change{URI: plan, ExpectedRev: 1, Content: []byte("## Steps\nsecond\n")})
	read, err := store.ReadHeading(t.Context(), plan, 1, "Steps")
	if err != nil || read.Rev != 1 || string(read.Content) != "## Steps\nfirst\n" {
		t.Fatalf("section = revision %d %q, %v; want the section as revision 1 had it", read.Rev, read.Content, err)
	}
}

func TestADocumentWhoseFirstHeadingHasNoTitleIsIndexedByItsName(t *testing.T) {
	engine := openEngine(t)
	commit(t, engine.Artifacts, artifact.Change{URI: plan, Content: []byte("##\nbody\n")})
	var indexed string
	err := engine.DB.View(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `SELECT title FROM artifacts_fts WHERE uri = ?`, plan.String()).Scan(&indexed)
	})
	if err != nil || indexed != plan.Name {
		t.Fatalf("title = %q, %v; want %q, as the heading names nothing", indexed, err, plan.Name)
	}
}

func TestReadingAHeadingThatIsNotThereFails(t *testing.T) {
	store := openEngine(t).Artifacts
	commit(t, store, artifact.Change{URI: plan, Content: []byte(document)})
	if _, err := store.ReadHeading(t.Context(), plan, 0, "not a heading"); !errors.Is(err, artifact.ErrNoHeading) {
		t.Fatalf("err = %v; want ErrNoHeading", err)
	}
}

const repeated = "# A\n## Notes\nfirst\n# B\n## notes\nsecond\n"

func TestASectionOccurrencePicksAmongHeadingsOfTheSameName(t *testing.T) {
	store := openEngine(t).Artifacts
	commit(t, store, artifact.Change{URI: plan, Content: []byte(repeated)})
	section, err := store.ReadSection(t.Context(), plan, 0, "Notes", 2)
	if err != nil || string(section.Content) != "## notes\nsecond\n" || section.Occurrences != 2 || section.Heading.Occurrence != 2 || section.Heading.StartLine != 5 {
		t.Fatalf("section = %+v %q, %v; want the second of 2 Notes headings, from line 5", section.Heading, section.Content, err)
	}
}

func TestASectionWithoutAnOccurrenceIsTheFirstOfThatName(t *testing.T) {
	store := openEngine(t).Artifacts
	commit(t, store, artifact.Change{URI: plan, Content: []byte(repeated)})
	section, err := store.ReadSection(t.Context(), plan, 0, "Notes", 0)
	if err != nil || string(section.Content) != "## Notes\nfirst\n" {
		t.Fatalf("section = %q, %v; want the first Notes section, as no occurrence was named", section.Content, err)
	}
}

func TestAnOccurrenceBeyondTheHeadingsOfThatNameFails(t *testing.T) {
	store := openEngine(t).Artifacts
	commit(t, store, artifact.Change{URI: plan, Content: []byte(repeated)})
	section, err := store.ReadSection(t.Context(), plan, 0, "Notes", 3)
	if !errors.Is(err, artifact.ErrNoHeading) {
		t.Fatalf("section = %q, %v; want ErrNoHeading, as there are 2 Notes headings", section.Content, err)
	}
}

func TestTheOutlineOfAnEarlierRevisionNamesThatRevisionsHeadings(t *testing.T) {
	store := openEngine(t).Artifacts
	commit(t, store, artifact.Change{URI: plan, Content: []byte("# Old\n")})
	commit(t, store, artifact.Change{URI: plan, ExpectedRev: 1, Content: []byte("# New\n")})
	contents, err := store.Outline(t.Context(), plan, 1)
	if err != nil || contents.Rev != 1 || len(contents.Headings) != 1 || contents.Headings[0].Title != "Old" {
		t.Fatalf("outline = revision %d %+v, %v; want the Old heading of revision 1", contents.Rev, contents.Headings, err)
	}
}

func TestAMissingRevisionIsNamedInTheError(t *testing.T) {
	store := openEngine(t).Artifacts
	commit(t, store, artifact.Change{URI: plan})
	_, err := store.Outline(t.Context(), plan, 7)
	if !errors.Is(err, artifact.ErrNotFound) || !strings.Contains(err.Error(), "rev 7") {
		t.Fatalf("err = %v; want ErrNotFound naming rev 7, as the artifact itself exists", err)
	}
}

func TestReadingWhatWasNeverCommittedFails(t *testing.T) {
	store := openEngine(t).Artifacts
	if _, err := store.Read(t.Context(), plan, 0); !errors.Is(err, artifact.ErrNotFound) {
		t.Errorf("read a missing artifact: %v; want ErrNotFound", err)
	}
	commit(t, store, artifact.Change{URI: plan})
	if _, err := store.Read(t.Context(), plan, 2); !errors.Is(err, artifact.ErrNotFound) {
		t.Errorf("read a missing revision: %v; want ErrNotFound", err)
	}
}

func TestADiffShowsTheLinesThatChangedBetweenRevisions(t *testing.T) {
	store := openEngine(t).Artifacts
	commit(t, store, artifact.Change{URI: plan, Content: []byte("kept\nold\n")})
	commit(t, store, artifact.Change{URI: plan, ExpectedRev: 1, Content: []byte("kept\nnew\n")})
	diff, err := store.Diff(t.Context(), plan, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "@@ -1,2 +1,2 @@\n kept\n-old\n+new\n") {
		t.Fatalf("diff = %q; want a unified hunk replacing old with new", diff)
	}
}

func TestADiffFromRevisionZeroAddsTheWholeDocument(t *testing.T) {
	store := openEngine(t).Artifacts
	commit(t, store, artifact.Change{URI: plan, Content: []byte("first\n")})
	diff, err := store.Diff(t.Context(), plan, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "--- /dev/null") || !strings.Contains(diff, "+first\n") {
		t.Fatalf("diff = %q; want the document added", diff)
	}
}

func TestARevisionIsStaleOnceTheGlossaryChanges(t *testing.T) {
	store := openEngine(t).Artifacts
	root := t.TempDir()
	writeGlossary(t, root, "apple")
	revision := commit(t, store, artifact.Change{URI: plan, GlossaryRoot: root})
	before, err := revision.Stale(root)
	if err != nil || before || revision.GlossaryHash == "" {
		t.Fatalf("stale = %v with hash %q, %v; want a bound, current revision", before, revision.GlossaryHash, err)
	}
	writeGlossary(t, root, "apricot")
	read, err := store.Read(t.Context(), plan, 0)
	if err != nil {
		t.Fatal(err)
	}
	after, err := read.Stale(root)
	if err != nil || !after {
		t.Fatalf("stale = %v, %v after a rename; want true", after, err)
	}
}

func TestTheSearchIndexHoldsOnlyTheLatestRevision(t *testing.T) {
	engine := openEngine(t)
	commit(t, engine.Artifacts, artifact.Change{URI: plan, Content: []byte("# Title\n\nzebra\n")})
	commit(t, engine.Artifacts, artifact.Change{URI: plan, ExpectedRev: 1, Content: []byte("# Title\n\nyak\n")})
	matches := func(word string) (count int) {
		err := engine.DB.View(t.Context(), func(tx *sql.Tx) error {
			return tx.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM artifacts_fts WHERE artifacts_fts MATCH ?`, word).Scan(&count)
		})
		if err != nil {
			t.Fatal(err)
		}
		return count
	}
	if old, latest := matches("zebra"), matches("yak"); old != 0 || latest != 1 {
		t.Fatalf("matches = %d old and %d latest; want 0 and 1", old, latest)
	}
}

func BenchmarkArtifactCommit(b *testing.B) {
	store := openEngine(b).Artifacts
	content := []byte(strings.Repeat(document, 100))
	b.SetBytes(int64(len(content)))
	b.ReportAllocs()
	var rev int64
	for b.Loop() {
		rev = commit(b, store, artifact.Change{URI: plan, ExpectedRev: rev, Content: content}).Rev
	}
}

func BenchmarkArtifactReadHeading(b *testing.B) {
	store := openEngine(b).Artifacts
	content := []byte(strings.Repeat(document, 100))
	commit(b, store, artifact.Change{URI: plan, Content: content})
	b.SetBytes(int64(len(content)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := store.ReadHeading(b.Context(), plan, 0, "Steps"); err != nil {
			b.Fatal(err)
		}
	}
}
