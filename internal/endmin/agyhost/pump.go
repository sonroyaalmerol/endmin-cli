package agyhost

import (
	"context"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

const (
	MaxDrainSteps = 16

	DrainOverflowFmt = "the stage message queue did not settle within %d steps"
	DrainCommandFmt  = "command /%s failed: %v"
	DrainStoppedFmt  = "workflow stage flow stopped (%s); %d remaining messages were dropped."
)

type Commander interface {
	OnAgentSettled(ctx context.Context, ev engine.SettledEvent)
	OnSessionStart(ctx context.Context)
	RunCommand(ctx context.Context, name, args string) error
}

var commandNames = map[string]bool{
	engine.CmdWorkflow:              true,
	engine.CmdWorkflowBegin:         true,
	engine.CmdWorkflowNext:          true,
	engine.CmdWorkflowPause:         true,
	engine.CmdWorkflowContinue:      true,
	engine.CmdWorkflowOverride:      true,
	engine.CmdModelReplacementClear: true,
	engine.CmdWorkflowWorkers:       true,
}

func parseCommand(text string) (string, string, bool) {
	if !strings.HasPrefix(text, "/") {
		return "", "", false
	}
	name, args, _ := strings.Cut(strings.TrimPrefix(text, "/"), " ")
	if !commandNames[name] {
		return "", "", false
	}
	return name, args, true
}

func (h *Host) Pending() int {
	return h.sess.pending()
}

func (h *Host) Drain(ctx context.Context, eng Commander) ([]string, []Notice) {
	eng.OnAgentSettled(ctx, engine.SettledEvent{})
	var instructions []string
	stopped := ""
	for range MaxDrainSteps {
		if ctx.Err() != nil {
			stopped = ctx.Err().Error()
			break
		}
		msg, ok := h.sess.take()
		if !ok {
			return instructions, h.TakeNotices()
		}
		if name, args, isCommand := parseCommand(msg.Text); isCommand {
			before := h.sess.SessionID()
			if err := eng.RunCommand(ctx, name, args); err != nil {
				stopped = fmt.Sprintf(DrainCommandFmt, name, err)
				break
			}
			if h.sess.SessionID() != before {
				eng.OnSessionStart(ctx)
			}
			continue
		}
		instructions = append(instructions, msg.Text)
	}
	if left := h.sess.pending(); left > 0 {
		if stopped == "" {
			stopped = fmt.Sprintf(DrainOverflowFmt, MaxDrainSteps)
		}
		h.Notify(ports.LevelWarning, fmt.Sprintf(DrainStoppedFmt, stopped, left))
		h.sess.clear()
	}
	return instructions, h.TakeNotices()
}
