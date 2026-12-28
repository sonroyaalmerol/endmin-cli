package inprocess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/contextbudget"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
)

func splitModel(value string) (string, string, bool) {
	provider, id, ok := strings.Cut(strings.TrimSpace(value), "/")
	if !ok || provider == "" || id == "" {
		return "", "", false
	}
	return provider, id, true
}

// promptImages are the images of a prompt, made ready for the model.
func promptImages(blocks []acp.ContentBlock) []llm.Image {
	var out []llm.Image
	for _, block := range blocks {
		if block.Type != "image" {
			continue
		}
		if img, err := llm.DecodeImage(block.MimeType, block.Data); err == nil {
			out = append(out, img)
		}
	}
	return out
}

func promptText(blocks []acp.ContentBlock) string {
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		switch {
		case block.Type == "text":
			parts = append(parts, block.Text)
		case block.Resource != nil && block.Resource.Text != "":
			parts = append(parts, block.Resource.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func bridgeInput(server, tool string, args json.RawMessage) json.RawMessage {
	data, err := json.Marshal(map[string]any{
		"server":    server,
		"tool":      tool,
		"arguments": args,
	})
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return data
}

func validEffort(value string) bool {
	return value == effortLow || value == effortMedium || value == effortHigh
}

func contextSize(window func(model string) int, model string) int64 {
	if window == nil {
		return contextbudget.DefaultWindow
	}
	return contextbudget.WindowOrDefault(window(model))
}

// parseUsage normalizes a provider usage payload into an ACP usage update. Used
// is the prompt size the provider billed, which is what the client's context
// gauge shows. A payload that reports the completion but omits the prompt count
// falls back to the history estimate so the gauge still moves.
func parseUsage(raw json.RawMessage, messages []llm.Message, tools []llm.ToolSpec) (acp.UsageUpdate, bool) {
	usage, ok := llm.ParseUsage(raw)
	if !ok {
		return acp.UsageUpdate{}, false
	}
	prompt := usage.PromptTokens
	if prompt == 0 {
		prompt = contextbudget.PromptTokens(messages, tools)
	}
	return acp.UsageUpdate{
		Used: prompt,
		Meta: &acp.UsageMeta{
			PromptTokens:     prompt,
			CompletionTokens: usage.CompletionTokens,
			ReasoningTokens:  usage.ReasoningTokens,
			CacheReadTokens:  usage.CacheReadTokens,
			CacheWriteTokens: usage.CacheWriteTokens,
		},
	}, true
}

func isNullJSON(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed == "" || trimmed == "null"
}

func invalidParams(err error) *acp.RPCError {
	return &acp.RPCError{Code: acp.CodeInvalidParams, Message: err.Error()}
}

func notFound(id string) *acp.RPCError {
	return &acp.RPCError{Code: acp.CodeNotFound, Message: fmt.Sprintf("%s: %s", ErrSessionNotFound.Error(), id)}
}

func execDial(_ context.Context, server acp.McpServer, cwd string, baseEnv []string) (io.ReadCloser, io.WriteCloser, func() error, error) {
	cmd := exec.Command(server.Command, server.Args...)
	cmd.Dir = cwd
	cmd.Env = dialEnv(baseEnv, server.Env)
	cmd.Stderr = io.Discard
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, nil, errors.Join(err, stdin.Close())
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, nil, errors.Join(err, stdin.Close(), stdout.Close())
	}
	closer := func() error {
		killErr := cmd.Process.Kill()
		waitErr := cmd.Wait()
		if exitErr, ok := errors.AsType[*exec.ExitError](waitErr); ok && exitErr != nil {
			waitErr = nil
		}
		return errors.Join(
			basepkg.IgnoreClosed(killErr),
			waitErr,
			basepkg.IgnoreClosed(stdin.Close()),
			basepkg.IgnoreClosed(stdout.Close()),
		)
	}
	return stdout, stdin, closer, nil
}

func dialEnv(baseEnv []string, serverEnv []acp.EnvVar) []string {
	base := baseEnv
	if base == nil {
		base = os.Environ()
	}
	return append(slices.Clone(base), envPairs(serverEnv)...)
}

func envPairs(env []acp.EnvVar) []string {
	out := make([]string, 0, len(env))
	for _, item := range env {
		out = append(out, item.Name+"="+item.Value)
	}
	return out
}

// DialStdioMCP connects the host's configured tools using the same handshake,
// deadlines and shutdown path as API sessions.
func DialStdioMCP(ctx context.Context, server acp.McpServer, cwd string, env []string) (*mcp.Conn, []mcp.Tool, func() error, error) {
	a := agent{baseEnv: env}
	s, err := a.dial(ctx, server, cwd, []string{cwd})
	if err != nil {
		return nil, nil, nil, err
	}
	return s.conn, s.tools, s.close, nil
}
