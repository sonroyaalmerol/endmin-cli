// Package codegraph offers the code graph tools: symbol outlines, symbol search, definitions, callers, callees, change impact and dependencies.
package codegraph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck/dependencies"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	graph "github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph/leftovers"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const (
	GetSymbolsTool     = "get_symbols"
	CodeSymbolsTool    = "code_symbols"
	CodeDefinitionTool = "code_definition"
	CodeCallersTool    = "code_callers"
	CodeCalleesTool    = "code_callees"
	CodeImpactTool     = "code_impact"
	CodeDependencyTool = "code_dependency"
	CodeLeftoversTool  = "code_leftovers"

	GetSymbolsLabel     = "Outline file symbols"
	CodeSymbolsLabel    = "Search code graph symbols"
	CodeDefinitionLabel = "Locate a code definition"
	CodeCallersLabel    = "Find code callers"
	CodeCalleesLabel    = "Find code callees"
	CodeImpactLabel     = "Estimate change impact"
	CodeDependencyLabel = "Inspect a dependency"
	CodeLeftoversLabel  = "Find unused and repeated code"

	GetSymbolsSchema     = `{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"type":"string","minLength":1},"query":{"type":"string"},"kinds":{"type":"array","items":{"type":"string","enum":["func","method","type"]}},"limit":{"type":"integer","minimum":1,"maximum":500}}}`
	CodeSymbolsSchema    = `{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string","minLength":1,"maxLength":200},"limit":{"type":"integer","minimum":1,"maximum":100}}}`
	CodeDefinitionSchema = `{"type":"object","additionalProperties":false,"required":["symbol"],"properties":{"symbol":{"type":"string","minLength":1,"maxLength":300},"body":{"type":"boolean"},"slice":{"type":"boolean"}}}`
	CodeGraphSchema      = `{"type":"object","additionalProperties":false,"required":["symbol"],"properties":{"symbol":{"type":"string","minLength":1,"maxLength":300},"depth":{"type":"integer","minimum":1,"maximum":5}}}`
	CodeCalleesSchema    = `{"type":"object","additionalProperties":false,"required":["symbol"],"properties":{"symbol":{"type":"string","minLength":1,"maxLength":300},"depth":{"type":"integer","minimum":1,"maximum":5},"to":{"type":"string","minLength":1,"maxLength":300}}}`
	CodeImpactSchema     = `{"type":"object","additionalProperties":false,"properties":{"files":{"type":"array","items":{"type":"string","minLength":1},"maxItems":50},"symbols":{"type":"array","items":{"type":"string","minLength":1},"maxItems":50},"diff":{"type":"boolean"}}}`
	CodeDependencySchema = `{"type":"object","additionalProperties":false,"required":["name"],"properties":{"name":{"type":"string","minLength":1,"maxLength":300},"graph":{"type":"boolean"}}}`
	CodeLeftoversSchema  = `{"type":"object","additionalProperties":false,"properties":{"path":{"type":"string"},"diff":{"type":"boolean"}}}`

	ErrCodeNoStage      = "The code graph tools need an active workflow run for their working directory."
	ErrCodeQuery        = "A code graph search needs a nonempty query."
	ErrCodeSymbol       = "A code graph lookup needs a nonempty symbol."
	ErrCodeImpact       = "code_impact needs files, symbols or diff=true."
	ErrCodeDiff         = "Could not read the pending diff from the run working directory."
	ErrCodeMissing      = "No declaration matches that symbol."
	ErrCodeDependency   = "code_dependency needs the name of a package."
	ErrLeftoversPath    = "code_leftovers only looks inside the workspace."
	ErrGetSymbolsPath   = "get_symbols needs a nonempty file or directory path."
	ErrGetSymbolsEscape = "get_symbols only reads paths inside the workspace."
	ErrGetSymbolsFile   = "not an indexed source file"
	ErrGetSymbolsKinds  = "get_symbols kinds must be func, method or type"
	ErrGetSymbolsHidden = "Hidden paths such as .git are out of scope."

	noCallPathFmt          = "The graph has no chain of calls from %s to %s. Calls through interfaces or reflection may be missing."
	sourcePrefix           = "tools/codegraph/"
	defaultHits            = 20
	leftoversShown         = 60
	noLeftovers            = "No unused or repeated code found."
	maxDiffBytes           = 2 << 20
	getSymbolsDefaultLimit = 200
	getSymbolsMaxLimit     = 500
)

type definition struct {
	name        string
	label       string
	description *prompt.Source
	schema      string
	run         func(context.Context, string, graph.Options, json.RawMessage) (string, error)
}

