// Package codegraph is the code graph of a workspace: its declarations, the call edges between them, and searches, impact and outlines over them.
package codegraph

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars/bash"
	"github.com/odvcencio/gotreesitter/grammars/c"
	"github.com/odvcencio/gotreesitter/grammars/c_sharp"
	"github.com/odvcencio/gotreesitter/grammars/cpp"
	"github.com/odvcencio/gotreesitter/grammars/java"
	"github.com/odvcencio/gotreesitter/grammars/javascript"
	"github.com/odvcencio/gotreesitter/grammars/kotlin"
	"github.com/odvcencio/gotreesitter/grammars/php"
	"github.com/odvcencio/gotreesitter/grammars/python"
	"github.com/odvcencio/gotreesitter/grammars/ruby"
	grammarruntime "github.com/odvcencio/gotreesitter/grammars/runtime"
	"github.com/odvcencio/gotreesitter/grammars/rust"
	"github.com/odvcencio/gotreesitter/grammars/tsx"
	"github.com/odvcencio/gotreesitter/grammars/typescript"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	EdgeExact     = "exact"
	EdgeHeuristic = "heuristic"

	DeclFunc   = "func"
	DeclMethod = "method"
	DeclType   = "type"

	MaxGraphDepth = 5
)

var (
	ErrNoCodeMatch = errors.New("codegraph: no declaration matches")
	ErrAmbiguous   = errors.New("codegraph: the symbol is ambiguous")
	ErrBadRoot     = errors.New("codegraph: the workspace root is required")
)

type Decl struct {
	ID      string
	Pkg     string
	PkgName string
	Name    string
	Recv    string
	Kind    string
	File    string
	Line    int
	EndLine int
	Test    bool
}

type Edge struct {
	From  string
	To    string
	Label string
}

type Graph struct {
	Root    string
	Decls   []Decl
	Edges   []Edge
	Imports map[string]map[string]string
	Precise bool

	byID       map[string]int
	byName     map[string][]int
	byFile     map[string][]int
	byQualName map[string][]int
	qualifiers map[string]bool
	byQual     map[string]map[string]bool
	out        map[string][]int
	in         map[string][]int
}

func (g *Graph) indexDecls(qualified []qualifiedName) {
	g.byID = make(map[string]int, len(g.Decls))
	g.byName = make(map[string][]int, len(g.Decls))
	g.byFile = make(map[string][]int, len(g.Decls))
	g.byQualName = make(map[string][]int, len(g.Decls))
	g.qualifiers = make(map[string]bool, len(g.Decls))
	g.byQual = make(map[string]map[string]bool, len(g.Decls))
	addQualified := func(qual, name string, pkg bool) {
		if qual == "" || name == "" {
			return
		}
		g.qualifiers[qual] = true
		names := g.byQual[qual]
		if names == nil {
			names = map[string]bool{}
			g.byQual[qual] = names
		}
		names[name] = true
		if !pkg {
			return
		}
		base := strings.TrimSuffix(qual, "_test")
		if base == qual {
			return
		}
		g.qualifiers[base] = true
		baseNames := g.byQual[base]
		if baseNames == nil {
			baseNames = map[string]bool{}
			g.byQual[base] = baseNames
		}
		baseNames[name] = true
	}
	for i, decl := range g.Decls {
		if _, ok := g.byID[decl.ID]; !ok {
			g.byID[decl.ID] = i
		}
		name := strings.ToLower(decl.Name)
		g.byName[name] = append(g.byName[name], i)
		g.byFile[decl.File] = append(g.byFile[decl.File], i)
		if !strings.HasSuffix(decl.File, ".go") && decl.Name != "" {
			if decl.Recv != "" {
				key := decl.Recv + "." + decl.Name
				g.byQualName[key] = append(g.byQualName[key], i)
			}
			if decl.PkgName != "" {
				key := decl.PkgName + "." + decl.Name
				g.byQualName[key] = append(g.byQualName[key], i)
				if decl.Recv != "" {
					nested := decl.PkgName + "." + decl.Recv + "." + decl.Name
					g.byQualName[nested] = append(g.byQualName[nested], i)
				}
			}
		}
		if decl.PkgName != "" {
			addQualified(decl.PkgName, decl.Name, true)
		}
		if decl.Recv != "" {
			addQualified(decl.Recv, decl.Name, false)
		}
		if decl.Kind == DeclType {
			g.qualifiers[decl.Name] = true
		}
	}
	for _, entry := range qualified {
		addQualified(entry.qual, entry.name, entry.pkg)
	}
}

