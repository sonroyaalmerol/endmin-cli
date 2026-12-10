package agyhost_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/agyhost"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

func TestDrainIsBounded(t *testing.T) {
	f := newFixture(t)
	host, _ := f.start()
	ex := &fakeExecutor{desc: engine.Describe(modelconfig.Config{})}
	for i := range agyhost.MaxDrainSteps + 4 {
		host.SendUserMessage(fmt.Sprintf("Instruction %d", i), ports.SendOpts{})
	}
	instructions, notices := host.Drain(f.ctx, ex)
	if len(instructions) != agyhost.MaxDrainSteps || instructions[0] != "Instruction 0" || instructions[agyhost.MaxDrainSteps-1] != "Instruction 15" {
		t.Fatalf("instructions = %q", instructions)
	}
	want := fmt.Sprintf(agyhost.DrainStoppedFmt, fmt.Sprintf(agyhost.DrainOverflowFmt, agyhost.MaxDrainSteps), 4)
	if len(notices) != 1 || notices[0] != (agyhost.Notice{Level: ports.LevelWarning, Message: want}) {
		t.Fatalf("notices = %+v", notices)
	}
	if host.Pending() != 0 || len(host.TakeNotices()) != 0 {
		t.Fatalf("an overflow must drop the queue and consume the notices")
	}

	host.SendUserMessage("/workflow-pause", ports.SendOpts{})
	host.SendUserMessage("Dropped", ports.SendOpts{})
	ex.fail = errors.New("nope")
	instructions, notices = host.Drain(f.ctx, ex)
	want = fmt.Sprintf(agyhost.DrainStoppedFmt, "command /workflow-pause failed: nope", 1)
	if len(instructions) != 0 || len(notices) != 1 || notices[0].Message != want || host.Pending() != 0 {
		t.Fatalf("a failed command must stop the drain: %q %+v", instructions, notices)
	}
	if !slices.Equal(ex.commands, []string{"workflow-pause"}) || ex.starts != 0 {
		t.Fatalf("commands = %q starts = %d", ex.commands, ex.starts)
	}

	host.SendUserMessage("/workflow", ports.SendOpts{ExpandTemplates: true})
	host.SendUserMessage("Kept", ports.SendOpts{})
	ex.fail = nil
	ex.onCommand = func() {
		_, err := host.NewSession(f.ctx, ports.NewSessionSpec{Entries: []ports.Entry{}})
		must(t, err)
	}
	instructions, notices = host.Drain(f.ctx, ex)
	if len(instructions) != 1 || instructions[0] != "Kept" || len(notices) != 0 || ex.starts != 1 {
		t.Fatalf("a rotated session must start like a new one: %q %+v starts = %d", instructions, notices, ex.starts)
	}
	if host.SessionID() == "" || len(host.SessionID()) != 16 {
		t.Fatalf("session id = %q", host.SessionID())
	}

	ex.onCommand = nil
	host.SendUserMessage("/workflow-pause", ports.SendOpts{})
	host.SendUserMessage("Later", ports.SendOpts{})
	host.SendUserMessage("/workflow", ports.SendOpts{})
	host.SendUserMessage("Last", ports.SendOpts{})
	instructions, notices = host.Drain(f.ctx, ex)
	if len(instructions) != 2 || instructions[0] != "Later" || instructions[1] != "Last" || ex.starts != 1 || len(notices) != 0 {
		t.Fatalf("commands and instructions must interleave in order: %q %+v starts = %d", instructions, notices, ex.starts)
	}
	if !slices.Equal(ex.commands, []string{"workflow-pause", "workflow", "workflow-pause", "workflow"}) {
		t.Fatalf("commands = %q", ex.commands)
	}
}

func TestDrainHonoursCancelledContext(t *testing.T) {
	f := newFixture(t)
	host, _ := f.start()
	ex := &fakeExecutor{desc: engine.Describe(modelconfig.Config{})}
	host.SendUserMessage("First", ports.SendOpts{})
	host.SendUserMessage("Second", ports.SendOpts{})
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	instructions, notices := host.Drain(ctx, ex)
	if len(instructions) != 0 || len(notices) != 1 {
		t.Fatalf("a cancelled drain must return no instructions: %q %+v", instructions, notices)
	}
	want := fmt.Sprintf(agyhost.DrainStoppedFmt, context.Canceled.Error(), 2)
	if notices[0].Level != ports.LevelWarning || notices[0].Message != want || host.Pending() != 0 {
		t.Fatalf("notices = %+v, want %q", notices, want)
	}
}
