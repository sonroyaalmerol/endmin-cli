package endmin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	ToolGetSymbols     = "get_symbols"
	ToolCodeSymbols    = "code_symbols"
	ToolCodeDefinition = "code_definition"
	ToolCodeCallers    = "code_callers"
	ToolCodeCallees    = "code_callees"
	ToolCodeImpact     = "code_impact"

	ToolGetSymbolsLabel     = "Outline file symbols"
	ToolGetSymbolsDesc      = GetSymbolsDesc
	ToolCodeSymbolsLabel    = "Search code graph symbols"
	ToolCodeSymbolsDesc     = "Search the static code graph for declarations whose name or id starts with, or contains, the query. Returns file, line span, kind and symbol id."
	ToolCodeDefinitionLabel = "Locate a code definition"
	ToolCodeDefinitionDesc  = "Resolve a symbol to its declaration with file and line span from the static code graph. Accepts a bare name, a package-qualified name or a full declaration id. With body true it also returns the declaration's source lines: read one function this way instead of its whole file."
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
	codeMaxDepth    = workflow.MaxGraphDepth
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
	// Body asks code_definition for the declaration's source lines too.
	Body bool `json:"body,omitempty"`
}

type codeGraphParams struct {
	Symbol string `json:"symbol"`
	Depth  int    `json:"depth,omitempty"`
}

type codeImpactParams struct {
	Files   []string `json:"files,omitempty"`
	Symbols []string `json:"symbols,omitempty"`
	// Symbol is the singular the other code tools take; models carry it over.
	Symbol string `json:"symbol,omitempty"`
	Diff   bool   `json:"diff,omitempty"`
}

func (e *Engine) codeGraphOptions() workflow.CodeGraphOptions {
	return workflow.CodeGraphOptions{Precise: e.cfg.Models.EvidenceConfig().Precise, Env: e.cfg.Env}
}

func (e *Engine) codeGraph(ctx context.Context) (*workflow.CodeGraph, error) {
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
	return workflow.BuildCodeGraph(ctx, cwd, e.codeGraphOptions())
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
	text, err := GetSymbols(ctx, cwd, e.codeGraphOptions(), raw)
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
	text := workflow.FormatDecls(decls)
	if len(decls) == 0 {
		return ToolResult{Text: ErrCodeMissing + "\n\n" + workflow.FormatSummary(graph)}, nil
	}
	return ToolResult{Text: llm.ClipToolText(text + "\n\n" + workflow.FormatSummary(graph))}, nil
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
		if errors.Is(err, workflow.ErrNoCodeMatch) || errors.Is(err, workflow.ErrAmbiguous) {
			return ToolResult{Text: err.Error() + "\n\n" + workflow.FormatSummary(graph)}, nil
		}
		return ToolResult{}, err
	}
	text := workflow.FormatDecl(decl)
	if params.Body {
		source, err := workflow.DeclSource(graph.Root, decl)
		if err != nil {
			return ToolResult{}, err
		}
		text += "\n" + strings.TrimSuffix(source, "\n")
	}
	return ToolResult{Text: llm.ClipToolText(text + "\n\n" + workflow.FormatSummary(graph))}, nil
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
	var decls []workflow.Decl
	if callers {
		decls, err = graph.Callers(symbol, depth)
	} else {
		decls, err = graph.Callees(symbol, depth)
	}
	if err != nil {
		if errors.Is(err, workflow.ErrNoCodeMatch) {
			return ToolResult{Text: err.Error() + "\n\n" + workflow.FormatSummary(graph)}, nil
		}
		return ToolResult{}, err
	}
	label := "callers"
	if !callers {
		label = "callees"
	}
	if len(decls) == 0 {
		return ToolResult{Text: "No " + label + " at depth " + strconv.Itoa(depth) + ".\n\n" + workflow.FormatSummary(graph)}, nil
	}
	return ToolResult{Text: llm.ClipToolText(workflow.FormatDecls(decls) + "\n\n" + workflow.FormatSummary(graph))}, nil
}