func (g *Graph) HasQualifier(qual string) bool {
	return g.qualifiers[strings.TrimSpace(qual)]
}

func (g *Graph) HasQualified(qual, name string) bool {
	return g.byQual[strings.TrimSpace(qual)][strings.TrimSpace(name)]
}

func (g *Graph) indexEdges() {
	g.out = make(map[string][]int, len(g.Decls))
	g.in = make(map[string][]int, len(g.Decls))
	for _, edge := range g.Edges {
		from, ok := g.byID[edge.From]
		if !ok {
			continue
		}
		to, ok := g.byID[edge.To]
		if !ok {
			continue
		}
		g.out[edge.From] = append(g.out[edge.From], to)
		g.in[edge.To] = append(g.in[edge.To], from)
	}
}

type edgeKey struct {
	from, to int
	label    uint8
}

const (
	edgeLabelExact uint8 = iota
	edgeLabelHeuristic
)

func edgeLabelName(label uint8) string {
	if label == edgeLabelExact {
		return EdgeExact
	}
	return EdgeHeuristic
}

type edgeCollector struct {
	seen  map[edgeKey]struct{}
	edges []edgeKey
}

func (c *edgeCollector) add(from, to int, label uint8) {
	key := edgeKey{from: from, to: to, label: label}
	if c.seen == nil {
		c.seen = map[edgeKey]struct{}{}
	}
	if _, ok := c.seen[key]; ok {
		return
	}
	c.seen[key] = struct{}{}
	c.edges = append(c.edges, key)
}

func (c *edgeCollector) materialize(decls []Decl) []Edge {
	edges := make([]Edge, 0, len(c.edges))
	for _, key := range c.edges {
		edges = append(edges, Edge{From: decls[key.from].ID, To: decls[key.to].ID, Label: edgeLabelName(key.label)})
	}
	return edges
}

func (g *Graph) sort() {
	sort.SliceStable(g.Decls, func(i, j int) bool {
		left, right := g.Decls[i], g.Decls[j]
		if left.File != right.File {
			return left.File < right.File
		}
		if left.Line != right.Line {
			return left.Line < right.Line
		}
		if left.Name != right.Name {
			return left.Name < right.Name
		}
		return left.ID < right.ID
	})
	sort.SliceStable(g.Edges, func(i, j int) bool {
		left, right := g.Edges[i], g.Edges[j]
		if left.From != right.From {
			return left.From < right.From
		}
		if left.To != right.To {
			return left.To < right.To
		}
		return left.Label < right.Label
	})
}

