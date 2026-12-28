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
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	graph "github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph/lsp"
)

const (
	CodeReferencesTool      = "code_references"
	CodeImplementationsTool = "code_implementations"
	CodeDiagnosticsTool     = "code_diagnostics"
	CodeRenameTool          = "code_rename"

	CodeReferencesLabel      = "Find symbol references"
	CodeImplementationsLabel = "Find implementations"
	CodeDiagnosticsLabel     = "Read file diagnostics"
	CodeRenameLabel          = "Rename a symbol"

	symbolSchema      = `"symbol":{"type":"string","minLength":1,"maxLength":300},"path":{"type":"string","minLength":1},"line":{"type":"integer","minimum":1}`
	LocateSchema      = `{"type":"object","additionalProperties":false,"required":["symbol"],"properties":{` + symbolSchema + `}}`
	DiagnosticsSchema = `{"type":"object","additionalProperties":false,"required":["paths"],"properties":{"paths":{"type":"array","items":{"type":"string","minLength":1},"minItems":1,"maxItems":20}}}`

	NoDiagnostics      = "The language server reports no diagnostics."
	StaticFallbackFmt  = "%s. This comes from the static code graph, which may be incomplete."
	DiagnosticsUnknown = "%s. There are no diagnostics without it; build or test the files instead."

	maxLocations = 200
)

var (
	ErrSemanticOutside = errors.New("the path is outside the workspace")
	ErrSemanticLine    = errors.New("path needs a line, the one the symbol is on")
	ErrSemanticSymbol  = errors.New("the symbol is not on that line")
)

type Semantic struct {
	Env     []string
	AddDirs []string
	Approve guard.Approval
	Watch   func(ctx context.Context, tool string, args json.RawMessage) (done func())
	Writes  bool

	server   *lsp.Service
	previews *previews
}

func NewSemantic(config lsp.Config) Semantic {
	if config.Launch == nil {
		config.Launch = lsp.Process
	}
	return Semantic{server: lsp.NewService(config), previews: &previews{}}
}

func (s Semantic) Enabled() bool { return s.server != nil }

func (s Semantic) Close() error {
	if !s.Enabled() {
		return nil
	}
	return s.server.Close()
}

type semanticDefinition struct {
	name        string
	label       string
	description *prompt.Source
	schema      string
	parallel    bool
	run         func(Semantic, context.Context, string, graph.Options, json.RawMessage) (string, error)
}

var semanticDefinitions = []semanticDefinition{
	{name: CodeReferencesTool, label: CodeReferencesLabel, parallel: true, schema: LocateSchema, run: Semantic.references, description: prompt.New(sourcePrefix+CodeReferencesTool, "List symbol uses with the installed language server. Name the symbol, or give path and line to pick the one on that line. Without a server it lists callers from the static code graph.")},
	{name: CodeImplementationsTool, label: CodeImplementationsLabel, parallel: true, schema: LocateSchema, run: Semantic.implementations, description: prompt.New(sourcePrefix+CodeImplementationsTool, "Ask the language server for implementations of a symbol. Name the symbol, or give path and line.")},
	{name: CodeDiagnosticsTool, label: CodeDiagnosticsLabel, parallel: true, schema: DiagnosticsSchema, run: Semantic.diagnostics, description: prompt.New(sourcePrefix+CodeDiagnosticsTool, "Report diagnostics from installed language servers for the requested files. It does not replace a build or test run.")},
	{name: CodeRenameTool, label: CodeRenameLabel, schema: RenameSchema, run: Semantic.rename, description: prompt.New(sourcePrefix+CodeRenameTool, "Use newName to rename a symbol with its language server, or destination to move a Go function, method or single type to another existing file in its package. A destination in another package of the workspace moves a function, or a type with its methods, and updates every file that uses it. The preview says why when that would break the code, as an import cycle would. Call it with mode preview, read the diff, then call it with mode apply and the same other arguments. Apply writes all files or none, and only where you may edit. Run a project check after applying.")},
}

func SemanticNames() []string {
	names := make([]string, 0, len(semanticDefinitions))
	for _, def := range semanticDefinitions {
		names = append(names, def.name)
	}
	return names
}

func SemanticSpecs() []adapter.ToolSpec {
	specs := make([]adapter.ToolSpec, 0, len(semanticDefinitions))
	for _, def := range semanticDefinitions {
		mode := adapter.ExecutionSequential
		if def.parallel {
			mode = adapter.ExecutionParallel
		}
		specs = append(specs, adapter.ToolSpec{Name: def.name, Label: def.label, ExecutionMode: mode, Description: def.description.Text(), Parameters: json.RawMessage(def.schema)})
	}
	return specs
}

