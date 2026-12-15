package endmin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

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
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["symbol"],"properties":{"symbol":{"type":"string"}}}`),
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
				graph, err := workflow.BuildCodeGraph(ctx, cwd, workflow.CodeGraphOptions{Env: env})
				if err != nil {
					return "", err
				}
				decl, err := graph.Definition(parsed.Symbol)
				if err != nil {
					return "", err
				}
				return workflow.FormatDecl(decl), nil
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