func (g *Graph) resolve(sym string) []int {
	sym = strings.TrimSpace(sym)
	sym = strings.TrimPrefix(sym, "./")
	if prefix, name, ok := strings.Cut(sym, ".go:"); ok {
		file := filepath.ToSlash(prefix + ".go")
		var matches []int
		for _, i := range g.resolve(name) {
			path := g.Decls[i].File
			if path == file || !strings.Contains(file, "/") && filepath.Base(path) == file {
				matches = append(matches, i)
			}
		}
		return matches
	}
	sym = normalizeReceiver(sym)
	if sym == "" {
		return nil
	}
	var exact []int
	if idx, ok := g.byID[sym]; ok {
		exact = append(exact, idx)
	}
	pkg, member, qualified := strings.Cut(sym, ".")
	for i, decl := range g.Decls {
		byPackage := qualified && decl.PkgName == pkg && strings.TrimPrefix(decl.ID, decl.Pkg+".") == member
		if !byPackage && decl.ID != sym && !strings.HasSuffix(decl.ID, "."+sym) {
			continue
		}
		if !containsInt(exact, i) {
			exact = append(exact, i)
		}
	}
	for _, i := range g.byQualName[sym] {
		if !containsInt(exact, i) {
			exact = append(exact, i)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return g.byName[strings.ToLower(sym)]
}

func containsInt(values []int, want int) bool {
	return slices.Contains(values, want)
}

func (g *Graph) declsInRange(file string, start, end int) []Decl {
	var out []Decl
	for _, idx := range g.byFile[file] {
		decl := g.Decls[idx]
		if decl.Line <= end && decl.EndLine >= start {
			out = append(out, decl)
		}
	}
	if len(out) > 0 || start <= 0 {
		return out
	}
	file = strings.TrimPrefix(file, "./")
	var nearest Decl
	found := false
	for _, idx := range g.byFile[file] {
		decl := g.Decls[idx]
		if decl.Line > start {
			continue
		}
		if !found || decl.Line > nearest.Line {
			nearest = decl
			found = true
		}
	}
	if found {
		out = append(out, nearest)
	}
	return out
}

type OutlineGroup struct {
	File  string
	Decls []Decl
}

func (g *Graph) FileDecls(rel string) []Decl {
	key := filepath.ToSlash(filepath.Clean(rel))
	indices := g.byFile[key]
	decls := make([]Decl, 0, len(indices))
	for _, idx := range indices {
		if idx < 0 || idx >= len(g.Decls) {
			continue
		}
		decls = append(decls, g.Decls[idx])
	}
	sort.Slice(decls, func(i, j int) bool {
		if decls[i].Line != decls[j].Line {
			return decls[i].Line < decls[j].Line
		}
		return decls[i].ID < decls[j].ID
	})
	return decls
}

func (g *Graph) OutlineFiles(prefix string) []string {
	clean := filepath.ToSlash(filepath.Clean(prefix))
	if clean == "." {
		clean = ""
	}
	files := make([]string, 0, len(g.byFile))
	for file := range g.byFile {
		if clean == "" || file == clean || strings.HasPrefix(file, clean+"/") {
			files = append(files, file)
		}
	}
	sort.Strings(files)
	return files
}

func FormatOutline(groups []OutlineGroup, shown, total int) string {
	lines := make([]string, 0, len(groups))
	for _, group := range groups {
		lines = append(lines, group.File)
		for _, decl := range group.Decls {
			name := decl.Name
			if decl.Recv != "" {
				name = decl.Recv + "." + name
			}
			lines = append(lines, fmt.Sprintf("  L%d-%d %s %s", decl.Line, decl.EndLine, decl.Kind, name))
		}
	}
	lines = append(lines, fmt.Sprintf("[%d of %d symbols shown]", shown, total))
	return strings.Join(lines, "\n")
}

//go:embed queries/*.scm
var queryFiles embed.FS

type language struct {
	name       string
	family     string
	queryFile  string
	load       func() *gotreesitter.Language
	containers map[string]bool
	functions  map[string]bool
	pkgNodes   map[string]bool
	pinned     bool
}

type grammar struct {
	lang    *language
	binding *gotreesitter.Language
	query   *gotreesitter.Query
}

type tsDecl struct {
	name      string
	kind      string
	container string
	pkgName   string
	startLine int
	startCol  int
	endLine   int
	marked    bool
}

type declKey struct {
	row  int
	col  int
	kind string
}

type scope struct {
	name       string
	start      int
	end        int
	fileScoped bool
}

type tsRef struct {
	name     string
	receiver string
	line     int
}

type tsResult struct {
	decls []tsDecl
	refs  []tsRef
}

var tsLanguages = []*language{
	{name: "python", family: "python", queryFile: "python", load: python.Language,
		containers: map[string]bool{"class_definition": true},
		functions:  map[string]bool{"function_definition": true}},
	{name: "javascript", family: "ecmascript", queryFile: "javascript", load: javascript.Language,
		containers: map[string]bool{"class_declaration": true, "class": true},
		functions: map[string]bool{
			"function_declaration": true, "method_definition": true, "arrow_function": true,
			"function_expression": true, "function": true, "generator_function": true,
			"generator_function_declaration": true,
		}},
	{name: "typescript", family: "ecmascript", queryFile: "typescript", load: typescript.Language,
		containers: map[string]bool{"class_declaration": true, "class": true},
		functions: map[string]bool{
			"function_declaration": true, "method_definition": true, "arrow_function": true,
			"function_expression": true, "function": true, "generator_function": true,
			"generator_function_declaration": true,
		}},
	{name: "tsx", family: "ecmascript", queryFile: "tsx", load: tsx.Language,
		containers: map[string]bool{"class_declaration": true, "class": true},
		functions: map[string]bool{
			"function_declaration": true, "method_definition": true, "arrow_function": true,
			"function_expression": true, "function": true, "generator_function": true,
			"generator_function_declaration": true,
		}},
	{name: "rust", family: "rust", queryFile: "rust", load: rust.Language,
		containers: map[string]bool{"impl_item": true, "trait_item": true, "struct_item": true},
		functions:  map[string]bool{"function_item": true, "closure_expression": true}},
	{name: "bash", family: "bash", queryFile: "bash", load: bash.Language,
		functions: map[string]bool{"function_definition": true, "function": true}},
	{name: "java", family: "jvm", queryFile: "java", load: java.Language,
		containers: map[string]bool{"class_declaration": true, "interface_declaration": true, "enum_declaration": true},
		functions:  map[string]bool{"method_declaration": true, "constructor_declaration": true, "lambda_expression": true},
		pkgNodes:   map[string]bool{"package_declaration": true}},
	{name: "kotlin", family: "jvm", queryFile: "kotlin", load: kotlin.Language,
		containers: map[string]bool{"class_declaration": true, "object_declaration": true},
		functions:  map[string]bool{"function_declaration": true, "anonymous_function": true, "lambda_literal": true},
		pkgNodes:   map[string]bool{"package_header": true}},
	{name: "c", family: "c-family", queryFile: "c", load: c.Language,
		functions: map[string]bool{"function_definition": true}},
	{name: "cpp", family: "c-family", queryFile: "cpp", load: cpp.Language,
		containers: map[string]bool{"class_specifier": true, "struct_specifier": true},
		functions:  map[string]bool{"function_definition": true, "lambda_expression": true}},
	{name: "ruby", family: "ruby", queryFile: "ruby", load: ruby.Language,
		containers: map[string]bool{"class": true, "module": true},
		functions:  map[string]bool{"method": true, "singleton_method": true, "block": true, "lambda": true}},
	{name: "php", family: "php", queryFile: "php", load: php.Language,
		containers: map[string]bool{"class_declaration": true, "interface_declaration": true, "trait_declaration": true},
		functions: map[string]bool{
			"function_definition": true, "method_declaration": true,
			"anonymous_function": true, "arrow_function": true,
		},
		pkgNodes: map[string]bool{"namespace_definition": true}},
	{name: "c_sharp", family: "c_sharp", queryFile: "c_sharp", load: c_sharp.Language,
		containers: map[string]bool{"class_declaration": true, "struct_declaration": true, "interface_declaration": true, "record_declaration": true},
		functions: map[string]bool{
			"method_declaration": true, "local_function_statement": true,
			"lambda_expression": true, "anonymous_method_expression": true,
		},
		pkgNodes: map[string]bool{"namespace_declaration": true, "file_scoped_namespace_declaration": true}},
}

var tsExtensions = map[string]*language{}

func init() {
	bind := func(exts []string, lang *language) {
		for _, ext := range exts {
			tsExtensions[ext] = lang
		}
	}
	bind([]string{".py"}, tsLanguages[0])
	bind([]string{".js", ".jsx", ".mjs", ".cjs"}, tsLanguages[1])
	bind([]string{".ts"}, tsLanguages[2])
	bind([]string{".tsx"}, tsLanguages[3])
	bind([]string{".rs"}, tsLanguages[4])
	bind([]string{".sh", ".bash"}, tsLanguages[5])
	tsLanguages[6].pinned = true
	bind([]string{".java"}, tsLanguages[6])
	bind([]string{".kt"}, tsLanguages[7])
	tsLanguages[8].pinned = true
	tsLanguages[9].pinned = true
	bind([]string{".c", ".h"}, tsLanguages[8])
	bind([]string{".cc", ".cpp", ".cxx", ".hpp"}, tsLanguages[9])
	bind([]string{".rb"}, tsLanguages[10])
	bind([]string{".php"}, tsLanguages[11])
	bind([]string{".cs"}, tsLanguages[12])
}

var tsIdentifierTypes = map[string]bool{
	"identifier":           true,
	"type_identifier":      true,
	"simple_identifier":    true,
	"constant":             true,
	"name":                 true,
	"property_identifier":  true,
	"field_identifier":     true,
	"namespace_identifier": true,
}

var tsTestExtensions = map[string]bool{
	".js": true, ".jsx": true, ".mjs": true, ".cjs": true, ".ts": true, ".tsx": true,
}

func languageFor(rel string) (*language, bool) {
	lang, ok := tsExtensions[filepath.Ext(rel)]
	return lang, ok
}

func familyOf(name string) string {
	for _, lang := range tsLanguages {
		if lang.name == name {
			return lang.family
		}
	}
	return ""
}

func (l *language) open() (*grammar, error) {
	binding := l.load()
	if binding == nil {
		return nil, fmt.Errorf("codegraph: grammar %s is unavailable", l.name)
	}
	g := &grammar{lang: l, binding: binding}
	data, readErr := queryFiles.ReadFile("queries/" + l.queryFile + ".scm")
	if readErr != nil {
		g.close()
		return nil, fmt.Errorf("codegraph: query %s: %w", l.name, readErr)
	}
	query, queryErr := gotreesitter.NewQuery(string(data), binding)
	if queryErr != nil {
		g.close()
		return nil, fmt.Errorf("codegraph: query %s: %w", l.name, queryErr)
	}
	g.query = query
	return g, nil
}

func (g *grammar) close() {
	if g == nil || g.binding == nil {
		return
	}
	if !g.lang.pinned {
		grammarruntime.UnloadEmbeddedLanguage(g.lang.name + ".bin")
	}
	g.binding = nil
	g.query = nil
	g.lang = nil
}

func nodeBytes(node *gotreesitter.Node, src []byte) []byte {
	if node == nil {
		return nil
	}
	start := int(node.StartByte())
	end := int(node.EndByte())
	if end < start || start > len(src) || end > len(src) {
		return nil
	}
	return src[start:end]
}

func parseSource(ctx context.Context, lang *language, g *grammar, rel string, src []byte) (res tsResult, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			res = tsResult{}
			err = fmt.Errorf("codegraph: parse %s: %v", rel, recovered)
		}
	}()
	if ctx != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return tsResult{}, ctxErr
		}
	}
	if g == nil || g.binding == nil || g.query == nil {
		return tsResult{}, fmt.Errorf("codegraph: grammar %s is unavailable", lang.name)
	}
	binding, query := g.binding, g.query
	parser := gotreesitter.NewParser(binding)
	tree, parseErr := parser.Parse(src)
	if parseErr != nil {
		return tsResult{}, parseErr
	}
	defer tree.Release()
	var decls []tsDecl
	var refs []tsRef
	var scopes []scope
	var starts []int
	seen := map[declKey]bool{}
	cursor := query.Exec(tree.RootNode(), binding, src)
	for {
		match, ok := cursor.NextMatch()
		if !ok {
			break
		}
		var kind string
		var name string
		var node *gotreesitter.Node
		nameRow := 0
		for _, capture := range match.Captures {
			switch {
			case strings.HasPrefix(capture.Name, "definition."):
				kind = strings.TrimPrefix(capture.Name, "definition.")
				node = capture.Node
			case capture.Name == "name":
				name = string(bytes.TrimSpace(nodeBytes(capture.Node, src)))
				nameRow = int(capture.Node.StartPoint().Row) + 1
			case capture.Name == "reference.call":
				text := bytes.TrimSpace(nodeBytes(capture.Node, src))
				if len(text) == 0 {
					continue
				}
				refs = append(refs, tsRef{
					name:     string(text),
					receiver: callReceiver(binding, capture.Node, src),
					line:     int(capture.Node.StartPoint().Row) + 1,
				})
			}
		}
		if node == nil || kind == "" {
			continue
		}
		if lang.pkgNodes[node.Type(binding)] {
			fileScoped := lang.name == "java" || lang.name == "kotlin"
			if !fileScoped && node.ChildByFieldName("body", binding) == nil && bytes.IndexByte(nodeBytes(node, src), '{') < 0 {
				fileScoped = true
			}
			scopes = append(scopes, scope{
				name:       packageName(lang.name, nodeBytes(node, src)),
				start:      int(node.StartPoint().Row) + 1,
				end:        int(node.EndPoint().Row) + 1,
				fileScoped: fileScoped,
			})
			continue
		}
		if name == "" {
			continue
		}
		start := int(node.StartPoint().Row) + 1
		col := int(node.StartPoint().Column) + 1
		key := declKey{row: start, col: col, kind: kind}
		if seen[key] {
			continue
		}
		seen[key] = true
		declKind, container := classify(lang, binding, node, kind, src)
		decl := tsDecl{
			name:      name,
			kind:      declKind,
			container: container,
			startLine: start,
			startCol:  col,
			endLine:   int(node.EndPoint().Row) + 1,
		}
		if declKind == DeclFunc || declKind == DeclMethod {
			if _, ok := testMarkPatterns[lang.family]; ok {
				if starts == nil {
					starts = lineStarts(src)
				}
				decl.marked = testMarked(lang.family, src, starts, start, nameRow)
			}
		}
		decls = append(decls, decl)
	}
	sort.SliceStable(scopes, func(i, j int) bool {
		return scopes[i].start < scopes[j].start
	})
	for i := range scopes {
		if !scopes[i].fileScoped {
			continue
		}
		if lang.name == "php" && i+1 < len(scopes) {
			scopes[i].end = scopes[i+1].start - 1
			continue
		}
		scopes[i].end = math.MaxInt
	}
	for i := range decls {
		var parts []string
		for _, sc := range scopes {
			if sc.name == "" || decls[i].startLine < sc.start || decls[i].startLine > sc.end {
				continue
			}
			parts = append(parts, sc.name)
		}
		decls[i].pkgName = strings.Join(parts, ".")
	}
	sort.SliceStable(decls, func(i, j int) bool {
		if decls[i].startLine != decls[j].startLine {
			return decls[i].startLine < decls[j].startLine
		}
		return decls[i].startCol < decls[j].startCol
	})
	return tsResult{decls: decls, refs: refs}, nil
}

