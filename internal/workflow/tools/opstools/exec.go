package opstools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/change"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const ExecName = guard.OpsExec

var execDescription = prompt.New("tools/opstools/exec/description", "Run a command on a target and get its exit status and compacted output. "+
	"Write it in the target's dialect: POSIX sh on Unix-like hosts whatever the login shell, PowerShell on Windows; "+
	"the first call on a target reports which. A command that only reads runs at once and returns its output. "+
	"One that changes the system also needs why and check: the user approves it, the harness backs up the files it changes, "+
	"runs it and then check, reports how both went, and offers the rollback when either fails. check is a read-only command that exits {{lit \"0\"}} only if the change worked, "+
	"such as systemctl is-active nginx. With target cloudflare, command, check and rollback are API requests, as that target's introduction says. "+
	"Never change what you have not checked needs it. Wait through {{tool \"ops_wait\"}}. Join independent reads with && or ; to save calls. "+
	"Prefix with sudo when root is needed; the harness handles the password.")

var execSpec = adapter.Register(adapter.ToolSpec{
	Name:          ExecName,
	ExecutionMode: adapter.ExecutionSequential,
	ReadOnly:      spec.BoolPtr(false),
	Label:         "Run a command",
	Description:   execDescription.Text(),
	Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["command"],"properties":{` + targetProperty + `,` +
		`"command":{"type":"string"},` +
		`"why":{"type":"string","description":"A change: why it is made, in a few words"},` +
		`"check":{"type":"string","description":"A change: a read-only command that exits 0 only if it worked"},` +
		`"rollback":{"type":"string","description":"A change: the command that undoes it; omit only when nothing can"},` +
		`"after_failure":{"type":"boolean","description":"A change: true only once you have read that an earlier one failed or was not applied and this one is still right"},` +
		`"timeout_seconds":{"type":"integer","minimum":1,"maximum":600,"description":"Default 60, 600 for a change"},` +
		`"max_lines":{"type":"integer","minimum":10,"maximum":1000,"description":"Output lines kept, default 120; the start and end are kept"}}}`),
})

func (k *kit) exec(changes *change.Applier) toolkit.Tool {
	return toolkit.Tool{
		Spec: execSpec,
		Run: func(ctx context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Target         string `json:"target"`
				Command        string `json:"command"`
				Why            string `json:"why"`
				Check          string `json:"check"`
				Rollback       string `json:"rollback"`
				AfterFailure   bool   `json:"after_failure"`
				TimeoutSeconds int    `json:"timeout_seconds"`
				MaxLines       int    `json:"max_lines"`
			}
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			if toolloop.InScript(ctx) && (args.Why != "" || args.Check != "" || args.Rollback != "" || args.AfterFailure) {
				return toolkit.Fail("Scripts may only read through ops_exec. Send changes directly to ops_exec."), nil
			}
			asked := change.Change{
				Target: args.Target, Why: args.Why, Command: args.Command, Check: args.Check, Rollback: args.Rollback,
				Timeout: seconds(args.TimeoutSeconds, 0), MaxLines: args.MaxLines, AfterFailure: args.AfterFailure,
			}
			intro := ""
			holdBack := func() {
				if changes != nil {
					changes.HoldBack(asked)
				}
			}
			meantAsChange := args.Why != "" || args.Check != ""
			if _, system := k.deps.Systems[strings.TrimSpace(args.Target)]; !system || changes == nil {
				target, profile, introduction, err := k.target(ctx, args.Target)
				if err != nil {
					if meantAsChange {
						holdBack()
					}
					return toolkit.Fail("%v", err), nil
				}
				refusal := checkCommand(profile.Dialect, args.Command)
				if refusal == nil {
					return k.read(ctx, target, introduction, args.Command, seconds(args.TimeoutSeconds, remote.DefaultTimeout), args.MaxLines)
				}
				if errors.Is(refusal, errSleep) || changes == nil {
					if meantAsChange {
						holdBack()
					}
					return toolkit.Fail("%sNot run: %v", introduction, refusal), nil
				}
				if strings.TrimSpace(args.Why) == "" || strings.TrimSpace(args.Check) == "" {
					holdBack()
					return toolkit.Fail("%sNot run: %v\nA change needs why and check.", introduction, refusal), nil
				}
				if err := checkCommand(profile.Dialect, args.Check); err != nil {
					holdBack()
					return toolkit.Fail("%sNot run: a change needs a read-only check: %v", introduction, err), nil
				}
				intro = introduction
			}
			result, err := changes.Apply(ctx, asked, update)
			result.Text = intro + result.Text
			return result, err
		},
	}
}

func (k *kit) read(ctx context.Context, target remote.Target, intro, command string, timeout time.Duration, maxLines int) (adapter.ToolResult, error) {
	result, err := k.deps.Exec.Run(ctx, target, command, timeout)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return adapter.ToolResult{}, err
		}
		return toolkit.Fail("%s%v", intro, err), nil
	}
	text := intro + format(result, maxLines)
	if !result.OK() && badUsage.MatchString(result.Stderr+result.Stdout) {
		text += "\nThe program rejected a flag or argument: read it with ops_manual on this target instead of guessing."
	}
	return adapter.ToolResult{Text: text, IsError: !result.OK()}, nil
}