func (s Semantic) LoopTools(cwd string) []toolloop.Tool {
	if !s.Enabled() {
		return nil
	}
	tools := make([]toolloop.Tool, 0, len(semanticDefinitions))
	for _, def := range semanticDefinitions {
		tool := toolloop.Tool{
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				return def.run(s, ctx, cwd, graph.Options{Env: s.Env}, args)
			},
		}
		tool.Name, tool.Parallel = def.name, def.parallel
		tool.Description, tool.Parameters = def.description.Text(), json.RawMessage(def.schema)
		tools = append(tools, tool)
	}
	return tools
}

func (s Semantic) Run(ctx context.Context, name, cwd string, opts graph.Options, raw json.RawMessage) (string, error) {
	for _, def := range semanticDefinitions {
		if def.name == name && s.Enabled() {
			return def.run(s, ctx, cwd, opts, raw)
		}
	}
	return "", fmt.Errorf("codegraph: unknown tool %q", name)
}

func (s Semantic) command(ctx context.Context, root string, paths []string) (lsp.Command, error) {
	languageServerArgv := lsp.Server(paths[0])
	if len(languageServerArgv) == 0 {
		return lsp.Command{}, fmt.Errorf("%w: no server for %s", lsp.ErrUnavailable, paths[0])
	}
	if err := guard.Allow(ctx, root, "", shell.Sh, strings.Join(languageServerArgv, " "), s.Approve); err != nil {
		return lsp.Command{}, err
	}
	argv, err := sandbox.CommandArgs(ctx, root, languageServerArgv)
	if err != nil {
		return lsp.Command{}, err
	}
	return lsp.Command{Root: root, Documents: paths, Argv: argv, Env: s.Env}, nil
}

func (s Semantic) within(root, path string) (string, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	resolved, err := fspath.ResolveExisting(path)
	if err != nil {
		return "", err
	}
	allowed := func(dir string) bool { return fspath.Within(fspath.ResolveLenient(dir), resolved) }
	if !allowed(root) && !slices.ContainsFunc(s.AddDirs, allowed) {
		return "", fmt.Errorf("%w: %s", ErrSemanticOutside, path)
	}
	return resolved, nil
}