var receiverFields = []string{"object", "value", "receiver", "scope", "path", "argument", "expression", "operand"}

func callReceiver(binding *gotreesitter.Language, ref *gotreesitter.Node, src []byte) string {
	parent := ref.Parent()
	if parent == nil {
		return ""
	}
	if receiver := receiverInNode(binding, parent, ref, src); len(receiver) > 0 {
		return string(receiver)
	}
	if !strings.HasSuffix(parent.Type(binding), "_suffix") {
		return ""
	}
	grand := parent.Parent()
	if grand == nil {
		return ""
	}
	return string(receiverInNode(binding, grand, parent, src))
}

func receiverInNode(binding *gotreesitter.Language, node, ref *gotreesitter.Node, src []byte) []byte {
	for _, field := range receiverFields {
		child := node.ChildByFieldName(field, binding)
		if child == nil || sameSpan(child, ref) {
			continue
		}
		if text := normalizeReceiverBytes(nodeBytes(child, src)); len(text) > 0 {
			return text
		}
	}
	var candidate []byte
	for i := 0; i < node.ChildCount(); i++ {
		child := node.Child(i)
		if child == nil {
			continue
		}
		if sameSpan(child, ref) {
			break
		}
		if text := normalizeReceiverBytes(nodeBytes(child, src)); len(text) > 0 && hasIdentifierChar(text) {
			candidate = text
		}
	}
	return candidate
}