func init() {
	prompt.Value("MaxGraphDepth", graph.MaxGraphDepth)
}

var definitions = []definition{
	{name: GetSymbolsTool, label: GetSymbolsLabel, description: prompt.New(sourcePrefix+GetSymbolsTool, "List the declarations a workspace file or directory defines, grouped by file with line spans, kinds and names. Prefer this over a text search when you need an outline. Filter with kinds (func, method, type) or a case-insensitive name query."), schema: GetSymbolsSchema, run: GetSymbols},
	{name: CodeSymbolsTool, label: CodeSymbolsLabel, description: prompt.New(sourcePrefix+CodeSymbolsTool, "Search the static code graph for declarations whose name or id starts with, or contains, the query. Returns file, line span, kind and symbol id."), schema: CodeSymbolsSchema, run: CodeSymbols},
	{name: CodeDefinitionTool, label: CodeDefinitionLabel, description: prompt.New(sourcePrefix+CodeDefinitionTool, "Resolve a symbol to its declaration with file and line span from the static code graph. Accepts a bare name, pkg.Func, pkg.Type.Method, file.go:Type.Method or a full declaration id. With body true it also returns the declaration's source lines: read one function this way instead of its whole file. Set slice to include its body, direct callers, callees and file imports."), schema: CodeDefinitionSchema, run: CodeDefinition},
	{name: CodeCallersTool, label: CodeCallersLabel, description: prompt.New(sourcePrefix+CodeCallersTool, "List the transitive callers of a symbol from the static code graph, up to depth {{.MaxGraphDepth}}. Every edge is labelled exact or heuristic."), schema: CodeGraphSchema, run: CodeCallers},
	{name: CodeCalleesTool, label: CodeCalleesLabel, description: prompt.New(sourcePrefix+CodeCalleesTool, "List the transitive callees of a symbol from the static code graph, up to depth {{.MaxGraphDepth}}. Give to, another symbol, for a shortest chain of calls that reaches it at any depth instead. Every edge is labelled exact or heuristic."), schema: CodeCalleesSchema, run: CodeCallees},
	{name: CodeImpactTool, label: CodeImpactLabel, description: prompt.New(sourcePrefix+CodeImpactTool, "Estimate the declarations, packages and tests affected by files, symbols or the pending diff (git diff HEAD). Uses reverse call edges and labels the graph precision."), schema: CodeImpactSchema, run: CodeImpact},
	{name: CodeDependencyTool, label: CodeDependencyLabel, description: prompt.New(sourcePrefix+CodeDependencyTool, "Inspect a dependency of the project by its package name: the versions its manifests declare, the versions its lock files resolve and what requires them, and the source files that import it. Reads Go, npm, Cargo and Python projects, nested ones included, without running a package manager. Lock files it cannot read are named. With graph true, show direct imports and importers of the named package in the static graph."), schema: CodeDependencySchema, run: CodeDependency},
	{name: CodeLeftoversTool, label: CodeLeftoversLabel, description: prompt.New(sourcePrefix+CodeLeftoversTool, "Find code a clean-up can remove: functions, methods and types nothing reaches from an entry point, those only tests use, and code repeated in several places. Give path to look below one file or directory. Set diff for only what the pending changes wrote, stopped using or copied. Names decide, so check each candidate for callers by reflection, templates, generated code or build tags before deleting it, and run it again after a removal: what only the removed code used shows up then. It does not list constants, variables or fields: the project's linter does."), schema: CodeLeftoversSchema, run: CodeLeftovers},
}

func (d definition) spec() adapter.ToolSpec {
	return adapter.ToolSpec{
		Name:          d.name,
		ExecutionMode: adapter.ExecutionParallel,
		Label:         d.label,
		Description:   d.description.Text(),
		Parameters:    json.RawMessage(d.schema),
	}
}

func Specs() []adapter.ToolSpec {
	specs := make([]adapter.ToolSpec, 0, len(definitions))
	for _, def := range definitions {
		specs = append(specs, def.spec())
	}
	return specs
}

func Names() []string {
	names := make([]string, 0, len(definitions))
	for _, def := range definitions {
		names = append(names, def.name)
	}
	return names
}

func Tools(cwd func() string, env []string) []toolkit.Tool {
	tools := make([]toolkit.Tool, 0, len(definitions))
	for _, def := range definitions {
		tools = append(tools, toolkit.Tool{
			Spec: def.spec(),
			Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
				dir := strings.TrimSpace(cwd())
				if dir == "" {
					return toolkit.Fail("%s", ErrCodeNoStage), nil
				}
				text, err := def.run(ctx, dir, graph.Options{Env: env}, params)
				if err != nil {
					return toolkit.Fail("%v", err), nil
				}
				return toolkit.Text(text), nil
			},
		})
	}
	return tools
}

