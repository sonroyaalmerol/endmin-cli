package discovery

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type source struct {
	t     *testing.T
	root  string
	cache *Cache
	reads int
}

func newSource(t *testing.T) *source {
	t.Helper()
	testkit.RequireGit(t)
	s := &source{t: t, root: t.TempDir(), cache: New()}
	testkit.Git(t, s.root, "init", "-q")
	s.write(".gitignore", "gen.go\ngo.sum\n")
	s.write("a.go", "package a\n")
	s.commit()
	return s
}

func (s *source) write(name, text string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.root, name), []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *source) commit() {
	s.t.Helper()
	testkit.Git(s.t, s.root, "add", "-A")
	testkit.Git(s.t, s.root, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "c")
}

func (s *source) ask(query, answer string) {
	s.t.Helper()
	_, err := s.cache.Do(s.t.Context(), s.root, "grep_search", []byte(query), func() (string, error) {
		s.reads++
		return answer, nil
	})
	if err != nil {
		s.t.Fatal(err)
	}
}

func (s *source) wantReads(want int, why string) {
	s.t.Helper()
	if s.reads != want {
		s.t.Fatalf("tree read %d times, want %d: %s", s.reads, want, why)
	}
}

func TestARepeatedQuestionIsAnsweredWithoutReadingAgain(t *testing.T) {
	s := newSource(t)
	s.ask("q", "a.go:1: package a")
	s.ask("q", "a.go:1: package a")
	s.wantReads(1, "nothing changed")
}

func TestNothingIsReusedOutsideARepository(t *testing.T) {
	s := newSource(t)
	s.root = t.TempDir()
	s.ask("q", "no matches")
	s.ask("q", "no matches")
	s.wantReads(2, "no revision says whether the tree changed")
}

func TestAnUncommittedEditIsReadAgain(t *testing.T) {
	s := newSource(t)
	s.ask("q", "no matches")
	s.write("a.go", "package a\n\nvar x int\n")
	s.ask("q", "no matches")
	s.wantReads(2, "the working tree changed")
}

func TestANewCommitIsReadAgain(t *testing.T) {
	s := newSource(t)
	s.ask("q", "no matches")
	s.commit()
	s.ask("q", "no matches")
	s.wantReads(2, "the revision changed")
}

func TestAnIgnoredDependencyManifestChangeIsReadAgain(t *testing.T) {
	s := newSource(t)
	s.ask("q", "no matches")
	s.write("go.sum", "example.com/m v1.0.0 h1:x\n")
	s.ask("q", "no matches")
	s.wantReads(2, "go.sum changed outside the revision")
}

func TestAChangeToAnIgnoredMatchedFileIsReadAgain(t *testing.T) {
	s := newSource(t)
	s.write("gen.go", "package a\n")
	s.ask("q", "gen.go:1: package a")
	s.write("gen.go", "package b\n")
	s.ask("q", "gen.go:1: package a")
	s.wantReads(2, "a file the answer names changed outside the revision")
}

func TestTheOldestAnswerMakesWayAtTheEntryLimit(t *testing.T) {
	s := newSource(t)
	for i := range maxEntries + 1 {
		s.ask(strconv.Itoa(i), "no matches")
	}
	s.ask("1", "no matches")
	s.wantReads(maxEntries+1, "the second oldest answer is still kept")
	s.ask("0", "no matches")
	s.wantReads(maxEntries+2, "the oldest answer was dropped")
}

func TestOnlyAnAnswerWithinTheSizeLimitIsKept(t *testing.T) {
	s := newSource(t)
	s.ask("fits", strings.Repeat("x", maxEntryBytes))
	s.ask("fits", "")
	s.wantReads(1, "an answer at the limit is kept")
	s.ask("big", strings.Repeat("x", maxEntryBytes+1))
	s.ask("big", "")
	s.wantReads(3, "an answer over the limit is not kept")
}