func sameSpan(left, right *gotreesitter.Node) bool {
	return left.StartPoint() == right.StartPoint() && left.EndPoint() == right.EndPoint()
}

func normalizeReceiver(text string) string {
	text = strings.TrimSpace(text)
	text = strings.ReplaceAll(text, "::", ".")
	text = strings.ReplaceAll(text, "->", ".")
	text = strings.ReplaceAll(text, "\\", ".")
	return text
}

func normalizeReceiverBytes(text []byte) []byte {
	text = bytes.TrimSpace(text)
	needsReplace := false
	for i := 0; i < len(text); i++ {
		if text[i] == ':' && i+1 < len(text) && text[i+1] == ':' {
			needsReplace = true
			break
		}
		if text[i] == '-' && i+1 < len(text) && text[i+1] == '>' {
			needsReplace = true
			break
		}
		if text[i] == '\\' {
			needsReplace = true
			break
		}
	}
	if !needsReplace {
		return text
	}
	out := make([]byte, 0, len(text))
	for i := 0; i < len(text); {
		if text[i] == ':' && i+1 < len(text) && text[i+1] == ':' {
			out = append(out, '.')
			i += 2
			continue
		}
		if text[i] == '-' && i+1 < len(text) && text[i+1] == '>' {
			out = append(out, '.')
			i += 2
			continue
		}
		if text[i] == '\\' {
			out = append(out, '.')
			i++
			continue
		}
		out = append(out, text[i])
		i++
	}
	return out
}

