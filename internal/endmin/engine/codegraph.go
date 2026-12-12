package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

const (
	ToolGetSymbols     = "get_symbols"
	ToolCodeSymbols    = "code_symbols"
	ToolCodeDefinition = "code_definition"
	ToolCodeCallers    = "code_callers"
	ToolCodeCallees    = "code_callees"
	ToolCodeImpact     = "code_impact"

	ToolGetSymbolsLabel     = "Outline file symbols"
	ToolGetSymbolsDesc      = worker.GetSymbolsDesc
	ToolCodeSymbolsLabel    = "Search code graph symbols"
	ToolCodeSymbolsDesc     = "Search the static code graph for declarations whose name or id starts with, or contains, the query. Returns file, line span, kind and symbol id."
	ToolCodeDefinitionLabel = "Locate a code definition"
	ToolCodeDefinitionDesc  = "Resolve a symbol to its declaration with file and line span from the static code graph. Accepts a bare name, a package-qualified name or a full declaration id."
	ToolCodeCallersLabel    = "Find code callers"
	ToolCodeCallersDesc     = "List the transitive callers of a symbol from the static code graph, up to depth 5. Every edge is labelled exact or heuristic."
	ToolCodeCalleesLabel    = "Find code callees"
	ToolCodeCalleesDesc     = "List the transitive callees of a symbol from the static code graph, up to depth 5. Every edge is labelled exact or heuristic."
	ToolCodeImpactLabel     = "Estimate change impact"
	ToolCodeImpactDesc      = "Estimate the declarations, packages and tests affected by files, symbols or the pending diff (git diff HEAD). Uses reverse call edges and labels the graph precision."

	ErrCodeNoStage  = "The code graph tools need an active workflow run for their working directory."
	ErrCodeQuery    = "A code graph search needs a nonempty query."
	ErrCodeSymbol   = "A code graph lookup needs a nonempty symbol."
	ErrCodeImpact   = "code_impact needs files, symbols or diff=true."
	ErrCodeDiff     = "Could not read the pending diff from the run working directory."
	ErrCodeMissing  = "No declaration matches that symbol."
	codeMaxDepth    = codegraph.MaxDepth
	codeMaxLimit    = 100
	codeDefaultHits = 20
	codeDiffTimeout = 10 * time.Second
	codeDiffBuffer  = 2 << 20
)

var codeTools = []string{ToolGetSymbols, ToolCodeSymbols, ToolCodeDefinition, ToolCodeCallers, ToolCodeCallees, ToolCodeImpact}

type codeSymbolsParams struct {
	Query string `json:"query"`
	Limit int    `json:"limit,omitempty"`
}

type codeSymbolParams struct {
	Symbol string `json:"symbol"`
}

type codeGraphParams struct {
	Symbol string `json:"symbol"`
	Depth  int    `json:"depth,omitempty"`
}

type codeImpactParams struct {
	Files   []string `json:"files,omitempty"`
	Symbols []string `json:"symbols,omitempty"`
	Diff    bool     `json:"diff,omitempty"`
}

func (e *Engine) codeGraphOptions() codegraph.Options {
	return codegraph.Options{Precise: e.cfg.Models.EvidenceConfig().Precise, Env: e.cfg.Env}
}

func (e *Engine) codeGraph(ctx context.Context) (*codegraph.Graph, error) {
	marker, ok := e.liveMarker()
	if !ok {
		return nil, errors.New(ErrCodeNoStage)
	}
	cwd, err := e.runCwd(marker.ID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cwd) == "" {
		return nil, errors.New(ErrCodeNoStage)
	}
	return codegraph.Build(ctx, cwd, e.codeGraphOptions())
}

func (e *Engine) getSymbols(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	marker, ok := e.liveMarker()
	if !ok {
		return ToolResult{}, errors.New(ErrCodeNoStage)
	}
	cwd, err := e.runCwd(marker.ID)
	if err != nil {
		return ToolResult{}, err
	}
	if strings.TrimSpace(cwd) == "" {
		return ToolResult{}, errors.New(ErrCodeNoStage)
	}
	text, err := worker.GetSymbols(ctx, cwd, e.codeGraphOptions(), raw)
	if err != nil {
		return ToolResult{}, err
	}
	return ToolResult{Text: llm.ClipToolText(text)}, nil
}

