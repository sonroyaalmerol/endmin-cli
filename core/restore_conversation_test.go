package core

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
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
	if err := os.WriteFile(filepath.Join(dir, "events.cbor"), file.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	_, recent, err := readForRestore(dir, "first question")
	if err != nil {
		t.Fatal(err)
	}
	if recent != "User: first question\nAssistant: first answer\nUser: follow up\nAssistant: second answer\n" {
		t.Fatalf("recent=%q", recent)
	}
}

func TestRestoreOnlySuppliesEarlierTextToReplacementSession(t *testing.T) {
	for _, supportsResume := range []bool{true, false} {
		f := resumeFixture(t, nil, func(fake *testkit.ACPHost) {
			if supportsResume {
				knownResumeHost(fake)
			} else {
				fake.DisableResume()
			}
		}, func(opts *Options) {
			opts.Resume = &HostResume{SessionID: resumeSession, recent: "User: earlier task\n"}
		})
		if got := f.host.takeNotes(); strings.Contains(got, "earlier task") == supportsResume {
			t.Fatalf("supports resume=%v notes=%q", supportsResume, got)
		}
		if got := f.host.takeNotes(); strings.Contains(got, "earlier task") {
			t.Fatal("restored twice")
		}
	}
}