func hasIdentifierChar(text []byte) bool {
	for _, b := range text {
		if b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') {
			return true
		}
	}
	return false
}

func classify(lang *language, binding *gotreesitter.Language, node *gotreesitter.Node, kind string, src []byte) (string, string) {
	if kind == "function" || kind == "method" {
		if container, ok := containerOf(lang, binding, node, src); ok {
			return DeclMethod, container
		}
		return DeclFunc, ""
	}
	return DeclType, ""
}

func containerOf(lang *language, binding *gotreesitter.Language, node *gotreesitter.Node, src []byte) (string, bool) {
	for parent := node.Parent(); parent != nil; parent = parent.Parent() {
		kind := parent.Type(binding)
		if lang.functions[kind] {
			return "", false
		}
		if !lang.containers[kind] {
			continue
		}
		if name := nodeName(binding, parent, src); name != "" {
			return name, true
		}
	}
	return "", false
}

func nodeName(binding *gotreesitter.Language, node *gotreesitter.Node, src []byte) string {
	for _, field := range []string{"name", "type"} {
		child := node.ChildByFieldName(field, binding)
		if child == nil {
			continue
		}
		if text := bytes.TrimSpace(nodeBytes(child, src)); len(text) > 0 {
			return string(text)
		}
	}
	for i := 0; i < node.ChildCount(); i++ {
		child := node.Child(i)
		if child == nil || !tsIdentifierTypes[child.Type(binding)] {
			continue
		}
		if text := bytes.TrimSpace(nodeBytes(child, src)); len(text) > 0 {
			return string(text)
		}
	}
	return ""
}

