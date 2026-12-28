package coding

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph/lsp"
	codegraphtools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
)

const (
	ToolGetSymbols     = codegraphtools.GetSymbolsTool
	ToolCodeSymbols    = codegraphtools.CodeSymbolsTool
	ToolCodeDefinition = codegraphtools.CodeDefinitionTool
	ToolCodeCallers    = codegraphtools.CodeCallersTool
	ToolCodeCallees    = codegraphtools.CodeCalleesTool
	ToolCodeImpact     = codegraphtools.CodeImpactTool
	ToolCodeDependency = codegraphtools.CodeDependencyTool

	ToolCodeReferences      = codegraphtools.CodeReferencesTool
	ToolCodeImplementations = codegraphtools.CodeImplementationsTool
	ToolCodeDiagnostics     = codegraphtools.CodeDiagnosticsTool
	ToolCodeRename          = codegraphtools.CodeRenameTool

	ToolGetSymbolsLabel     = codegraphtools.GetSymbolsLabel
	ToolCodeSymbolsLabel    = codegraphtools.CodeSymbolsLabel
	ToolCodeDefinitionLabel = codegraphtools.CodeDefinitionLabel
	ToolCodeCallersLabel    = codegraphtools.CodeCallersLabel
	ToolCodeCalleesLabel    = codegraphtools.CodeCalleesLabel
	ToolCodeImpactLabel     = codegraphtools.CodeImpactLabel

	ErrCodeNoStage = codegraphtools.ErrCodeNoStage
	ErrCodeQuery   = codegraphtools.ErrCodeQuery
	ErrCodeSymbol  = codegraphtools.ErrCodeSymbol
	ErrCodeImpact  = codegraphtools.ErrCodeImpact
	ErrCodeDiff    = codegraphtools.ErrCodeDiff
	ErrCodeMissing = codegraphtools.ErrCodeMissing
)

var codeTools = append(codegraphtools.Names(), codegraphtools.SemanticNames()...)

func newSemantic(env []string, watch func(context.Context, string, json.RawMessage) func(), ask guard.Asker) codegraphtools.Semantic {
	semantic := codegraphtools.NewSemantic(lsp.Config{})
	semantic.Env, semantic.Watch = env, watch
	if ask != nil {
		semantic.Approve = guard.Ask(ask)
	}
	return semantic
}

func (e *Engine) semanticTool(ctx context.Context, tool string, raw json.RawMessage) (adapter.ToolResult, error) {
	cwd, err := e.codeCwd()
	if err != nil {
		return adapter.ToolResult{}, err
	}
	semantic := e.semantic
	semantic.AddDirs = e.host.AddDirs()
	text, err := semantic.Run(ctx, tool, cwd, e.codeGraphOptions(), raw)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	return adapter.ToolResult{Text: text}, nil
}

func (w *ImplementWorker) semanticTools(cwd string, addDirs []string) []toolloop.Tool {
	semantic := w.semantic
	semantic.AddDirs, semantic.Writes = addDirs, true
	return semantic.LoopTools(cwd)
}

func (e *Engine) codeGraphOptions() codegraph.Options {
	return codegraph.Options{Precise: e.cfg.ModelConfig().EvidenceConfig().Precise, Env: e.cfg.Env}
}

func (e *Engine) codeCwd() (string, error) {
	marker, ok := e.liveMarker()
	if !ok {
		return "", errors.New(codegraphtools.ErrCodeNoStage)
	}
	cwd, err := e.runCwd(marker.ID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(cwd) == "" {
		return "", errors.New(codegraphtools.ErrCodeNoStage)
	}
	return cwd, nil
}

func (e *Engine) codeTool(ctx context.Context, tool string, raw json.RawMessage) (adapter.ToolResult, error) {
	cwd, err := e.codeCwd()
	if err != nil {
		return adapter.ToolResult{}, err
	}
	text, err := codegraphtools.Run(ctx, tool, cwd, e.codeGraphOptions(), raw)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	return adapter.ToolResult{Text: text}, nil
}

func (e *Engine) pendingDiff(ctx context.Context, cwd string) (string, error) {
	return codegraphtools.PendingDiff(ctx, cwd)
}

func GetSymbols(ctx context.Context, cwd string, opts codegraph.Options, args json.RawMessage) (string, error) {
	return codegraphtools.GetSymbols(ctx, cwd, opts, args)
}

func (e *Engine) runCwd(id string) (string, error) {
	data, err := e.store.ReadFile(filepath.Join(e.store.RunDir(id), "cwd.txt"))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}