func (e *Engine) codeImpact(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var params codeImpactParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return ToolResult{}, err
	}
	if symbol := strings.TrimSpace(params.Symbol); symbol != "" && !slices.Contains(params.Symbols, symbol) {
		params.Symbols = append(params.Symbols, symbol)
	}
	graph, err := e.codeGraph(ctx)
	if err != nil {
		return ToolResult{}, err
	}
	var result workflow.ImpactResult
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
	return ToolResult{Text: llm.ClipToolText(workflow.FormatImpact(result) + "\n\n" + workflow.FormatSummary(graph))}, nil
}

func (e *Engine) pendingDiff(ctx context.Context, cwd string) (string, error) {
	result, err := e.runner.Run(ctx, "git", []string{"--no-pager", "diff", "--no-color", "--no-ext-diff", "HEAD"}, RunOpts{Cwd: cwd, Timeout: codeDiffTimeout, MaxBuffer: codeDiffBuffer}, nil)
	if err != nil {
		return "", err
	}
	if result.Code != 0 || result.Truncated {
		return "", errors.New(ErrCodeDiff)
	}
	return result.Stdout, nil
}

const (
	GetSymbolsTool     = "get_symbols"
	CodeSymbolsTool    = "code_symbols"
	CodeDefinitionTool = "code_definition"
	CodeCallersTool    = "code_callers"
	CodeCalleesTool    = "code_callees"
	CodeImpactTool     = "code_impact"

	getSymbolsDefaultLimit = 200
	getSymbolsMaxLimit     = 500
)

type getSymbolsArgs struct {
	Path  string   `json:"path"`
	Query string   `json:"query"`
	Kinds []string `json:"kinds"`
	Limit int      `json:"limit"`
}

func workerCodeTools(cwd string, env []string) []llm.Tool {
	return []llm.Tool{
		getSymbolsTool(cwd, env),
		{
			Name:        CodeSymbolsTool,
			Description: CodeSymbolsDesc,
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":100}}}`),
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
				graph, err := workflow.BuildCodeGraph(ctx, cwd, workflow.CodeGraphOptions{Env: env})
				if err != nil {
					return "", err
				}
				return workflow.FormatDecls(graph.Symbols(parsed.Query, parsed.Limit)), nil
			},
		},
		{
			Name:        CodeDefinitionTool,
			Description: CodeDefinitionDesc,
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["symbol"],"properties":{"symbol":{"type":"string"},"body":{"type":"boolean"}}}`),
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var parsed struct {
					Symbol string `json:"symbol"`
					Body   bool   `json:"body"`
				}
				if err := json.Unmarshal(args, &parsed); err != nil {
					return "", err
				}
				if strings.TrimSpace(parsed.Symbol) == "" {
					return "", errors.New(ErrCodeSymbolsQuery)
				}
				graph, err := workflow.BuildCodeGraph(ctx, cwd, workflow.CodeGraphOptions{Env: env})
				if err != nil {
					return "", err
				}
				decl, err := graph.Definition(parsed.Symbol)
				if err != nil {
					return "", err
				}
				if !parsed.Body {
					return workflow.FormatDecl(decl), nil
				}
				source, err := workflow.DeclSource(graph.Root, decl)
				if err != nil {
					return "", err
				}
				return llm.ClipToolText(workflow.FormatDecl(decl) + "\n" + source), nil
			},
		},
		{
			Name:        CodeCallersTool,
			Description: CodeCallersDesc,
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["symbol"],"properties":{"symbol":{"type":"string"},"depth":{"type":"integer","minimum":1,"maximum":5}}}`),
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				return codeWalk(ctx, cwd, env, args, true)
			},
		},
		{
			Name:        CodeCalleesTool,
			Description: CodeCalleesDesc,
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["symbol"],"properties":{"symbol":{"type":"string"},"depth":{"type":"integer","minimum":1,"maximum":5}}}`),
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				return codeWalk(ctx, cwd, env, args, false)
			},
		},
		{
			Name:        CodeImpactTool,
			Description: CodeImpactDesc,
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"files":{"type":"array","items":{"type":"string"}},"symbols":{"type":"array","items":{"type":"string"}}}}`),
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
				graph, err := workflow.BuildCodeGraph(ctx, cwd, workflow.CodeGraphOptions{Env: env})
				if err != nil {
					return "", err
				}
				return workflow.FormatImpact(graph.Impact(parsed.Files, parsed.Symbols)), nil
			},
		},
	}
}