func packageName(name string, text []byte) string {
	text = bytes.TrimSpace(text)
	switch name {
	case "java", "kotlin":
		text = bytes.TrimPrefix(text, []byte("package"))
	default:
		text = bytes.TrimPrefix(text, []byte("namespace"))
	}
	if index := bytes.IndexAny(text, "{;"); index >= 0 {
		text = text[:index]
	}
	fields := bytes.Fields(text)
	if len(fields) == 0 {
		return ""
	}
	return string(fields[0])
}

func isTestDecl(rel, name, lang string, marked bool) bool {
	if marked || strings.HasPrefix(name, "Test") || strings.HasPrefix(name, "test_") {
		return true
	}
	ext := strings.ToLower(filepath.Ext(rel))
	if tsTestExtensions[ext] {
		base := strings.ToLower(filepath.Base(rel))
		if strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") {
			return true
		}
	}
	switch lang {
	case "python":
		return strings.HasPrefix(name, "test") || strings.HasPrefix(name, "Test")
	case "ruby":
		return strings.HasSuffix(rel, "_spec.rb") || strings.HasSuffix(rel, "_test.rb")
	case "php":
		if strings.HasPrefix(name, "test") {
			return true
		}
		return strings.HasSuffix(rel, "Test.php")
	}
	return false
}