func shownPath(root, path string) string {
	if !fspath.Within(root, path) {
		return path
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(rel)
}

type symbolTarget struct {
	Symbol string `json:"symbol"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
}

type located struct {
	root string
	at   lsp.Position
}

func (s Semantic) locate(ctx context.Context, cwd string, opts graph.Options, target symbolTarget) (located, error) {
	root, err := fspath.ResolveExisting(cwd)
	if err != nil {
		return located{}, err
	}
	name := target.Symbol[strings.LastIndexAny(target.Symbol, ".:")+1:]
	path, first, last := target.Path, target.Line, target.Line
	if path == "" {
		g, err := graph.Build(ctx, root, opts)
		if err != nil {
			return located{}, err
		}
		decl, err := g.Definition(target.Symbol)
		if err != nil {
			return located{}, err
		}
		path, first, last, name = decl.File, decl.Line, decl.EndLine, decl.Name
	} else if first < 1 {
		return located{}, ErrSemanticLine
	}
	resolved, err := s.within(root, path)
	if err != nil {
		return located{}, err
	}
	content, err := os.ReadFile(resolved)
	if err != nil {
		return located{}, err
	}
	number := 0
	for line := range strings.SplitSeq(borrow.View(content), "\n") {
		number++
		if number < first || number > last {
			continue
		}
		if at := identifierAt(line, name); at >= 0 {
			return located{root: root, at: lsp.Position{Path: resolved, Point: lsp.Point{Line: number - 1, Character: lsp.Columns(line[:at])}}}, nil
		}
	}
	return located{}, fmt.Errorf("%w: %s", ErrSemanticSymbol, name)
}

func identifierAt(line, name string) int {
	part := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	for from := 0; name != ""; {
		found := strings.Index(line[from:], name)
		if found < 0 {
			break
		}
		start := from + found
		before, _ := utf8.DecodeLastRuneInString(line[:start])
		after, _ := utf8.DecodeRuneInString(line[start+len(name):])
		if !part(before) && !part(after) {
			return start
		}
		from = start + len(name)
	}
	return -1
}

type locationQuery func(*lsp.Service, context.Context, lsp.Command, lsp.Position) ([]lsp.Location, error)

type staticQuery func(*graph.Graph, string) ([]graph.Decl, error)

func directCallers(g *graph.Graph, symbol string) ([]graph.Decl, error) {
	return g.Callers(symbol, 1)
}

func (s Semantic) references(ctx context.Context, cwd string, opts graph.Options, raw json.RawMessage) (string, error) {
	return s.locations(ctx, cwd, opts, raw, (*lsp.Service).References, directCallers)
}

func (s Semantic) implementations(ctx context.Context, cwd string, opts graph.Options, raw json.RawMessage) (string, error) {
	return s.locations(ctx, cwd, opts, raw, (*lsp.Service).Implementations, func(g *graph.Graph, symbol string) ([]graph.Decl, error) {
		return g.Symbols(symbol[strings.LastIndexByte(symbol, '.')+1:], defaultHits), nil
	})
}

func (s Semantic) locations(ctx context.Context, cwd string, opts graph.Options, raw json.RawMessage, query locationQuery, static staticQuery) (string, error) {
	var target symbolTarget
	if err := toolloop.DecodeArgs(raw, &target); err != nil {
		return "", err
	}
	found, err := s.locate(ctx, cwd, opts, target)
	if err != nil {
		return "", err
	}
	locations, err := askServer(ctx, s, found, func(command lsp.Command) ([]lsp.Location, error) {
		return query(s.server, ctx, command, found.at)
	})
	if errors.Is(err, lsp.ErrUnavailable) {
		return s.staticDecls(ctx, found.root, opts, target.Symbol, err, static)
	}
	if err != nil {
		return "", err
	}
	var out base.TextBuffer
	for _, location := range locations[:min(len(locations), maxLocations)] {
		out.Addf("%s:%d:%d\n", shownPath(found.root, location.Path), location.Line, location.Column)
	}
	out.Addf("[%d of %d locations shown]", min(len(locations), maxLocations), len(locations))
	return out.String(), nil
}

func askServer[T any](ctx context.Context, s Semantic, found located, ask func(lsp.Command) (T, error)) (T, error) {
	var none T
	command, err := s.command(ctx, found.root, []string{found.at.Path})
	if err != nil {
		return none, err
	}
	return ask(command)
}

func (s Semantic) staticDecls(ctx context.Context, root string, opts graph.Options, symbol string, cause error, static staticQuery) (string, error) {
	g, err := graph.Build(ctx, root, opts)
	if err != nil {
		return "", err
	}
	decls, err := static(g, symbol)
	if err != nil && !errors.Is(err, graph.ErrNoCodeMatch) {
		return "", err
	}
	text := fmt.Sprintf(StaticFallbackFmt, cause)
	if len(decls) == 0 {
		return withSummary(text+"\n"+ErrCodeMissing, g), nil
	}
	return withSummary(text+"\n"+graph.FormatDecls(decls), g), nil
}

func (s Semantic) diagnostics(ctx context.Context, cwd string, _ graph.Options, raw json.RawMessage) (string, error) {
	var params struct {
		Paths []string `json:"paths"`
	}
	if err := toolloop.DecodeArgs(raw, &params); err != nil {
		return "", err
	}
	root, err := fspath.ResolveExisting(cwd)
	if err != nil {
		return "", err
	}
	groups := map[string][]string{}
	for _, path := range params.Paths {
		resolved, err := s.within(root, path)
		if err != nil {
			return "", err
		}
		server := strings.Join(lsp.Server(resolved), " ")
		groups[server] = append(groups[server], resolved)
	}
	if len(groups) == 0 || len(params.Paths) > 20 {
		return "", errors.New("expected between 1 and 20 diagnostic paths")
	}
	var out base.TextBuffer
	for _, server := range slices.Sorted(maps.Keys(groups)) {
		paths := groups[server]
		command, err := s.command(ctx, root, paths)
		if err == nil {
			var found []projectcheck.Diagnostic
			found, err = s.server.Diagnostics(ctx, command, paths)
			for _, one := range found {
				out.Addf("%s:%d:%d: %s\n", one.File, one.Line, one.Col, one.Msg)
			}
		}
		if errors.Is(err, lsp.ErrUnavailable) {
			out.Addf("%s: %s\n", shownPath(root, paths[0]), fmt.Sprintf(DiagnosticsUnknown, err))
		} else if err != nil {
			return "", err
		}
	}
	if out.String() == "" {
		return NoDiagnostics, nil
	}
	return out.String(), nil
}
