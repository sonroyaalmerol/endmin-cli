package coding

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

// fakeRewriter replaces each passage it knows and runs the check the engine
// gives it, as the classifier does.
type fakeRewriter struct {
	with map[string]string
	got  []string
}

func (f *fakeRewriter) Rewrite(_ context.Context, _ prompt.Text, texts, _ []string, check func(old, rewritten string) error, _ func(error) bool) ([]string, error) {
	out := make([]string, len(texts))
	for i, text := range texts {
		f.got = append(f.got, text)
		out[i] = text
		if with, ok := f.with[text]; ok && check(text, with) == nil {
			out[i] = with
		}
	}
	return out, nil
}

func TestADoneRunsProseIsRewrittenBeforeItsCommit(t *testing.T) {
	e, marker, write := inRepository(t)
	write("cache/cache.go", "package cache\n")
	write("docs/cache.md", "# Cache\n\nThe cache is a crucial part.\nIt keeps `Get` results.\n\nWe utilize it in order to answer at once.\n\nThis line is wrong — but the reviewer keeps it.\n")
	rewriter := &fakeRewriter{with: map[string]string{
		"The cache is a crucial part.\nIt keeps `Get` results.": "The cache keeps `Get` results.",
		"add a cache, ensuring fast answers.":                   "add a cache for fast answers",
		"This line is wrong — but the reviewer keeps it.":       "This line drops its dash, but adds a crucial word.",
	}}
	e.cfg.Rewrite = rewriter
	handoff := "## Changes\nx\n\n## Commits\n- feat(cache): add a cache, ensuring fast answers. | cache/cache.go\n- docs: describe the cache | docs/cache.md\n"
	if err := e.store.WriteFile(e.store.ArtifactPath(marker.ID, workflow.StageExecute), []byte(handoff), 0o600); err != nil {
		t.Fatal(err)
	}
	e.commitRun(t.Context(), marker)
	data, err := os.ReadFile(filepath.Join(e.host.Cwd(), "docs", "cache.md"))
	if err != nil {
		t.Fatal(err)
	}
	want := "# Cache\n\nThe cache keeps `Get` results.\n\nWe use it to answer at once.\n\nThis line is wrong — but the reviewer keeps it.\n"
	if string(data) != want {
		t.Fatalf("docs/cache.md =\n%s\nwant\n%s", data, want)
	}
	if strings.Contains(strings.Join(rewriter.got, "\n"), "utilize") {
		t.Fatalf("a fix that needs no judgement went to the reviewer: %q", rewriter.got)
	}
	log := lastCommits(t, e.host.Cwd(), 2)
	if want := []string{"docs: describe the cache", "docs/cache.md", "feat(cache): add a cache for fast answers", "cache/cache.go"}; !slices.Equal(log, want) {
		t.Fatalf("log = %q, want %q", log, want)
	}
	if status := uncommitted(t, e.host.Cwd()); status != "?? mine.txt" {
		t.Fatalf("the rewrite was left out of the commit: %q", status)
	}
}

func TestUnslopCanBeTurnedOff(t *testing.T) {
	e, marker, write := inRepository(t)
	text := "# Cache\n\nWe utilize a crucial cache.\n"
	write("docs/cache.md", text)
	e.cfg.Setting = func(key string) string {
		if key == UnslopSetting {
			return "false"
		}
		return ""
	}
	handoff := "## Changes\nx\n\n## Commits\n- docs: describe the cache | docs/cache.md\n"
	if err := e.store.WriteFile(e.store.ArtifactPath(marker.ID, workflow.StageExecute), []byte(handoff), 0o600); err != nil {
		t.Fatal(err)
	}
	e.commitRun(t.Context(), marker)
	if data, _ := os.ReadFile(filepath.Join(e.host.Cwd(), "docs", "cache.md")); string(data) != text {
		t.Fatalf("docs/cache.md = %q", data)
	}
}
