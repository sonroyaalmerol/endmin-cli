package conversation

import (
	"fmt"
	"strings"
	"testing"
)

// The carried conversation is read with every turn of the new session, so it
// stays small however long the old one was.
func TestTheCarriedConversationStaysSmall(t *testing.T) {
	var c History
	for i := range 20 {
		c.Asked(fmt.Sprintf("request %d %s", i, strings.Repeat("r", 5000)))
		c.Said(strings.Repeat("a", 9000))
		c.Answered()
	}
	text := c.Render()
	if len(text) > conversationBudget || strings.Contains(text, "request 15 ") || !strings.Contains(text, "request 19 ") {
		t.Fatalf("carried %d bytes, want the latest exchanges within %d", len(text), conversationBudget)
	}
}
