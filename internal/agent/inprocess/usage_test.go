package inprocess

import (
	"encoding/json"
	"testing"
)

func TestParseUsageCarriesReasoningTokens(t *testing.T) {
	usage, ok := parseUsage(json.RawMessage(`{"prompt_tokens":11,"completion_tokens":20,"completion_tokens_details":{"reasoning_tokens":7}}`), nil, nil)
	if !ok {
		t.Fatal("parseUsage rejected a valid usage payload")
	}
	if usage.Meta == nil || usage.Meta.ReasoningTokens != 7 {
		t.Fatalf("meta = %+v, want ReasoningTokens 7", usage.Meta)
	}
}
