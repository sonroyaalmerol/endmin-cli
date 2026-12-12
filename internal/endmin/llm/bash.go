package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/procexec"
)

const (
	defaultBashTimeout = 2 * time.Minute
	maxBashTimeout     = 10 * time.Minute
)

type bashArgs struct {
	Command   string `json:"command"`
	TimeoutMS int    `json:"timeoutMs,omitempty"`
}

func bashTool(w workspace) Tool {
	return Tool{
		Name:        BashToolName,
		Description: "Run a bash command in the workspace root. The whole process group is killed on timeout or cancellation, and the output is truncated to 64 KiB. The workflow store mount is not visible to bash. Use it for builds, tests, formatters and git; read, search and edit files with read_file, glob_files, grep_search and edit_file, because the shell guard warns about or refuses shell file work.",
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["command"],"properties":{"command":{"type":"string"},"timeoutMs":{"type":"integer","minimum":1}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var parsed bashArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if strings.TrimSpace(parsed.Command) == "" {
				return "", errors.New("the command is empty")
			}
			notices, deny := ShellGuardCheck(w.guard, parsed.Command)
			if deny {
				return "", errors.New(strings.Join(notices, "\n"))
			}
			output, err := w.bash(ctx, parsed)
			if err != nil {
				return "", err
			}
			if len(notices) > 0 {
				return ClipToolText(strings.Join(notices, "\n") + "\n" + output), nil
			}
			return output, nil
		},
	}
}

func (w workspace) bash(ctx context.Context, args bashArgs) (string, error) {
	timeout := defaultBashTimeout
	if args.TimeoutMS > 0 {
		timeout = time.Duration(args.TimeoutMS) * time.Millisecond
	}
	timeout = min(timeout, maxBashTimeout)
	result, err := procexec.Run(ctx, w.root, []string{"bash", "-c", args.Command}, w.env, timeout, maxToolTextBytes)
	if err != nil {
		return "", err
	}
	return bashReport(result), nil
}

func bashReport(result procexec.Result) string {
	parts := make([]string, 0, 4)
	if out := strings.TrimRight(result.Stdout, "\n"); out != "" {
		parts = append(parts, out)
	}
	if errOut := strings.TrimRight(result.Stderr, "\n"); errOut != "" {
		parts = append(parts, "stderr:\n"+errOut)
	}
	if errors.Is(result.ContextErr, context.DeadlineExceeded) {
		parts = append(parts, "command killed: timeout")
	} else if result.ContextErr != nil {
		parts = append(parts, "command killed: "+result.ContextErr.Error())
	}
	if result.Dropped {
		parts = append(parts, "[output truncated at 64 KiB]")
	}
	parts = append(parts, fmt.Sprintf("exit code: %d", result.Code))
	return strings.Join(parts, "\n")
}