func (e *Engine) codeSymbols(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var params codeSymbolsParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return ToolResult{}, err
	}
	query := strings.TrimSpace(params.Query)
	if query == "" {
		return ToolResult{}, errors.New(ErrCodeQuery)
	}
	limit := params.Limit
	if limit <= 0 {
		limit = codeDefaultHits
	}
	graph, err := e.codeGraph(ctx)
	if err != nil {
		return ToolResult{}, err
	}
	decls := graph.Symbols(query, limit)
	text := codegraph.FormatDecls(decls)
	if len(decls) == 0 {
		return ToolResult{Text: ErrCodeMissing + "\n\n" + codegraph.FormatSummary(graph)}, nil
	}
	return ToolResult{Text: llm.ClipToolText(text + "\n\n" + codegraph.FormatSummary(graph))}, nil
}

func (e *Engine) codeDefinition(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var params codeSymbolParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return ToolResult{}, err
	}
	symbol := strings.TrimSpace(params.Symbol)
	if symbol == "" {
		return ToolResult{}, errors.New(ErrCodeSymbol)
	}
	graph, err := e.codeGraph(ctx)
	if err != nil {
		return ToolResult{}, err
	}
	decl, err := graph.Definition(symbol)
	if err != nil {
		if errors.Is(err, codegraph.ErrNoMatch) || errors.Is(err, codegraph.ErrAmbiguous) {
			return ToolResult{Text: err.Error() + "\n\n" + codegraph.FormatSummary(graph)}, nil
		}
		return ToolResult{}, err
	}
	return ToolResult{Text: llm.ClipToolText(codegraph.FormatDecl(decl) + "\n\n" + codegraph.FormatSummary(graph))}, nil
}

func (e *Engine) codeCallers(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	return e.codeWalk(ctx, raw, true)
}

func (e *Engine) codeCallees(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	return e.codeWalk(ctx, raw, false)
}

func (e *Engine) codeWalk(ctx context.Context, raw json.RawMessage, callers bool) (ToolResult, error) {
	var params codeGraphParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return ToolResult{}, err
	}
	symbol := strings.TrimSpace(params.Symbol)
	if symbol == "" {
		return ToolResult{}, errors.New(ErrCodeSymbol)
	}
	depth := params.Depth
	if depth <= 0 {
		depth = 1
	}
	if depth > codeMaxDepth {
		depth = codeMaxDepth
	}
	graph, err := e.codeGraph(ctx)
	if err != nil {
		return ToolResult{}, err
	}
	var decls []codegraph.Decl
	if callers {
		decls, err = graph.Callers(symbol, depth)
	} else {
		decls, err = graph.Callees(symbol, depth)
	}
	if err != nil {
		if errors.Is(err, codegraph.ErrNoMatch) {
			return ToolResult{Text: err.Error() + "\n\n" + codegraph.FormatSummary(graph)}, nil
		}
		return ToolResult{}, err
	}
	label := "callers"
	if !callers {
		label = "callees"
	}
	if len(decls) == 0 {
		return ToolResult{Text: "No " + label + " at depth " + strconv.Itoa(depth) + ".\n\n" + codegraph.FormatSummary(graph)}, nil
	}
	return ToolResult{Text: llm.ClipToolText(codegraph.FormatDecls(decls) + "\n\n" + codegraph.FormatSummary(graph))}, nil
}

func (e *Engine) codeImpact(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var params codeImpactParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return ToolResult{}, err
	}
	graph, err := e.codeGraph(ctx)
	if err != nil {
		return ToolResult{}, err
	}
	var result codegraph.ImpactResult
	switch {
	case params.Diff:
		if graph.Root == "" {
			return ToolResult{}, errors.New(ErrCodeNoStage)
		}
		diff, err := e.pendingDiff(ctx, graph.Root)
		if err != nil {
			return ToolResult{}, err
		}
		result = graph.DiffImpact(diff)
	case len(params.Files) > 0 || len(params.Symbols) > 0:
		result = graph.Impact(params.Files, params.Symbols)
	default:
		return ToolResult{}, errors.New(ErrCodeImpact)
	}
	return ToolResult{Text: llm.ClipToolText(codegraph.FormatImpact(result) + "\n\n" + codegraph.FormatSummary(graph))}, nil
}

func (e *Engine) pendingDiff(ctx context.Context, cwd string) (string, error) {
	result, err := e.runner.Run(ctx, "git", []string{"--no-pager", "diff", "--no-color", "--no-ext-diff", "HEAD"}, worker.RunOpts{Cwd: cwd, Timeout: codeDiffTimeout, MaxBuffer: codeDiffBuffer}, nil)
	if err != nil {
		return "", err
	}
	if result.Code != 0 || result.Truncated {
		return "", errors.New(ErrCodeDiff)
	}
	return result.Stdout, nil
}
