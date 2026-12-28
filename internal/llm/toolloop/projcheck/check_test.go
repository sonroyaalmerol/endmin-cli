package projcheck

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
)

func TestPytestThatCollectsNothingIsEmpty(t *testing.T) {
	result := checkResult("/work", "test", []string{"pytest"}, &process.RunResult{Code: 5})
	if result.Status != projectcheck.StatusEmpty {
		t.Errorf("status = %s, want empty since pytest exit 5 means it collected no test", result.Status)
	}
}

func TestACheckWithDroppedOutputIsIncomplete(t *testing.T) {
	result := checkResult("/work", "build", []string{"go", "build"}, &process.RunResult{Dropped: true})
	if result.Complete {
		t.Error("a run with dropped output is complete, want incomplete")
	}
}

func TestFailureIndexIncludesTestAndLocation(t *testing.T) {
	result := checkResult("/work", "test", []string{"go", "test"}, &process.RunResult{Code: 1, Stdout: `{"Action":"run","Package":"calc","Test":"TestSum"}
{"Action":"output","Package":"calc","Test":"TestSum","Output":"calc_test.go:12: want 4\n"}
{"Action":"fail","Package":"calc","Test":"TestSum"}
`})
	if got := failureNote(result); got != "Failure index (1 tests, 1 diagnostics)\ntest \"calc\" \"TestSum\"\ncalc_test.go:12: want 4\n" {
		t.Fatalf("index %q", got)
	}
}
