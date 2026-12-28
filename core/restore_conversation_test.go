package core

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/stream"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestRestoreKeepsRecentConversationBeyondReplayWindow(t *testing.T) {
	dir := t.TempDir()
	var file bytes.Buffer
	add := func(event Event) {
		b, err := cbor.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		file.Write(b)
	}
	add(Event{Type: string(agent.EventMessageChunk), Data: agent.TextChunk{Content: acp.TextBlock("first answer")}})
	add(Event{Type: string(EventUserMessage), Data: UserMessageData{Text: "follow up"}})
	add(Event{Type: string(EventUserMessage), Data: UserMessageData{Text: "/afk"}})
	add(Event{Type: string(agent.EventThoughtChunk), Data: agent.TextChunk{Content: acp.TextBlock("private")}})
	add(Event{Type: string(agent.EventMessageChunk), Data: agent.TextChunk{Content: acp.TextBlock("second answer")}})
	for range 2100 {
		add(Event{Type: string(agent.EventToolCall), Data: "tool data"})
	}
	streams, err := stream.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := streams.Update(func(w stream.Writer) error {
		_, err := w.Append(stream.ID{Family: "runs", Key: "r"}, file.Bytes(), time.Time{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := streams.Close(); err != nil {
		t.Fatal(err)
	}
	_, said, err := runs.ReadConversation(dir, "r", "first question")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, item := range said {
		got = append(got, string(item.Kind)+": "+item.Text)
	}
	want := []string{"asked: first question", "answered: first answer", "asked: follow up", "answered: second answer"}
	if !slices.Equal(got, want) {
		t.Fatalf("a run kept before the transcript makes one of its messages: %q", got)
	}
}

// A conversation restored without its agent session goes on in a new one
// that starts from the transcript.
func TestARestoredConversationStartsFromItsTranscript(t *testing.T) {
	f := resumeFixture(t, nil, func(fake *testkit.ACPHost) { fake.DisableResume() }, func(opts *Options) {
		atHome(opts)
		opts.Resume = &HostResume{SessionID: resumeSession, transcript: []transcript.Item{{Kind: transcript.Asked, Text: "earlier task"}}}
	})
	if prompt := lastSystemPrompt(f); !strings.Contains(prompt, "User: earlier task") {
		t.Fatalf("the new session does not know the conversation:\n%s", prompt)
	}
}
