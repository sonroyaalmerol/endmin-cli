package contextbudget_test

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/contextbudget"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelsdev"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestSettingsWindowWinsOverTheCatalog(t *testing.T) {
	model := "anthropic/" + modelsdev.Default().Chat("anthropic")[0]
	known := contextbudget.ConfiguredWindow(spec.ModelConfig{}, model)
	if known <= 0 {
		t.Fatalf("precondition: the catalog window of %s = %d, want it known", model, known)
	}
	configured := spec.ModelConfig{ContextWindows: map[string]int{model: known / 2}}
	if got := contextbudget.ConfiguredWindow(configured, model); got != known/2 {
		t.Fatalf("window = %d, want the configured %d", got, known/2)
	}
}

func TestBudgetIsExceededFromTheWatermark(t *testing.T) {
	budget := contextbudget.Budget{Window: 1000}
	if budget.Exceeded(799) {
		t.Fatal("799 of 1000 tokens exceeded the budget, want the prompt kept below 80 percent")
	}
	if !budget.Exceeded(800) {
		t.Fatal("800 of 1000 tokens did not exceed the budget, want compaction from 80 percent")
	}
}

func TestBudgetReservesRoomForALargeReply(t *testing.T) {
	budget := contextbudget.Budget{Window: 1000, Output: 400}
	if budget.Exceeded(599) {
		t.Fatal("599 tokens exceeded a 1000 token window with a 400 token reply")
	}
	if !budget.Exceeded(600) {
		t.Fatal("600 tokens did not exceed a 1000 token window with a 400 token reply")
	}
}

func TestReplyReserveNeverTakesMoreThanHalfTheWindow(t *testing.T) {
	req := llm.ChatRequest{Provider: "openai", Model: "custom", MaxTokens: 5000}
	(&llm.Client{}).BudgetReply(&req, 1000, true)
	budget := contextbudget.Budget{Window: 1000, Output: int64(req.MaxTokens)}
	if budget.Exceeded(499) {
		t.Fatal("499 tokens exceeded the budget, want half the window left for the prompt")
	}
	if !budget.Exceeded(500) {
		t.Fatal("500 of 1000 tokens did not exceed the budget, want half the window reserved for the reply")
	}
}

func TestTargetLeavesRoomForToolSchemas(t *testing.T) {
	plain := contextbudget.Budget{Window: 1000}.Target()
	withTools := contextbudget.Budget{Window: 1000, SchemaTokens: 100}.Target()
	if want := plain - 100*4; withTools != want {
		t.Fatalf("target = %d bytes, want %d because the schemas share the prompt", withTools, want)
	}
}

func TestTargetStaysBelowAReplyLimitedWatermark(t *testing.T) {
	budget := contextbudget.Budget{Window: 1000, Output: 500}
	if got := budget.Target(); got != 400*4 {
		t.Fatalf("target = %d bytes, want 80 percent of the 500 tokens the reply leaves", got)
	}
}

func userPrompt(bytes int) []llm.Message {
	return []llm.Message{{Role: "user", Content: strings.Repeat("x", bytes)}}
}

func TestFitsRejectsAPromptThatOnlyTheRawEstimateWouldAccept(t *testing.T) {
	budget := contextbudget.Budget{Window: 1000, Calibration: contextbudget.Calibration{Reported: 1000, Estimated: 500}}
	prompt := userPrompt(2000)
	if raw := contextbudget.PromptTokens(prompt, nil); raw > budget.Window {
		t.Fatalf("precondition: raw estimate = %d tokens, want it within the window of %d", raw, budget.Window)
	}
	if budget.Fits(prompt) {
		t.Fatal("the prompt fits, want it rejected because the provider counts 500 tokens more than the estimate of the prompt")
	}
}

func TestFitsAddsTheReportedOverheadRatherThanScalingByIt(t *testing.T) {
	budget := contextbudget.Budget{Window: 1000, Calibration: contextbudget.Calibration{Reported: 900, Estimated: 100}}
	if !budget.Fits(userPrompt(600)) {
		t.Fatal("the prompt does not fit, want it accepted because 800 tokens of overhead leave room for it")
	}
}

func TestFitsScalesTheOverheadDownWithACompactedPrompt(t *testing.T) {
	budget := contextbudget.Budget{Window: 1000, Calibration: contextbudget.Calibration{Reported: 3000, Estimated: 1000}}
	if !budget.Fits(userPrompt(800)) {
		t.Fatal("the prompt does not fit, want it accepted because three times its estimate is within the window")
	}
}

func TestFitsCalibratesTheSchemasOfAnEmptyConversation(t *testing.T) {
	budget := contextbudget.Budget{Window: 1000, SchemaTokens: 501, Calibration: contextbudget.Calibration{Reported: 1000, Estimated: 500}}
	if budget.Fits(nil) {
		t.Fatal("the schemas fit, want them rejected because the provider counts them as 1002 of 1000 tokens")
	}
}

func TestFitsAcceptsCalibratedSchemasThatFillTheWindow(t *testing.T) {
	budget := contextbudget.Budget{Window: 1000, SchemaTokens: 500, Calibration: contextbudget.Calibration{Reported: 1000, Estimated: 500}}
	if !budget.Fits(nil) {
		t.Fatal("the schemas do not fit, want them accepted because the provider counts them as exactly 1000 of 1000 tokens")
	}
}

func TestCalibrationAddsGrowthToTheReportedPrompt(t *testing.T) {
	calibration := contextbudget.Calibration{Reported: 5000, Estimated: 500}
	if got := calibration.Grown(8500); got != 13000 {
		t.Fatalf("grown prompt = %d tokens, want the reported 5000 plus the 8000 added since", got)
	}
}

func TestCalibrationNeverLowersAnEstimate(t *testing.T) {
	calibration := contextbudget.Calibration{Reported: 100, Estimated: 500}
	if got := calibration.Tokens(1000); got != 1000 {
		t.Fatalf("tokens = %d, want the estimate of 1000 when the provider reported less", got)
	}
	if got := calibration.Grown(1000); got != 1000 {
		t.Fatalf("grown prompt = %d, want the estimate of 1000 when the provider reported less", got)
	}
}