func LoopTools(cwd string, env []string) []toolloop.Tool {
	tools := make([]toolloop.Tool, 0, len(definitions))
	for _, def := range definitions {
		tools = append(tools, toolloop.Tool{
			Name:        def.name,
			Parallel:    true,
			Description: def.description.Text(),
			Parameters:  json.RawMessage(def.schema),
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				return def.run(ctx, cwd, graph.Options{Env: env}, args)
			},
		})
	}
	return tools
}

func Run(ctx context.Context, name, cwd string, opts graph.Options, raw json.RawMessage) (string, error) {
	for _, def := range definitions {
		if def.name == name {
			return def.run(ctx, cwd, opts, raw)
		}
	}
	return "", fmt.Errorf("codegraph: unknown tool %q", name)
}

type codeSymbolsParams struct {
	Query string `json:"query"`
	Limit int    `json:"limit,omitempty"`
}

type codeSymbolParams struct {
	Symbol string `json:"symbol"`
	Body   bool   `json:"body,omitempty"`
	Slice  bool   `json:"slice,omitempty"`
}

type codeGraphParams struct {
	Symbol string `json:"symbol"`
	Depth  int    `json:"depth,omitempty"`
	To     string `json:"to,omitempty"`
}

type codeImpactParams struct {
	Files   []string `json:"files,omitempty"`
	Symbols []string `json:"symbols,omitempty"`
	Symbol  string   `json:"symbol,omitempty"`
	Diff    bool     `json:"diff,omitempty"`
}

type getSymbolsArgs struct {
	Path  string   `json:"path"`
	Query string   `json:"query"`
	Kinds []string `json:"kinds"`
	Limit int      `json:"limit"`
}

func withSummary(text string, g *graph.Graph) string {
	return text + "\n\n" + graph.FormatSummary(g)
}

func CodeSymbols(ctx context.Context, cwd string, opts graph.Options, raw json.RawMessage) (string, error) {
	var params codeSymbolsParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return "", err
	}
	query := strings.TrimSpace(params.Query)
	if query == "" {
		return "", errors.New(ErrCodeQuery)
	}
	limit := params.Limit
	if limit <= 0 {
		limit = defaultHits
	}
	g, err := graph.Build(ctx, cwd, opts)
	if err != nil {
		return "", err
	}
	decls := g.Symbols(query, limit)
	if len(decls) == 0 {
		return withSummary(ErrCodeMissing, g), nil
	}
	return withSummary(graph.FormatDecls(decls), g), nil
}

func CodeDefinition(ctx context.Context, cwd string, opts graph.Options, raw json.RawMessage) (string, error) {
	var params codeSymbolParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return "", err
	}
	symbol := strings.TrimSpace(params.Symbol)
	if symbol == "" {
		return "", errors.New(ErrCodeSymbol)
	}
	g, err := graph.Build(ctx, cwd, opts)
	if err != nil {
		return "", err
	}
	decl, err := g.Definition(symbol)
	if err != nil {
		if errors.Is(err, graph.ErrNoCodeMatch) || errors.Is(err, graph.ErrAmbiguous) {
			return withSummary(err.Error()+edit.From(ctx).Hint(symbol), g), nil
		}
		return "", err
	}
	text := graph.FormatDecl(decl)
	if params.Body || params.Slice {
		source, err := graph.DeclSource(g.Root, decl)
		if err != nil {
			return "", err
		}
		text += "\n" + strings.TrimSuffix(source, "\n")
	}
	if params.Slice {
		for _, direction := range []walk{callersWalk, calleesWalk} {
			decls, err := direction.decls(g, symbol, 1)
			if err != nil {
				return "", err
			}
			text += fmt.Sprintf("\nDirect %s (%d of %d)\n%s", direction.label, min(defaultHits, len(decls)), len(decls), graph.FormatDecls(decls[:min(defaultHits, len(decls))]))
		}
		imports := slices.Sorted(maps.Values(g.Imports[decl.File]))
		if len(imports) > 0 {
			text += "\nFile imports: " + strings.Join(imports, ", ")
		}
	}
	return withSummary(text, g), nil
}

type walk struct {
	label string
	decls func(*graph.Graph, string, int) ([]graph.Decl, error)
}

