package inspect

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph/lsp"
	codegraphtools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
)

func NewSemantic(env []string, watch func(context.Context, string, json.RawMessage) func(), ask guard.Asker) codegraphtools.Semantic {
	semantic := codegraphtools.NewSemantic(lsp.Config{})
	semantic.Env, semantic.Watch = env, watch
	if ask != nil {
		semantic.Approve = guard.Ask(ask)
	}
	return semantic
}

func SemanticTool(ctx context.Context, semantic codegraphtools.Semantic, tool, cwd string, addDirs []string, opts codegraph.Options, raw json.RawMessage) (adapter.ToolResult, error) {
	semantic.AddDirs = addDirs
	text, err := semantic.Run(ctx, tool, cwd, opts, raw)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	return adapter.ToolResult{Text: text}, nil
}

func LoopTools(semantic codegraphtools.Semantic, cwd string, addDirs []string) []toolloop.Tool {
	semantic.AddDirs, semantic.Writes = addDirs, true
	return semantic.LoopTools(cwd)
}

func CodeTool(ctx context.Context, tool, cwd string, opts codegraph.Options, raw json.RawMessage) (adapter.ToolResult, error) {
	text, err := codegraphtools.Run(ctx, tool, cwd, opts, raw)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	return adapter.ToolResult{Text: text}, nil
}

func RunCwd(store workflow.Store, id string) (string, error) {
	data, err := store.ReadFile(filepath.Join(store.RunDir(id), "cwd.txt"))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func CodeCwd(store workflow.Store, run string, live bool) (string, error) {
	if !live {
		return "", errors.New(codegraphtools.ErrCodeNoStage)
	}
	cwd, err := RunCwd(store, run)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(cwd) == "" {
		return "", errors.New(codegraphtools.ErrCodeNoStage)
	}
	return cwd, nil
}
