package coding_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// TestCodeImpactAcceptsTheSingularSymbol pins that code_impact takes the
// singular symbol the other code tools use. Models carry that argument over,
// and a refusal costs them a turn to rediscover the plural.
func TestCodeImpactAcceptsTheSingularSymbol(t *testing.T) {
	e := newEnv(t)
	must(t, os.WriteFile(filepath.Join(e.project, "go.mod"), []byte("module retrymod\n\ngo 1.22\n"), 0o600))
	source := "package retry\n\nfunc Retry(n int) int { return backoff(n) }\n\nfunc backoff(n int) int { return n }\n"
	must(t, os.WriteFile(filepath.Join(e.project, "retry.go"), []byte(source), 0o600))
	e.fake.SetAllTools(append(e.fake.All(), coding.ToolCodeImpact))
	e.startResearch("Map the retry pipeline.")

	plural, err := e.execute(coding.ToolCodeImpact, `{"symbols":["retrymod.backoff"]}`)
	must(t, err)
	singular, err := e.execute(coding.ToolCodeImpact, `{"symbol":"retrymod.backoff"}`)
	if err != nil {
		t.Fatalf("code_impact with symbol failed: %v; want the same impact as with symbols", err)
	}
	if singular.Text != plural.Text {
		t.Fatalf("code_impact symbol = %q, want what symbols gives: %q", singular.Text, plural.Text)
	}
}
