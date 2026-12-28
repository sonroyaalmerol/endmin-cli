// Package waituntil waits for a URL, a port, a command or a pause.
package waituntil

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/probe"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/tooldef"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/localshell"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	WaitUntilToolName = guard.WaitUntil

	defaultWaitTimeout = 300 * time.Second
	maxWaitTimeout     = 15 * time.Minute
	defaultWaitEvery   = 5 * time.Second
	maxWaitEvery       = 300 * time.Second
	defaultWaitAttempt = 10 * time.Second
	commandNotFound    = 127

	waitSchema = `{"type":"object","additionalProperties":false,"properties":{"url":{"type":"string"},"status":{"type":"integer"},"contains":{"type":"string"},"tcp":{"type":"string"},"command":{"type":"string"},"seconds":{"type":"integer","minimum":1,"maximum":900},"every_seconds":{"type":"integer","minimum":1,"maximum":300},"timeout_seconds":{"type":"integer","minimum":1,"maximum":900}}}`
)

var (
	ErrWaitMode     = errors.New("toolloop: give one wait mode: url, tcp, command or seconds")
	ErrWaitNone     = errors.New("toolloop: say what to wait for: url, tcp, command or seconds")
	ErrWaitURLOnly  = errors.New("toolloop: status and contains apply only to url")
	ErrWaitSeconds  = errors.New("toolloop: wait times must be positive")
	ErrWaitCommand  = errors.New("toolloop: the command waits on its own; wait_until runs a read-only check again and again, so the command must return at once")
	ErrWaitReadOnly = errors.New("toolloop: wait_until runs only read-only commands")
	ErrWaitShell    = errors.New("toolloop: wait_until command mode runs only sh commands")
	ErrWaitStopped  = errors.New("toolloop: the wait cannot work, so it was not run again")
	ErrWaitTimeout  = errors.New("toolloop: the wait timed out")
)

var waitText = waitDescription.With(map[string]any{"StatusLow": probe.DefaultStatusLow, "StatusHigh": probe.DefaultStatusLimit - 1})

var waitDescription = prompt.New("toolloop/wait_until", `Wait for readiness without sleep loops: url (HTTP {{.StatusLow}} to {{.StatusHigh}} unless status is set, contains checks the body), tcp (host:port), command (a read-only command that exits {{lit "0"}}), or seconds (a plain pause). Give one mode only. When time runs out, look into what holds it up before waiting again.`, "StatusLow", "StatusHigh")

