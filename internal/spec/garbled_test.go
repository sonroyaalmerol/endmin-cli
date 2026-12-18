package spec

import (
	"strings"
	"testing"
)

func TestGarbledFindsMixedAlphabets(t *testing.T) {
	text := "## Changes\n- `core/rpc` is the only external user of `Empty()`; `core/rэspCn` too."
	if len(garbled(text)) == 0 {
		t.Errorf("not found in %q", text)
	}
}

func TestGarbledLeavesHonestHandoffs(t *testing.T) {
	for _, text := range []string{
		strings.Repeat("- **Depends on**: None.\n- **Acceptance criteria:**\n", 6),
		"Took 40 μs; the Russian label is «Экспорт», the English one Export.",
		strings.Repeat("- New exported API: llm.ByteBudget is now exported for toolloop\n", 3),
	} {
		if got := garbled(text); len(got) > 0 {
			t.Errorf("garbled(%q) = %v", text, got)
		}
	}
}