var testMarkPatterns = map[string]func() *regexp.Regexp{
	"jvm":     base.LazyRegexp(`@(Test|ParameterizedTest|RepeatedTest|TestFactory)\b`),
	"c_sharp": base.LazyRegexp(`\[(?:[\w.]*\.)?(Test|Fact|Theory|TestMethod|TestCase)\b`),
	"rust":    base.LazyRegexp(`#\[(?:[\w:]*::)?test\]`),
	"php":     base.LazyRegexp(`#\[Test\]|@test\b`),
}

func testMarked(family string, src []byte, starts []int, startRow, nameRow int) bool {
	pattern, ok := testMarkPatterns[family]
	if !ok {
		return false
	}
	if startRow < 1 {
		startRow = 1
	}
	if nameRow < startRow {
		nameRow = startRow
	}
	first := startRow - 1
	for first > 0 {
		text := bytes.TrimSpace(lineAt(src, starts, first-1))
		if !bytes.HasPrefix(text, []byte("@")) && !bytes.HasPrefix(text, []byte("[")) && !bytes.HasPrefix(text, []byte("#[")) {
			break
		}
		first--
	}
	last := nameRow - 1
	if last >= len(starts) {
		last = len(starts) - 1
	}
	if first > last {
		return false
	}
	for i := first; i <= last; i++ {
		if pattern().Match(lineAt(src, starts, i)) {
			return true
		}
	}
	return false
}

func lineStarts(src []byte) []int {
	starts := []int{0}
	for i, b := range src {
		if b == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func lineAt(src []byte, starts []int, index int) []byte {
	if index < 0 || index >= len(starts) {
		return nil
	}
	start := starts[index]
	end := len(src)
	if index+1 < len(starts) {
		end = starts[index+1] - 1
	}
	return src[start:end]
}

func declsFromTS(rel, lang string, decls []tsDecl) []Decl {
	dir := filepath.ToSlash(filepath.Dir(rel))
	if dir == "." {
		dir = ""
	}
	out := make([]Decl, 0, len(decls))
	used := map[int]bool{}
	for _, decl := range decls {
		id := rel + ":" + strconv.Itoa(decl.startLine)
		if used[decl.startLine] {
			id = rel + ":" + strconv.Itoa(decl.startLine) + ":" + strconv.Itoa(decl.startCol)
		} else {
			used[decl.startLine] = true
		}
		out = append(out, Decl{
			ID:      id,
			Pkg:     dir,
			PkgName: decl.pkgName,
			Name:    decl.name,
			Recv:    decl.container,
			Kind:    decl.kind,
			File:    rel,
			Line:    decl.startLine,
			EndLine: decl.endLine,
			Test:    isTestDecl(rel, decl.name, lang, decl.marked),
		})
	}
	return out
}