var (
	callersWalk = walk{label: "callers", decls: (*graph.Graph).Callers}
	calleesWalk = walk{label: "callees", decls: (*graph.Graph).Callees}
)

func CodeCallers(ctx context.Context, cwd string, opts graph.Options, raw json.RawMessage) (string, error) {
	return codeWalk(ctx, cwd, opts, raw, callersWalk)
}

func CodeCallees(ctx context.Context, cwd string, opts graph.Options, raw json.RawMessage) (string, error) {
	return codeWalk(ctx, cwd, opts, raw, calleesWalk)
}

func codeWalk(ctx context.Context, cwd string, opts graph.Options, raw json.RawMessage, direction walk) (string, error) {
	var params codeGraphParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return "", err
	}
	symbol := strings.TrimSpace(params.Symbol)
	if symbol == "" {
		return "", errors.New(ErrCodeSymbol)
	}
	depth := params.Depth
	if depth <= 0 {
		depth = 1
	}
	if depth > graph.MaxGraphDepth {
		depth = graph.MaxGraphDepth
	}
	g, err := graph.Build(ctx, cwd, opts)
	if err != nil {
		return "", err
	}
	if to := strings.TrimSpace(params.To); to != "" && direction.label == calleesWalk.label {
		steps, err := g.Path(symbol, to)
		switch {
		case errors.Is(err, graph.ErrNoCodeMatch):
			return withSummary(err.Error(), g), nil
		case err != nil:
			return "", err
		case steps == nil:
			return withSummary(fmt.Sprintf(noCallPathFmt, symbol, to), g), nil
		}
		return withSummary(graph.FormatPath(steps), g), nil
	}
	decls, err := direction.decls(g, symbol, depth)
	if err != nil {
		if errors.Is(err, graph.ErrNoCodeMatch) {
			return withSummary(err.Error()+edit.From(ctx).Hint(symbol), g), nil
		}
		return "", err
	}
	if len(decls) == 0 {
		return withSummary("No "+direction.label+" at depth "+strconv.Itoa(depth)+".", g), nil
	}
	return withSummary(graph.FormatDecls(decls), g), nil
}

func CodeImpact(ctx context.Context, cwd string, opts graph.Options, raw json.RawMessage) (string, error) {
	var params codeImpactParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return "", err
	}
	if symbol := strings.TrimSpace(params.Symbol); symbol != "" && !slices.Contains(params.Symbols, symbol) {
		params.Symbols = append(params.Symbols, symbol)
	}
	g, err := graph.Build(ctx, cwd, opts)
	if err != nil {
		return "", err
	}
	var result graph.ImpactResult
	switch {
	case params.Diff:
		if g.Root == "" {
			return "", errors.New(ErrCodeNoStage)
		}
		diff, err := PendingDiff(ctx, g.Root)
		if err != nil {
			return "", err
		}
		result = g.DiffImpact(diff)
	case len(params.Files) > 0 || len(params.Symbols) > 0:
		result = g.Impact(params.Files, params.Symbols)
	default:
		return "", errors.New(ErrCodeImpact)
	}
	return withSummary(graph.FormatImpact(result), g), nil
}

func CodeDependency(ctx context.Context, cwd string, opts graph.Options, raw json.RawMessage) (string, error) {
	var params struct {
		Name  string `json:"name"`
		Graph bool   `json:"graph"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return "", err
	}
	name := strings.TrimSpace(params.Name)
	if name == "" {
		return "", errors.New(ErrCodeDependency)
	}
	if params.Graph {
		g, err := graph.Build(ctx, cwd, opts)
		if err != nil {
			return "", err
		}
		edges := map[string]bool{}
		for file, imports := range g.Imports {
			decls := g.FileDecls(file)
			if len(decls) == 0 {
				continue
			}
			from := decls[0].Pkg
			for _, to := range imports {
				if from == name || to == name {
					edges[from+" -> "+to] = true
				}
			}
		}
		if len(edges) == 0 {
			return withSummary("No indexed imports or importers for "+name, g), nil
		}
		ordered := slices.Sorted(maps.Keys(edges))
		return withSummary(fmt.Sprintf("Package imports (%d of %d)\n%s", min(maxLocations, len(ordered)), len(ordered), strings.Join(ordered[:min(maxLocations, len(ordered))], "\n")), g), nil
	}
	report, err := dependencies.Inspect(ctx, cwd, name)
	if errors.Is(err, dependencies.ErrNotUsed) {
		return err.Error(), nil
	}
	if err != nil {
		return "", err
	}
	return report.String(), nil
}

func CodeLeftovers(ctx context.Context, cwd string, opts graph.Options, raw json.RawMessage) (string, error) {
	var params struct {
		Path string `json:"path"`
		Diff bool   `json:"diff"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return "", err
	}
	path := strings.TrimSpace(params.Path)
	if filepath.IsAbs(path) {
		rel, err := filepath.Rel(cwd, path)
		if err != nil || !filepath.IsLocal(rel) {
			return "", errors.New(ErrLeftoversPath)
		}
		path = rel
	}
	g, err := graph.Build(ctx, cwd, opts)
	if err != nil {
		return "", err
	}
	report, err := leftovers.Find(ctx, g)
	if err != nil {
		return "", err
	}
	if params.Diff {
		diff, err := PendingDiff(ctx, g.Root)
		if err != nil {
			return "", err
		}
		change := leftovers.ChangeOf(diff)
		created, err := git.Open(g.Root, git.WithEnv(opts.Env)).Untracked(ctx)
		if err != nil {
			return "", errors.New(ErrCodeDiff)
		}
		change.Create(created...)
		report = report.After(change)
	}
	if report = report.Under(path); report.Empty() {
		return withSummary(noLeftovers, g), nil
	}
	return withSummary(report.Format(leftoversShown), g), nil
}

