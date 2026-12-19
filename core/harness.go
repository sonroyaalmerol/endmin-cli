package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
)

// Harness settings come only from the trusted daemon environment. Never
// discover executable configuration in a checked-out repository.
type harnessConfig struct {
	Sandbox string `json:"sandbox"`
	Servers []struct {
		Name    string   `json:"name"`
		Command string   `json:"command"`
		Args    []string `json:"args"`
		Tools   []string `json:"tools"`
		Env     []string `json:"env"`
	} `json:"mcpServers"`
	Hooks map[string][][]string `json:"hooks"`
}

type externalTool struct {
	spec   mcp.Tool
	remote string
	conn   *mcp.Conn
}

type harness struct {
	mode         string
	hooks        map[string][][]string
	tools        []externalTool
	closeServers []func() error
}

var toolID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func readHarness(path string) (harnessConfig, error) {
	var c harnessConfig
	if path == "" {
		return c, nil
	}
	if !filepath.IsAbs(path) {
		return c, errors.New("ENDMIN_HARNESS must be an absolute file path")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, err
	}
	if dec.Decode(new(any)) != io.EOF || bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return c, errors.New("expected one harness configuration object")
	}
	for event, commands := range c.Hooks {
		switch event {
		case "SessionStart", "SessionEnd", "PreToolUse", "PostToolUse":
		default:
			return c, fmt.Errorf("unknown hook %q", event)
		}
		for _, cmd := range commands {
			if len(cmd) == 0 || !filepath.IsAbs(cmd[0]) {
				return c, fmt.Errorf("%s hook requires an absolute executable", event)
			}
		}
	}
	names := map[string]bool{}
	for _, s := range c.Servers {
		if !toolID.MatchString(s.Name) || names[s.Name] || !filepath.IsAbs(s.Command) || len(s.Tools) == 0 {
			return c, fmt.Errorf("MCP server %q needs a unique name, absolute executable and tool allowlist", s.Name)
		}
		names[s.Name] = true
		for _, key := range s.Env {
			if key == "" || strings.ContainsAny(key, "=\x00") {
				return c, fmt.Errorf("invalid environment variable for %s", s.Name)
			}
		}
	}
	return c, nil
}

func (h *Host) openHarness(ctx context.Context, c harnessConfig) error {
	h.harness.hooks = c.Hooks
	h.harness.mode = c.Sandbox
	names := map[string]bool{}
	for _, s := range c.Servers {
		argv, err := sandbox.CommandArgs(ctx, h.opts.Cwd, append([]string{s.Command}, s.Args...))
		if err != nil {
			return err
		}
		server := acp.McpServer{Name: s.Name, Command: argv[0], Args: argv[1:]}
		env := []string{}
		for _, key := range s.Env {
			value, ok := os.LookupEnv(key)
			if !ok {
				return fmt.Errorf("MCP server %s requires %s", s.Name, key)
			}
			env = append(env, key+"="+value)
		}
		conn, tools, closeServer, err := agent.DialStdioMCP(ctx, server, h.opts.Cwd, env)
		if err != nil {
			return err
		}
		h.harness.closeServers = append(h.harness.closeServers, closeServer)
		for _, remote := range s.Tools {
			specIndex := slices.IndexFunc(tools, func(t mcp.Tool) bool { return t.Name == remote })
			name := "mcp__" + s.Name + "__" + remote
			if specIndex < 0 || names[name] || len(name) > 64 || !toolID.MatchString(name) {
				return fmt.Errorf("unavailable, invalid or duplicate MCP tool %q", name)
			}
			names[name] = true
			spec := tools[specIndex]
			spec.Name = name
			h.harness.tools = append(h.harness.tools, externalTool{spec, remote, conn})
		}
	}
	return h.hook(ctx, "SessionStart", "", nil, false)
}

func (x *harness) close() error {
	var err error
	for _, closeServer := range x.closeServers {
		err = errors.Join(err, closeServer())
	}
	x.closeServers = nil
	return err
}

func (h *Host) hook(ctx context.Context, event, name string, args json.RawMessage, failed bool) error {
	commands := h.harness.hooks[event]
	if len(commands) == 0 {
		return nil
	}
	ctx, err := sandbox.WithMode(ctx, h.opts.Cwd, h.harness.mode)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]any{"event": event, "cwd": h.opts.Cwd, "tool": name, "input": args, "failed": failed})
	if err != nil {
		return err
	}
	for _, argv := range commands {
		result, err := process.RunCommandInput(ctx, h.opts.Cwd, argv, h.opts.Env, 10*time.Second, 4096, append(payload, '\n'))
		if err != nil {
			return fmt.Errorf("%s hook: %w", event, err)
		}
		if result.Code != 0 || result.ContextErr != nil {
			return fmt.Errorf("%s hook failed (exit %d)", event, result.Code)
		}
	}
	return nil
}
