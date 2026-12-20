package harness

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

type Config struct {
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

type ExternalTool struct {
	Spec   mcp.Tool
	Remote string
	Conn   *mcp.Conn
}

type Harness struct {
	mode         string
	hooks        map[string][][]string
	tools        []ExternalTool
	closeServers []func() error
}

var toolID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func Read(path string) (Config, error) {
	var c Config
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

func (x *Harness) Open(ctx context.Context, cwd string, env []string, c Config) error {
	x.hooks = c.Hooks
	x.mode = c.Sandbox
	names := map[string]bool{}
	for _, s := range c.Servers {
		argv, err := sandbox.CommandArgs(ctx, cwd, append([]string{s.Command}, s.Args...))
		if err != nil {
			return err
		}
		server := acp.McpServer{Name: s.Name, Command: argv[0], Args: argv[1:]}
		serverEnv := []string{}
		for _, key := range s.Env {
			value, ok := os.LookupEnv(key)
			if !ok {
				return fmt.Errorf("MCP server %s requires %s", s.Name, key)
			}
			serverEnv = append(serverEnv, key+"="+value)
		}
		conn, tools, closeServer, err := agent.DialStdioMCP(ctx, server, cwd, serverEnv)
		if err != nil {
			return err
		}
		x.closeServers = append(x.closeServers, closeServer)
		for _, remote := range s.Tools {
			specIndex := slices.IndexFunc(tools, func(t mcp.Tool) bool { return t.Name == remote })
			name := "mcp__" + s.Name + "__" + remote
			if specIndex < 0 || names[name] || len(name) > 64 || !toolID.MatchString(name) {
				return fmt.Errorf("unavailable, invalid or duplicate MCP tool %q", name)
			}
			names[name] = true
			spec := tools[specIndex]
			spec.Name = name
			x.tools = append(x.tools, ExternalTool{spec, remote, conn})
		}
	}
	return x.Hook(ctx, cwd, env, "SessionStart", "", nil, false)
}

func (x *Harness) Close() error {
	var err error
	for _, closeServer := range x.closeServers {
		err = errors.Join(err, closeServer())
	}
	x.closeServers = nil
	return err
}

func (x *Harness) Hook(ctx context.Context, cwd string, env []string, event, name string, args json.RawMessage, failed bool) error {
	commands := x.hooks[event]
	if len(commands) == 0 {
		return nil
	}
	ctx, err := sandbox.WithMode(ctx, cwd, x.mode)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]any{"event": event, "cwd": cwd, "tool": name, "input": args, "failed": failed})
	if err != nil {
		return err
	}
	for _, argv := range commands {
		result, err := process.RunCommandInput(ctx, cwd, argv, env, 10*time.Second, 4096, append(payload, '\n'))
		if err != nil {
			return fmt.Errorf("%s hook: %w", event, err)
		}
		if result.Code != 0 || result.ContextErr != nil {
			return fmt.Errorf("%s hook failed (exit %d)", event, result.Code)
		}
	}
	return nil
}

func (x *Harness) Tools() []ExternalTool {
	return x.tools
}
