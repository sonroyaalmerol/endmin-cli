package worker

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
)

const (
	CodeSymbolsTool    = "code_symbols"
	CodeDefinitionTool = "code_definition"
	CodeCallersTool    = "code_callers"
	CodeCalleesTool    = "code_callees"
	CodeImpactTool     = "code_impact"
)

func codeTools(cwd string) []llm.Tool {
	return []llm.Tool{
		{
			ToolSpec: llm.ToolSpec{
				Name:        CodeSymbolsTool,
				Description: CodeSymbolsDesc,
				Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":100}}}`),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var parsed struct {
					Query string `json:"query"`
					Limit int    `json:"limit"`
				}
				if err := json.Unmarshal(args, &parsed); err != nil {
					return "", err
				}
				if strings.TrimSpace(parsed.Query) == "" {
					return "", errors.New(ErrCodeSymbolsQuery)
				}
				graph, err := codegraph.Build(ctx, cwd, codegraph.Options{})
				if err != nil {
					return "", err
				}
				return codegraph.FormatDecls(graph.Symbols(parsed.Query, parsed.Limit)), nil
			},
		},
		{
			ToolSpec: llm.ToolSpec{
				Name:        CodeDefinitionTool,
				Description: CodeDefinitionDesc,
				Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["symbol"],"properties":{"symbol":{"type":"string"}}}`),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var parsed struct {
					Symbol string `json:"symbol"`
				}
				if err := json.Unmarshal(args, &parsed); err != nil {
					return "", err
				}
				if strings.TrimSpace(parsed.Symbol) == "" {
					return "", errors.New(ErrCodeSymbolsQuery)
				}
				graph, err := codegraph.Build(ctx, cwd, codegraph.Options{})
				if err != nil {
					return "", err
				}
				decl, err := graph.Definition(parsed.Symbol)
				if err != nil {
					return "", err
				}
				return codegraph.FormatDecl(decl), nil
			},
		},
		{
			ToolSpec: llm.ToolSpec{
				Name:        CodeCallersTool,
				Description: CodeCallersDesc,
				Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["symbol"],"properties":{"symbol":{"type":"string"},"depth":{"type":"integer","minimum":1,"maximum":5}}}`),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				return codeWalk(ctx, cwd, args, true)
			},
		},
		{
			ToolSpec: llm.ToolSpec{
				Name:        CodeCalleesTool,
				Description: CodeCalleesDesc,
				Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["symbol"],"properties":{"symbol":{"type":"string"},"depth":{"type":"integer","minimum":1,"maximum":5}}}`),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				return codeWalk(ctx, cwd, args, false)
			},
		},
		{
			ToolSpec: llm.ToolSpec{
				Name:        CodeImpactTool,
				Description: CodeImpactDesc,
				Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"files":{"type":"array","items":{"type":"string"}},"symbols":{"type":"array","items":{"type":"string"}}}}`),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var parsed struct {
					Files   []string `json:"files"`
					Symbols []string `json:"symbols"`
				}
				if err := json.Unmarshal(args, &parsed); err != nil {
					return "", err
				}
				if len(parsed.Files) == 0 && len(parsed.Symbols) == 0 {
					return "", errors.New(ErrCodeImpactTarget)
				}
				graph, err := codegraph.Build(ctx, cwd, codegraph.Options{})
				if err != nil {
					return "", err
				}
				return codegraph.FormatImpact(graph.Impact(parsed.Files, parsed.Symbols)), nil
			},
		},
	}
}

func codeWalk(ctx context.Context, cwd string, args json.RawMessage, callers bool) (string, error) {
	var parsed struct {
		Symbol string `json:"symbol"`
		Depth  int    `json:"depth"`
	}
	if err := json.Unmarshal(args, &parsed); err != nil {
		return "", err
	}
	if strings.TrimSpace(parsed.Symbol) == "" {
		return "", errors.New(ErrCodeSymbolsQuery)
	}
	depth := parsed.Depth
	if depth <= 0 {
		depth = 1
	}
	if depth > codegraph.MaxDepth {
		depth = codegraph.MaxDepth
	}
	graph, err := codegraph.Build(ctx, cwd, codegraph.Options{})
	if err != nil {
		return "", err
	}
	var decls []codegraph.Decl
	if callers {
		decls, err = graph.Callers(parsed.Symbol, depth)
	} else {
		decls, err = graph.Callees(parsed.Symbol, depth)
	}
	if err != nil {
		return "", err
	}
	label := "callers"
	if !callers {
		label = "callees"
	}
	if len(decls) == 0 {
		return "No " + label + " at depth " + strconv.Itoa(depth) + ".", nil
	}
	return codegraph.FormatDecls(decls), nil
}
