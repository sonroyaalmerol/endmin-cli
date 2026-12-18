package coding

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

// fakeRewriter replaces each passage it knows and runs the check the engine
// gives it, as the classifier does.
type fakeRewriter struct {
	with map[string]string
	got  []string
}

func (f *fakeRewriter) Rewrite(_ context.Context, _ prompt.Text, passages []classifier.Passage, check func(old, rewritten string) error, _ func(error) bool) ([]string, error) {
	out := make([]string, len(passages))
	for i, p := range passages {
		f.got = append(f.got, p.Text)
		out[i] = p.Text
		if text, ok := f.with[p.Text]; ok && check(p.Text, text) == nil {
			out[i] = text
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
	log := gitIn(t, e.host.Cwd(), "log", "--format=%s", "-2")
	if log != "docs: describe the cache\nfeat(cache): add a cache for fast answers\n" {
		t.Fatalf("log =\n%s", log)
	}
	if status := gitIn(t, e.host.Cwd(), "status", "--porcelain"); strings.TrimSpace(status) != "?? mine.txt" {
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
