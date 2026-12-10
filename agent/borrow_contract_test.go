package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
)

func TestBorrowedPayloadsAreNotMutated(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) { o.Policy = allowAll() })
	session := newSession(t, rt)
	first := rt.Subscribe()
	second := rt.Subscribe()

	update := []byte(`{"sessionUpdate":"extension_update","payload":{"text":"shared"},"list":[1,2,3]}`)
	envelope := map[string]any{"sessionId": session.ID(), "update": json.RawMessage(update)}
	if err := fake.Notify(acp.MethodSessionUpdate, envelope); err != nil {
		t.Fatal(err)
	}
	eventA := waitEvent(t, first, agent.EventSessionUpdate, 3*time.Second)
	eventB := waitEvent(t, second, agent.EventSessionUpdate, 3*time.Second)
	dataA, ok := eventA.Data.(agent.SessionUpdateData)
	if !ok {
		t.Fatalf("event A data = %T", eventA.Data)
	}
	dataB, ok := eventB.Data.(agent.SessionUpdateData)
	if !ok {
		t.Fatalf("event B data = %T", eventB.Data)
	}
	if !bytes.Equal(dataA.Update, update) {
		t.Fatalf("event A update = %s", dataA.Update)
	}
	if !bytes.Equal(dataB.Update, update) {
		t.Fatalf("event B update = %s", dataB.Update)
	}
	if unsafe.SliceData(dataA.Update) != unsafe.SliceData(dataB.Update) {
		t.Fatal("subscribers did not share the borrowed update buffer")
	}
	snapshot := append([]byte(nil), dataA.Update...)

	if err := os.WriteFile(filepath.Join(session.Cwd(), "notes.txt"), []byte("a\nb\nc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var read acp.ReadTextFileResult
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: "notes.txt"}, &read); err != nil {
		t.Fatal(err)
	}
	if read.Content != "a\nb\nc\n" {
		t.Fatalf("read content = %q", read.Content)
	}
	if err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: "written.txt", Content: "hello"}, nil); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(filepath.Join(session.Cwd(), "written.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(written) != "hello" {
		t.Fatalf("written = %q", written)
	}
	if !bytes.Equal(dataA.Update, snapshot) {
		t.Fatal("handler path mutated the borrowed update seen by subscriber A")
	}
	if !bytes.Equal(dataB.Update, snapshot) {
		t.Fatal("handler path mutated the borrowed update seen by subscriber B")
	}
}