func PendingDiff(ctx context.Context, cwd string) (string, error) {
	diff, err := git.Open(cwd).Diff(ctx, git.DiffOptions{From: "HEAD"})
	if err != nil || len(diff) > maxDiffBytes {
		return "", errors.New(ErrCodeDiff)
	}
	return diff, nil
}

func GetSymbols(ctx context.Context, cwd string, opts graph.Options, args json.RawMessage) (string, error) {
	var parsed getSymbolsArgs
	if err := toolloop.DecodeArgs(args, &parsed); err != nil {
		return "", err
	}
	for _, kind := range parsed.Kinds {
		switch kind {
		case graph.DeclFunc, graph.DeclMethod, graph.DeclType:
		default:
			return "", fmt.Errorf("%s: %s", ErrGetSymbolsKinds, kind)
		}
	}
	path := strings.TrimSpace(parsed.Path)
	if path == "" {
		return "", errors.New(ErrGetSymbolsPath)
	}
	root, err := fspath.ResolveExisting(cwd)
	if err != nil {
		return "", err
	}
	target := path
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	target = filepath.Clean(target)
	if !fspath.Within(root, target) {
		return "", errors.New(ErrGetSymbolsEscape)
	}
	unresolved, err := filepath.Rel(root, target)
	if err != nil {
		return "", err
	}
	if hiddenOutlinePath(filepath.ToSlash(unresolved)) {
		return "", errors.New(ErrGetSymbolsHidden)
	}
	resolved, err := fspath.ResolveExisting(target)
	if err != nil {
		return "", err
	}
	if !fspath.Within(root, resolved) {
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
	g, err := graph.Build(ctx, root, opts)
	if err != nil {
		return "", err
	}
	limit := parsed.Limit
	if limit <= 0 {
		limit = getSymbolsDefaultLimit
	}
	limit = min(limit, getSymbolsMaxLimit)
	var groups []graph.OutlineGroup
	if info.IsDir() {
		files := g.OutlineFiles(rel)
		groups = make([]graph.OutlineGroup, 0, len(files))
		for _, file := range files {
			decls := g.FileDecls(file)
			if len(decls) == 0 {
				continue
			}
			groups = append(groups, graph.OutlineGroup{File: file, Decls: decls})
		}
	} else {
		decls := g.FileDecls(rel)
		if len(decls) == 0 {
			return "", fmt.Errorf("%s: %s", ErrGetSymbolsFile, rel)
		}
		groups = []graph.OutlineGroup{{File: rel, Decls: decls}}
	}
	kept, shown, total := filterOutline(groups, parsed.Query, parsed.Kinds, limit)
	return graph.FormatOutline(kept, shown, total), nil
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

func filterOutline(groups []graph.OutlineGroup, query string, kinds []string, limit int) ([]graph.OutlineGroup, int, int) {
	needle := strings.ToLower(strings.TrimSpace(query))
	wanted := make(map[string]bool, len(kinds))
	for _, kind := range kinds {
		wanted[kind] = true
	}
	kept := make([]graph.OutlineGroup, 0, len(groups))
	shown := 0
	total := 0
	for _, group := range groups {
		decls := make([]graph.Decl, 0, len(group.Decls))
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
			kept = append(kept, graph.OutlineGroup{File: group.File, Decls: decls})
		}
	}
	return kept, shown, total
}
