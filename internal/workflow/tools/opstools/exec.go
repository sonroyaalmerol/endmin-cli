package opstools

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/changeplan"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// ExecName is the read-only command tool.
const ExecName = "ops_exec"

func (k *kit) exec() toolkit.Tool {
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name:          ExecName,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         "Run a read-only command",
			Description: "Run a read-only command on a target and get its exit status and compacted output. " +
				"Write it in the target's dialect: POSIX sh on Unix-like hosts whatever the login shell, PowerShell on Windows; " +
				"the first call on a target reports which. A strict check refuses anything that could change the system, " +
				"wait forever or hide what it runs; changes go through " + changeplan.Name + ", waiting through " + WaitName + ". Join independent reads with && or ; to save calls. " +
				"Prefix with sudo when root is needed; the harness handles the password.",
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["command"],"properties":{` + targetProperty + `,` +
				`"command":{"type":"string"},` +
				`"timeout_seconds":{"type":"integer","minimum":1,"maximum":600,"description":"Default 60"},` +
				`"max_lines":{"type":"integer","minimum":10,"maximum":1000,"description":"Output lines kept, default 120; the start and end are kept"}}}`),
		},
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Target         string `json:"target"`
				Command        string `json:"command"`
				TimeoutSeconds int    `json:"timeout_seconds"`
				MaxLines       int    `json:"max_lines"`
			}
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			return k.runChecked(ctx, args.Target, args.Command, seconds(args.TimeoutSeconds, remote.DefaultTimeout), args.MaxLines)
		},
	}
}

// runChecked runs a read-only command and formats it, or explains why not.
func (k *kit) runChecked(ctx context.Context, targetName, command string, timeout time.Duration, maxLines int) (adapter.ToolResult, error) {
	target, profile, intro, err := k.target(ctx, targetName)
	if err != nil {
		return toolkit.Fail("%v", err), nil
	}
	if err := checkCommand(profile.Dialect, command); err != nil {
		return toolkit.Fail("%sNot run: %v", intro, err), nil
	}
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
