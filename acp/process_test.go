package acp_test

import (
	"context"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/internal/acptest"
)

type fakeCommand struct {
	once sync.Once
	done chan struct{}
}

func newFakeCommand() *fakeCommand {
	return &fakeCommand{done: make(chan struct{})}
}

func (c *fakeCommand) Wait() error {
	<-c.done
	return nil
}

func (c *fakeCommand) Kill() error {
	c.once.Do(func() { close(c.done) })
	return nil
}

func (c *fakeCommand) Signal(os.Signal) error {
	c.once.Do(func() { close(c.done) })
	return nil
}

func TestSpawnUsesACPArgsAndStarter(t *testing.T) {
	var gotArgs []string
	starter := func(_ context.Context, _ acp.Config, args []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		gotArgs = append([]string(nil), args...)
		clientToAgentR, clientToAgentW := io.Pipe()
		agentToClientR, agentToClientW := io.Pipe()
		acptest.New(acp.NewConn(clientToAgentR, agentToClientW))
		return agentToClientR, clientToAgentW, newFakeCommand(), nil
	}
	process, err := acp.Spawn(context.Background(), acp.Config{
		Starter: starter,
		AddDirs: []string{"/tmp/one", "/tmp/two"},
		Handler: acp.ClientHandlers{},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "acp --add-dir /tmp/one --add-dir /tmp/two"
	if strings.Join(gotArgs, " ") != want {
		t.Fatalf("args = %q, want %q", strings.Join(gotArgs, " "), want)
	}
	info, err := process.Agent.Initialize(context.Background(), acp.InitializeParams{})
	if err != nil {
		t.Fatal(err)
	}
	if info.AgentInfo.Name != "acptest" {
		t.Fatalf("agent info = %+v", info.AgentInfo)
	}
	if err := process.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRingBufferKeepsTail(t *testing.T) {
	ring := acp.NewRingBuffer(8)
	ring.Write([]byte("abcdef"))
	ring.Write([]byte("ghij"))
	if ring.String() != "cdefghij" {
		t.Fatalf("ring = %q", ring.String())
	}
}

func TestConfigFlagsDefaultsToACP(t *testing.T) {
	flags := acp.Config{}.Flags()
	if len(flags) != 1 || flags[0] != "acp" {
		t.Fatalf("flags = %v", flags)
	}
}
