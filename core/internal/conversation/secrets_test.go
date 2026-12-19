package conversation

import (
	"slices"
	"testing"
)

func TestSecretAsksFindsWhatARequestNames(t *testing.T) {
	text := "To deploy, please provide:\n\n1. **Stalwart JMAP credentials** (FDB_STALWART_KEY)\n2. SimpleLogin API key for sonroy\n\nThe token metrics page shows usage."
	got := SecretAsks(text)
	if !slices.Equal(got, []string{"**Stalwart JMAP credentials** (FDB_STALWART_KEY)", "SimpleLogin API key for sonroy"}) {
		t.Fatalf("found %q", got)
	}
	if found := SecretAsks("I checked bituon's disk. The password file is root's only."); len(found) != 0 {
		t.Fatalf("a message that asks for nothing was flagged: %q", found)
	}
}