type waitArgs struct {
	URL            string `json:"url,omitempty"`
	Status         int    `json:"status,omitempty"`
	Contains       string `json:"contains,omitempty"`
	TCP            string `json:"tcp,omitempty"`
	Command        string `json:"command,omitempty"`
	Seconds        int    `json:"seconds,omitempty"`
	EverySeconds   int    `json:"every_seconds,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

type Workspace struct {
	Root     string
	AgentDir string
	Env      []string
	Guard    string
	Approve  guard.Approval
}

func Tool(w Workspace) tooldef.Tool {
	return tooldef.Tool{
		Name:        WaitUntilToolName,
		Description: waitText,
		Parameters:  json.RawMessage(waitSchema),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed waitArgs
			if err := tooldef.DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			parsed.URL = strings.TrimSpace(parsed.URL)
			parsed.TCP = strings.TrimSpace(parsed.TCP)
			parsed.Command = strings.TrimSpace(parsed.Command)
			if err := checkWaitMode(parsed); err != nil {
				return "", err
			}
			if parsed.Seconds > 0 {
				return waitPause(ctx, parsed.Seconds)
			}
			every := waitSeconds(parsed.EverySeconds, defaultWaitEvery, maxWaitEvery)
			limit := waitSeconds(parsed.TimeoutSeconds, defaultWaitTimeout, maxWaitTimeout)
			if parsed.URL != "" {
				return waitHTTP(ctx, parsed, every, limit)
			}
			if parsed.TCP != "" {
				return waitTCP(ctx, parsed.TCP, every, limit)
			}
			return w.waitCommand(ctx, parsed.Command, every, limit)
		},
	}
}

func checkWaitMode(args waitArgs) error {
	if args.Seconds < 0 || args.EverySeconds < 0 || args.TimeoutSeconds < 0 {
		return ErrWaitSeconds
	}
	if args.URL == "" && (args.Status != 0 || args.Contains != "") {
		return ErrWaitURLOnly
	}
	modes := 0
	for _, used := range []bool{args.URL != "", args.TCP != "", args.Command != "", args.Seconds > 0} {
		if used {
			modes++
		}
	}
	switch {
	case modes == 0:
		return ErrWaitNone
	case modes > 1:
		return ErrWaitMode
	}
	return nil
}

func waitSeconds(n int, fallback, high time.Duration) time.Duration {
	if n <= 0 {
		return fallback
	}
	if n >= int(high/time.Second) {
		return high
	}
	return time.Duration(n) * time.Second
}

func waitPause(ctx context.Context, seconds int) (string, error) {
	wait := min(time.Duration(seconds)*time.Second, maxWaitTimeout)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-timer.C:
		return fmt.Sprintf("Waited %s.", wait), nil
	}
}

func waitAttempt(every time.Duration) time.Duration {
	return max(defaultWaitAttempt, every)
}

func waitHTTP(ctx context.Context, args waitArgs, every, limit time.Duration) (string, error) {
	if err := probe.ValidateURL(args.URL); err != nil {
		return "", err
	}
	started := time.Now()
	attempt := waitAttempt(every)
	result, err := probe.Poll(ctx, probe.PollConfig{Interval: every, Timeout: limit}, func(attemptCtx context.Context) (string, bool, bool, error) {
		detail, ok, checkErr := probe.HTTP(attemptCtx, probe.HTTPCheck{URL: args.URL, Status: args.Status, Contains: args.Contains, Timeout: attempt})
		return detail, ok, false, checkErr
	})
	return waitReport(args.URL, started, result, err)
}

func waitTCP(ctx context.Context, addr string, every, limit time.Duration) (string, error) {
	if err := probe.ValidateTCP(addr); err != nil {
		return "", err
	}
	started := time.Now()
	attempt := waitAttempt(every)
	result, err := probe.Poll(ctx, probe.PollConfig{Interval: every, Timeout: limit}, func(attemptCtx context.Context) (string, bool, bool, error) {
		detail, ok, checkErr := probe.TCP(attemptCtx, addr, attempt)
		return detail, ok, false, checkErr
	})
	return waitReport(addr, started, result, err)
}

func waitCommandArgs(resolved localshell.Command) ([]string, error) {
	if resolved.Dialect != shell.Sh {
		return nil, ErrWaitShell
	}
	return resolved.Args, nil
}

func (w Workspace) waitCommand(ctx context.Context, command string, every, limit time.Duration) (string, error) {
	argv, err := waitCommandArgs(localshell.Resolve(command))
	if err != nil {
		return "", err
	}
	if shell.UsesWait(shell.Sh, command) {
		return "", ErrWaitCommand
	}
	if err := shell.ReadOnly(shell.Sh, command); err != nil {
		return "", fmt.Errorf("%w: %w", ErrWaitReadOnly, err)
	}
	if err := guard.Allow(ctx, w.Root, w.AgentDir, shell.Sh, command, w.Approve); err != nil {
		return "", err
	}
	if notices, deny := guard.Check(w.Guard, command); deny {
		return "", errors.New(strings.Join(notices, "\n"))
	}
	started := time.Now()
	result, err := probe.Poll(ctx, probe.PollConfig{Interval: every, Timeout: limit}, func(pollCtx context.Context) (string, bool, bool, error) {
		return waitCommandAttempt(pollCtx, every, func(attemptCtx context.Context) (process.RunResult, error) {
			return process.RunCommand(attemptCtx, w.Root, argv, w.Env, 0, tooldef.MaxCaptureBytes)
		})
	})
	return waitReport(command, started, result, err)
}

func waitCommandAttempt(pollCtx context.Context, every time.Duration, check func(context.Context) (process.RunResult, error)) (string, bool, bool, error) {
	attempt := waitAttempt(every)
	attemptCtx, cancel := context.WithTimeout(pollCtx, attempt)
	defer cancel()
	ran, runErr := check(attemptCtx)
	detail, ok, stop, err := waitCommandOutcome(attemptCtx, ran, runErr)
	if err != nil && pollCtx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		message := fmt.Sprintf("the check did not finish within %s", attempt)
		if detail != "" && detail != err.Error() {
			message += ": " + detail
		}
		return message, false, false, nil
	}
	return detail, ok, stop, err
}

func waitCommandOutcome(attemptCtx context.Context, ran process.RunResult, runErr error) (string, bool, bool, error) {
	if runErr != nil && !ran.Started {
		if attemptCtx.Err() != nil {
			return runErr.Error(), false, false, attemptCtx.Err()
		}
		return runErr.Error(), false, true, nil
	}
	text := strings.TrimSpace(strings.TrimRight(ran.Stdout+"\n"+ran.Stderr, "\n"))
	if ran.ContextErr != nil {
		return cmp.Or(text, ran.ContextErr.Error()), false, false, ran.ContextErr
	}
	if ran.Code == 0 {
		return cmp.Or(text, "exit code: 0"), true, false, nil
	}
	if ran.Code == commandNotFound {
		return cmp.Or(text, fmt.Sprintf("exit code: %d", commandNotFound)), false, true, nil
	}
	return cmp.Or(text, fmt.Sprintf("exit code: %d", ran.Code)), false, false, nil
}

func waitReport(target string, started time.Time, result probe.PollResult, err error) (string, error) {
	if err == nil && result.OK {
		return fmt.Sprintf("It is so after %s and %d attempts: %s", time.Since(started).Round(time.Second), result.Attempts, result.Detail), nil
	}
	if result.Stopped {
		return "", fmt.Errorf("%w: %s", ErrWaitStopped, result.Detail)
	}
	if !errors.Is(err, probe.ErrTimeout) {
		return "", err
	}
	return "", fmt.Errorf("%w: %s is still not ready after %s and %d attempts: %s. Look into what holds it up before waiting again.", ErrWaitTimeout, target, time.Since(started).Round(time.Second), result.Attempts, result.Detail)
}
