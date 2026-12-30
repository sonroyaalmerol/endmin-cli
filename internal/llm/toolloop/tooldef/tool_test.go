package tooldef

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestCappedNoteOnlyFollowsATimeoutShorterThanAsked(t *testing.T) {
	const limit = 10 * time.Minute
	asked := int((70 * time.Minute).Milliseconds())
	if got := CappedNote(asked, limit, context.DeadlineExceeded); !strings.Contains(got, limit.String()) {
		t.Errorf("note = %q, want it to name the limit of %s", got, limit)
	}
	for name, got := range map[string]string{
		"finished in time":  CappedNote(asked, limit, nil),
		"cancelled":         CappedNote(asked, limit, context.Canceled),
		"had all it asked":  CappedNote(int(limit.Milliseconds()), limit, context.DeadlineExceeded),
		"asked for nothing": CappedNote(0, limit, context.DeadlineExceeded),
	} {
		if got != "" {
			t.Errorf("a command that %s got the note %q, want none", name, got)
		}
	}
}