func getSymbolsTool(cwd string, env []string) llm.Tool {
	return llm.Tool{
		Name:        GetSymbolsTool,
		Description: GetSymbolsDesc,
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"type":"string","minLength":1},"query":{"type":"string"},"kinds":{"type":"array","items":{"type":"string","enum":["func","method","type"]}},"limit":{"type":"integer","minimum":1,"maximum":500}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			return GetSymbols(ctx, cwd, workflow.CodeGraphOptions{Env: env}, args)
		},
	}
}

func GetSymbols(ctx context.Context, cwd string, opts workflow.CodeGraphOptions, args json.RawMessage) (string, error) {
	var parsed getSymbolsArgs
	if err := llm.DecodeArgs(args, &parsed); err != nil {
		return "", err
	}
	for _, kind := range parsed.Kinds {
		switch kind {
		case workflow.DeclFunc, workflow.DeclMethod, workflow.DeclType:
		default:
			return "", fmt.Errorf("%s: %s", ErrGetSymbolsKinds, kind)
		}
	}
	path := strings.TrimSpace(parsed.Path)
	if path == "" {
		return "", errors.New(ErrGetSymbolsPath)
	}
	root, err := base.ResolveExisting(cwd)
	if err != nil {
		return "", err
	}
	target := path
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	target = filepath.Clean(target)
	if !base.Within(root, target) {
		return "", errors.New(ErrGetSymbolsEscape)
	}
	unresolved, err := filepath.Rel(root, target)
	if err != nil {
		return "", err
	}
	if hiddenOutlinePath(filepath.ToSlash(unresolved)) {
		return "", errors.New(ErrGetSymbolsHidden)
	}
	resolved, err := base.ResolveExisting(target)
	if err != nil {
		return "", err
	}
	if !base.Within(root, resolved) {
		return "", errors.New(ErrGetSymbolsEscape)
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil {
		return "", err
	}
	rel = filepath.ToSlash(rel)
	if hiddenOutlinePath(rel) {
		return "", errors.New(ErrGetSymbolsHidden)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	graph, err := workflow.BuildCodeGraph(ctx, root, opts)
	if err != nil {
		return "", err
	}
	limit := parsed.Limit
	if limit <= 0 {
		limit = getSymbolsDefaultLimit
	}
	limit = min(limit, getSymbolsMaxLimit)
	var groups []workflow.OutlineGroup
	if info.IsDir() {
		files := graph.OutlineFiles(rel)
		groups = make([]workflow.OutlineGroup, 0, len(files))
		for _, file := range files {
			decls := graph.FileDecls(file)
			if len(decls) == 0 {
				continue
			}
			groups = append(groups, workflow.OutlineGroup{File: file, Decls: decls})
		}
	} else {
		decls := graph.FileDecls(rel)
		if len(decls) == 0 {
			return "", fmt.Errorf("%s: %s", ErrGetSymbolsFile, rel)
		}
		groups = []workflow.OutlineGroup{{File: rel, Decls: decls}}
	}
	kept, shown, total := filterOutline(groups, parsed.Query, parsed.Kinds, limit)
	return workflow.FormatOutline(kept, shown, total), nil
}

func hiddenOutlinePath(rel string) bool {
	if rel == "" || rel == "." {
		return false
	}
	for segment := range strings.SplitSeq(rel, "/") {
		if strings.HasPrefix(segment, ".") {
			return true
		}
	}
	return false
}

func filterOutline(groups []workflow.OutlineGroup, query string, kinds []string, limit int) ([]workflow.OutlineGroup, int, int) {
	needle := strings.ToLower(strings.TrimSpace(query))
	wanted := make(map[string]bool, len(kinds))
	for _, kind := range kinds {
		wanted[kind] = true
	}
	kept := make([]workflow.OutlineGroup, 0, len(groups))
	shown := 0
	total := 0
	for _, group := range groups {
		decls := make([]workflow.Decl, 0, len(group.Decls))
		for _, decl := range group.Decls {
			if len(wanted) > 0 && !wanted[decl.Kind] {
				continue
			}
			if needle != "" && !strings.Contains(strings.ToLower(decl.Name), needle) {
				continue
			}
			total++
			if shown >= limit {
				continue
			}
			decls = append(decls, decl)
			shown++
		}
		if len(decls) > 0 {
			kept = append(kept, workflow.OutlineGroup{File: group.File, Decls: decls})
		}
	}
	return kept, shown, total
}

func implementerCodeTools(cwd string, env []string) []llm.Tool {
	wanted := map[string]bool{GetSymbolsTool: true, CodeSymbolsTool: true, CodeDefinitionTool: true}
	tools := make([]llm.Tool, 0, len(wanted))
	for _, tool := range workerCodeTools(cwd, env) {
		if wanted[tool.Name] {
			tools = append(tools, tool)
		}
	}
	return tools
}

func codeWalk(ctx context.Context, cwd string, env []string, args json.RawMessage, callers bool) (string, error) {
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
	if depth > workflow.MaxGraphDepth {
		depth = workflow.MaxGraphDepth
	}
	graph, err := workflow.BuildCodeGraph(ctx, cwd, workflow.CodeGraphOptions{Env: env})
	if err != nil {
		return "", err
	}
	var decls []workflow.Decl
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
	return workflow.FormatDecls(decls), nil
}

const (
	EventKnowledgeIndexed = "knowledge_indexed"
	EventKnowledgeFailed  = "knowledge_failed"

	knowledgeSnippetMax    = 400
	knowledgeEvidenceStage = "evidence"
)

type KnowledgeIndexedData struct {
	Run      string `json:"run"`
	Chunks   int    `json:"chunks"`
	Entities int    `json:"entities"`
}

type KnowledgeFailedData struct {
	Run   string `json:"run"`
	Error string `json:"error"`
}

type Indexer interface {
	Index(ctx context.Context, runID, cwd string, docs []workflow.KnowledgeDoc) (workflow.KnowledgeStats, error)
}

type workflowKnowledgeParams struct {
	Query string `json:"query"`
	K     int    `json:"k,omitempty"`
	Scope string `json:"scope,omitempty"`
}

func (e *Engine) indexKnowledge(ctx context.Context, id string) {
	if e.cfg.Knowledge == nil {
		return
	}
	cwd, err := e.runCwd(id)
	if err != nil {
		e.emit(EventKnowledgeFailed, KnowledgeFailedData{Run: id, Error: err.Error()})
		return
	}
	docs, err := e.knowledgeDocs(id)
	if err != nil {
		e.emit(EventKnowledgeFailed, KnowledgeFailedData{Run: id, Error: err.Error()})
		return
	}
	stats, err := e.cfg.Knowledge.Index(ctx, id, cwd, docs)
	if err != nil {
		e.emit(EventKnowledgeFailed, KnowledgeFailedData{Run: id, Error: err.Error()})
		return
	}
	e.emit(EventKnowledgeIndexed, KnowledgeIndexedData{Run: id, Chunks: stats.Chunks, Entities: stats.Entities})
}

func (e *Engine) HasKnowledgeMap(id string) bool {
	return e.hasKnowledgeMap(id)
}

func (e *Engine) hasKnowledgeMap(id string) bool {
	index := filepath.Join(e.store.RunDir(id), "knowledge", "index.md")
	_, err := e.store.Stat(index)
	return err == nil
}

func (e *Engine) runCwd(id string) (string, error) {
	data, err := e.store.ReadFile(filepath.Join(e.store.RunDir(id), "cwd.txt"))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func (e *Engine) knowledgeDocs(id string) ([]workflow.KnowledgeDoc, error) {
	var docs []workflow.KnowledgeDoc
	task, err := e.store.ReadFile(filepath.Join(e.store.RunDir(id), "task.md"))
	if err == nil && strings.TrimSpace(string(task)) != "" {
		docs = append(docs, workflow.KnowledgeDoc{Stage: "task", File: "task.md", Markdown: string(task)})
	}
	docs, err = e.appendEvidenceDocs(id, docs)
	if err != nil {
		return nil, err
	}
	stage := workflow.Stages[workflow.StageResearch]
	output := e.store.StageOutput(id, workflow.StageResearch)
	entries, err := e.store.ReadDir(output)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return docs, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		data, err := e.store.ReadFile(filepath.Join(output, name))
		if err != nil {
			return nil, err
		}
		docs = append(docs, workflow.KnowledgeDoc{
			Stage:    stage.Name,
			File:     stage.Folder + "/output/" + name,
			Markdown: string(data),
		})
	}
	return docs, nil
}

func (e *Engine) appendEvidenceDocs(id string, docs []workflow.KnowledgeDoc) ([]workflow.KnowledgeDoc, error) {
	dir := e.evidenceDir(id)
	entries, err := e.store.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return docs, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		data, err := e.store.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		docs = append(docs, workflow.KnowledgeDoc{Stage: knowledgeEvidenceStage, File: evidenceDirRel + "/" + name, Markdown: string(data)})
	}
	return docs, nil
}

func (e *Engine) workflowKnowledgeSearch(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var params workflowKnowledgeParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return ToolResult{}, err
	}
	if strings.TrimSpace(params.Query) == "" {
		return ToolResult{}, errors.New(ErrKnowledgeQuery)
	}
	marker, ok := e.liveMarker()
	if !ok {
		return ToolResult{}, errors.New(ErrNoActiveStage)
	}
	scope := workflow.KnowledgeScopeRun
	switch workflow.KnowledgeScope(strings.TrimSpace(params.Scope)) {
	case "", workflow.KnowledgeScopeRun:
	case workflow.KnowledgeScopeProject:
		scope = workflow.KnowledgeScopeProject
	default:
		return ToolResult{}, errors.New(ErrKnowledgeScope)
	}
	cwd, err := e.runCwd(marker.ID)
	if err != nil {
		return ToolResult{}, err
	}
	hits, err := workflow.KnowledgeSearch(ctx, e.store.DB(), params.Query, scope, marker.ID, cwd, params.K)
	if err != nil {
		return ToolResult{}, err
	}
	if len(hits) == 0 {
		return ToolResult{Text: ErrKnowledgeEmpty}, nil
	}
	lines := make([]string, 0, len(hits)*3)
	for _, hit := range hits {
		if hit.Run == marker.ID {
			path := filepath.Join(e.store.RunDir(hit.Run), "knowledge", "chunks", fmt.Sprintf("%d.md", hit.Ordinal))
			lines = append(lines, fmt.Sprintf("%s score=%.3f file=%s heading=%s", path, hit.Score, hit.File, hit.Heading))
		} else {
			lines = append(lines, fmt.Sprintf("run=%s snippet only score=%.3f file=%s heading=%s", hit.Run, hit.Score, hit.File, hit.Heading))
		}
		lines = append(lines, workflow.KnowledgeSnippet(hit.Text, knowledgeSnippetMax), "")
	}
	return ToolResult{Text: strings.Join(lines, "\n")}, nil
}
