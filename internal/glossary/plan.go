package glossary

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Request is a change of terms.
type Request struct {
	Root string
	Env  []string
	// Swaps are the terms to replace. With more than one for the same words,
	// as when a term is split, Choose says which holds for a name.
	Swaps []Swap
	// Scope limits it to names that files of these globs declare.
	Scope []string
	// Choose picks the swap for each name, or Keep. Nil takes the longest.
	Choose func(ctx context.Context, names []Name) ([]int, error)
	// ChooseText does the same for lines of comments and documents in which
	// a term stands by itself. Nil leaves them.
	ChooseText func(ctx context.Context, lines []Text) ([]int, error)
	// Foreign reads files of other languages; nil leaves them out.
	Foreign Reader
	// Registry is the glossary after the change, written with the rest.
	Registry *Glossary
}

// Keep is the choice to leave a name as it is.
const Keep = -1

// Name is a name of the code that has a term in it.
type Name struct {
	Name, Kind string // Kind is type, func, method, field, var, const, label or import
	File       string // of its first declaration
	Line       int
	Source     string // that line
	Uses       int
	swaps      []int
	key        string
}

// Key is what a decision is made for: the name with its kind and, but for a
// method, the folder that declares it.
func (n Name) Key() string { return n.key }

// Text is a line of a comment or document.
type Text struct {
	File   string
	Line   int
	Source string
}

// Change is a file before and after.
type Change struct {
	File          string
	Before, After []byte
	New           bool
}

// Plan is what a request would do. Nothing is written yet.
type Plan struct {
	Root    string
	Changes []Change
	// Names are the names that change, each with its new one.
	Names map[string]string
	// Kept are names that have the term and stay, with why.
	Kept map[string]string
	// Conflicts are why it cannot be done: errors the result would have, and
	// names that would come to mean something else. With any, Apply refuses.
	Conflicts []string
	// Review is for a person or a model to look at: strings, tags, and files
	// that are named after the term. They are never changed here.
	Review []string
	// Foreign are the changes in other languages, which nothing checks, with
	// their names. They are not among Changes; AddForeign puts them there.
	Foreign      []Change
	ForeignNames map[string]string
	// Uses and Lines count the identifiers and the lines of text changed.
	Uses, Lines int
}

const (
	whyOutside   = "declared outside of this project"
	whyInterface = "a method that an interface outside of this project asks for"
	whyGenerated = "used by generated code; change what it is generated from"
	whyScope     = "outside of the scope"
	elsewhere    = " elsewhere"
	inFolder     = " in "
)

// SomethingElse is why a name stays that Choose decided to keep.
const SomethingElse = "means something else"

// nameIn is the name in a key of Names or Kept.
func nameIn(key string) string {
	_, name, _ := strings.Cut(key, " ")
	name, _, _ = strings.Cut(name, " ")
	return name
}

type edit struct {
	start, end int
	text       string
}

// ErrNothing says no name or text has the term.
var ErrNothing = errors.New("glossary: nothing in the project uses the term")

// Make works a request out, and checks the result without writing anything.
func Make(ctx context.Context, req Request) (*Plan, error) {
	root, err := filepath.EvalSymlinks(req.Root)
	if err != nil {
		return nil, err
	}
	s, err := readGo(root)
	if err != nil {
		return nil, err
	}
	plan := &Plan{Root: root, Names: map[string]string{}, Kept: map[string]string{}}
	var before []*view
	edits := map[string]map[int]edit{}
	if len(s.files) > 0 && len(s.modules) > 0 {
		if before, err = s.load(ctx, req.Env, nil); err != nil {
			return nil, err
		}
		if err := s.names(ctx, req, before, plan, edits); err != nil {
			return nil, err
		}
	}
	after := map[string][]byte{}
	for file, list := range edits {
		after[file] = apply(s.files[file], slices.Collect(maps.Values(list)))
	}
	texts, err := s.texts(ctx, req, plan, after)
	if err != nil {
		return nil, err
	}
	for file, data := range after {
		old := s.files[file]
		// What gofmt lined up stays lined up; what it did not stays so too.
		if formatted, err := format.Source(old); err == nil && string(formatted) == string(old) {
			if formatted, err = format.Source(data); err == nil {
				after[file] = formatted
			}
		}
		if string(old) != string(after[file]) {
			plan.Changes = append(plan.Changes, Change{File: file, Before: old, After: after[file]})
		}
	}
	if len(plan.Names) > 0 {
		views, err := s.load(ctx, req.Env, after)
		if err != nil {
			return nil, err
		}
		plan.Conflicts = s.conflicts(before, views)
	}
	plan.Changes = append(plan.Changes, texts...)
	if req.Foreign != nil {
		var clashes []string
		if plan.Foreign, plan.ForeignNames, clashes, err = s.foreign(req); err != nil {
			return nil, err
		}
		plan.Conflicts = append(plan.Conflicts, clashes...)
	}
	if len(plan.Changes) == 0 && len(plan.Foreign) == 0 {
		return plan, ErrNothing
	}
	if req.Registry != nil {
		change, err := registryChange(root, req.Registry)
		if err != nil {
			return nil, err
		}
		plan.Changes = append(plan.Changes, change)
	}
	slices.SortFunc(plan.Changes, func(a, b Change) int { return strings.Compare(a.File, b.File) })
	slices.Sort(plan.Review)
	plan.Review = slices.Compact(plan.Review)
	return plan, nil
}

func registryChange(root string, g *Glossary) (Change, error) {
	after, err := g.Bytes()
	if err != nil {
		return Change{}, err
	}
	before, err := os.ReadFile(filepath.Join(root, File))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Change{}, err
	}
	return Change{File: File, Before: before, After: after, New: err != nil}, nil
}

func apply(src []byte, edits []edit) []byte {
	slices.SortFunc(edits, func(a, b edit) int { return a.start - b.start })
	out := make([]byte, 0, len(src)+len(src)/32)
	last := 0
	for _, e := range edits {
		out = append(append(out, src[last:e.start]...), e.text...)
		last = e.end
	}
	return append(out, src[last:]...)
}

// subject is what decides the name of an object: an embedded field is called
// after its type.
func subject(object types.Object) types.Object {
	v, ok := object.(*types.Var)
	if !ok || !v.Embedded() {
		return object
	}
	t := v.Type()
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	switch named := t.(type) {
	case *types.Alias:
		return named.Obj()
	case *types.Named:
		return named.Origin().Obj()
	}
	return object
}

func kind(object types.Object) string {
	switch o := object.(type) {
	case *types.TypeName:
		return "type"
	case *types.Func:
		if o.Signature().Recv() != nil {
			return "method"
		}
		return "func"
	case *types.Var:
		if o.IsField() {
			return "field"
		}
	case *types.Const:
		return "const"
	case *types.Label:
		return "label"
	case *types.PkgName:
		return "import"
	}
	return "var"
}

// names decides on every name with a term in it, and collects the edits.
func (s *source) names(ctx context.Context, req Request, views []*view, plan *Plan, edits map[string]map[int]edit) error {
	type use struct {
		key, file  string
		start, end int
	}
	found := map[string]*Name{}
	seen := map[use]bool{}
	outside := map[string]bool{}
	for _, v := range views {
		asked := interfaceMethods(v.packages)
		s.uses(v, func(p *packages.Package, file string, ident *ast.Ident, object types.Object) {
			swaps := applying(ident.Name, req.Swaps)
			if len(swaps) == 0 {
				return
			}
			if object != nil {
				object = subject(object)
			}
			at := place{file: file}
			declaredAt := ident.Pos()
			if object != nil {
				var ours bool
				if at, ours = v.order[object.Pos()]; !ours {
					// Also the name of an import without one of its own.
					outside[ident.Name] = true
					return
				}
				declaredAt = object.Pos()
			}
			key := kind(object) + " " + ident.Name
			if !strings.HasPrefix(key, "method ") {
				// Two packages may well mean two things by a name. A method
				// is one with those of the interfaces it is for, anywhere.
				key += inFolder + path.Dir(at.file)
			}
			if !InScope(req.Scope, at.file) {
				// The same name may be another thing within the scope.
				key += elsewhere
				plan.Kept[key] = whyScope
			}
			n := found[key]
			if n == nil {
				line := p.Fset.PositionFor(declaredAt, false).Line
				n = &Name{key: key, Name: ident.Name, Kind: kind(object), File: at.file, Line: line, Source: lineOf(s.files[at.file], line), swaps: swaps}
				found[key] = n
			}
			switch {
			case generated.Match(s.files[file][:min(len(s.files[file]), 2048)]):
				plan.Kept[key] = whyGenerated
			case asked.wants(object):
				plan.Kept[key] = whyInterface
			}
			start := p.Fset.PositionFor(ident.Pos(), false).Offset
			u := use{key, file, start, start + len(ident.Name)}
			if !seen[u] {
				seen[u] = true
				n.Uses++
			}
		})
	}
	keys := slices.Sorted(maps.Keys(found))
	var open []Name
	for _, key := range keys {
		if plan.Kept[key] == "" {
			open = append(open, *found[key])
		}
	}
	chosen := make([]int, len(open))
	for i, n := range open {
		chosen[i] = n.swaps[0]
	}
	if req.Choose != nil && len(open) > 0 {
		var err error
		if chosen, err = req.Choose(ctx, open); err != nil {
			return err
		}
	}
	next := map[string]string{}
	for i, n := range open {
		if chosen[i] == Keep {
			plan.Kept[n.Key()] = SomethingElse
			continue
		}
		to, _ := Replace(n.Name, req.Swaps[chosen[i]])
		if token.IsKeyword(to) || !token.IsIdentifier(to) {
			plan.Kept[n.Key()] = fmt.Sprintf("%q is no name in Go", to)
			continue
		}
		next[n.Key()] = to
		plan.Names[n.Key()] = to
	}
	for u := range seen {
		to, ok := next[u.key]
		if !ok {
			continue
		}
		if edits[u.file] == nil {
			edits[u.file] = map[int]edit{}
		}
		edits[u.file][u.start] = edit{u.start, u.end, to}
		plan.Uses++
	}
	for name := range outside {
		if !slices.ContainsFunc(keys, func(key string) bool { return nameIn(key) == name }) {
			plan.Kept["outside "+name] = whyOutside
		}
	}
	return nil
}

// applying are the swaps that change a name, the one for most words first.
func applying(name string, swaps []Swap) []int {
	var out []int
	for i, s := range swaps {
		if _, ok := Replace(name, s); ok {
			out = append(out, i)
		}
	}
	slices.SortStableFunc(out, func(a, b int) int { return len(swaps[b].From) - len(swaps[a].From) })
	return out
}

func lineOf(data []byte, line int) string {
	n := 0
	for text := range strings.Lines(base.View(data)) {
		if n++; n == line {
			return strings.TrimSpace(text)
		}
	}
	return ""
}

// asked are the interfaces of other modules by the names of their methods.
type asked map[string][]*types.Interface

func interfaceMethods(pkgs []*packages.Package) asked {
	out := asked{}
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		if p.Types == nil || p.Module != nil && p.Module.Main {
			return
		}
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			t, ok := scope.Lookup(name).(*types.TypeName)
			if !ok {
				continue
			}
			if i, ok := t.Type().Underlying().(*types.Interface); ok {
				for n := range i.NumMethods() {
					out[i.Method(n).Name()] = append(out[i.Method(n).Name()], i)
				}
			}
		}
	})
	return out
}

// wants says whether object is a method its type needs for an interface of
// another module.
func (a asked) wants(object types.Object) bool {
	f, ok := object.(*types.Func)
	if !ok || len(a[f.Name()]) == 0 {
		return false
	}
	recv := f.Signature().Recv()
	if recv == nil {
		return false
	}
	t := recv.Type()
	if _, pointer := t.(*types.Pointer); !pointer {
		t = types.NewPointer(t)
	}
	return slices.ContainsFunc(a[f.Name()], func(i *types.Interface) bool { return types.Implements(t, i) })
}

// conflicts compares the code before and after: new errors, and identifiers
// that stand for something else now.
func (s *source) conflicts(before, after []*view) []string {
	var out []string
	old := s.problems(before)
	for what, where := range s.problems(after) {
		if _, known := old[what]; !known {
			out = append(out, where)
		}
	}
	if len(out) > 0 {
		slices.Sort(out)
		return out
	}
	for i := range before {
		meant := map[string]string{}
		s.uses(before[i], func(p *packages.Package, _ string, ident *ast.Ident, object types.Object) {
			at := before[i].order[ident.Pos()]
			meant[fmt.Sprint(p.ID, at)] = before[i].stands(object)
		})
		s.uses(after[i], func(p *packages.Package, file string, ident *ast.Ident, object types.Object) {
			at := after[i].order[ident.Pos()]
			if was, now := meant[fmt.Sprint(p.ID, at)], after[i].stands(object); was != now {
				out = append(out, fmt.Sprintf("%s:%d: %s would mean another %s than before", file, p.Fset.PositionFor(ident.Pos(), false).Line, ident.Name, kind(object)))
			}
		})
	}
	slices.Sort(out)
	return slices.Compact(out)
}

var (
	documents  = []string{".md", ".mdx", ".rst", ".adoc", ".txt"}
	identifier = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
)

// texts changes comments and documents: names that changed, and the term
// where it stands by itself. It also lists what is to be looked at.
func (s *source) texts(ctx context.Context, req Request, plan *Plan, after map[string][]byte) ([]Change, error) {
	renamed := map[string]string{}
	for key, to := range plan.Names {
		name := nameIn(key)
		// A short name such as run is a word too, and is left to ChooseText.
		if len(Words(name)) > 1 {
			renamed[name] = to
		}
	}
	for key := range plan.Kept {
		name := nameIn(key)
		delete(renamed, name)
	}
	type spot struct {
		file string
		edit edit
		text int // of lines
	}
	var spots []spot
	var lines []Text
	look := func(file string, data []byte, start, end int) {
		text := base.View(data[start:end])
		if len(renamed) > 0 {
			for _, at := range identifier.FindAllStringIndex(text, -1) {
				if to, ok := renamed[text[at[0]:at[1]]]; ok {
					spots = append(spots, spot{file, edit{start + at[0], start + at[1], to}, -1})
				}
			}
		}
		for _, f := range find(text, req.Swaps, true) {
			if !alone(data, start+f.start, start+f.end) {
				continue
			}
			line := 1 + strings.Count(base.View(data[:start+f.start]), "\n")
			if n := len(lines); n == 0 || lines[n-1].File != file || lines[n-1].Line != line {
				lines = append(lines, Text{File: file, Line: line, Source: lineOf(data, line)})
			}
			spots = append(spots, spot{file, edit{start + f.start, start + f.end, f.text}, len(lines) - 1})
		}
	}
	current := func(file string) []byte {
		if data, ok := after[file]; ok {
			return data
		}
		return s.files[file]
	}
	for _, file := range slices.Sorted(maps.Keys(s.files)) {
		data := current(file)
		if generated.Match(data[:min(len(data), 2048)]) || !InScope(req.Scope, file) {
			continue
		}
		_, fset, tree, err := declared(file, data)
		if err != nil {
			continue
		}
		for _, group := range tree.Comments {
			for _, c := range group.List {
				if strings.HasPrefix(c.Text, "//go:") || strings.HasPrefix(c.Text, "//nolint") {
					continue
				}
				start := fset.PositionFor(c.Pos(), false).Offset
				look(file, data, start, start+len(c.Text))
			}
		}
		ast.Inspect(tree, func(node ast.Node) bool {
			if lit, ok := node.(*ast.BasicLit); ok && lit.Kind == token.STRING && len(find(lit.Value, req.Swaps, true)) > 0 {
				plan.Review = append(plan.Review, fmt.Sprintf("%s:%d: %s", file, fset.PositionFor(lit.Pos(), false).Line, base.Clip(oneLine(lit.Value), 100)))
			}
			return true
		})
	}
	docs, err := s.documents(req, plan, look)
	if err != nil {
		return nil, err
	}
	chosen := make([]int, len(lines))
	for i := range chosen {
		chosen[i] = Keep
	}
	if req.ChooseText != nil && len(lines) > 0 {
		if chosen, err = req.ChooseText(ctx, lines); err != nil {
			return nil, err
		}
	}
	edits := map[string][]edit{}
	taken := map[string]map[int]bool{}
	changedLines := map[string]bool{}
	left := 0
	for _, at := range spots {
		if at.text >= 0 {
			if chosen[at.text] == Keep {
				left++
				continue
			}
			if len(req.Swaps) > 1 {
				data := current(at.file)
				if docs[at.file] != nil {
					data = docs[at.file]
				}
				one := find(base.View(data[at.edit.start:at.edit.end]), req.Swaps[chosen[at.text]:chosen[at.text]+1], true)
				if len(one) != 1 {
					continue
				}
				at.edit.text = one[0].text
			}
			data := current(at.file)
			if docs[at.file] != nil {
				data = docs[at.file]
			}
			at.edit = withArticle(data, at.edit)
		}
		if taken[at.file] == nil {
			taken[at.file] = map[int]bool{}
		}
		if !taken[at.file][at.edit.start] {
			taken[at.file][at.edit.start] = true
			edits[at.file] = append(edits[at.file], at.edit)
			data := docs[at.file]
			if data == nil {
				data = current(at.file)
			}
			changedLines[fmt.Sprint(at.file, bytes.Count(data[:at.edit.start], []byte("\n")))] = true
		}
	}
	plan.Lines = len(changedLines)
	if left > 0 {
		plan.Kept["text"] = fmt.Sprintf("%d places in comments and documents, which are about something else or were not looked at", left)
	}
	var out []Change
	for file, list := range edits {
		if docs[file] != nil {
			out = append(out, Change{File: file, Before: docs[file], After: apply(docs[file], list)})
			continue
		}
		after[file] = apply(current(file), list)
	}
	return out, nil
}

// withArticle takes the "a" or "an" before a term into its edit, where the new
// one asks for the other.
func withArticle(data []byte, e edit) edit {
	vowel := func(word string) bool {
		word = strings.ToLower(word)
		for _, not := range []string{"uni", "use", "usa", "uti", "eu", "one"} {
			if strings.HasPrefix(word, not) {
				return false
			}
		}
		return word != "" && strings.IndexByte("aeiou", word[0]) >= 0
	}
	if vowel(base.View(data[e.start:e.end])) == vowel(e.text) {
		return e
	}
	before := base.View(data[max(e.start-4, 0):e.start])
	for _, article := range [][2]string{{"a ", "an "}, {"an ", "a "}, {"A ", "An "}, {"An ", "A "}} {
		rest, ok := strings.CutSuffix(before, article[0])
		if ok && (rest == "" || strings.IndexByte(" \t\n(/*", rest[len(rest)-1]) >= 0) {
			return edit{e.start - len(article[0]), e.end, article[1] + e.text}
		}
	}
	return e
}

func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

// alone says whether a term in prose is a word there, and no part of a path,
// a name or an option.
func alone(data []byte, start, end int) bool {
	joins := func(c byte) bool {
		return strings.IndexByte("_./\\$@#=-", c) >= 0 || c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z'
	}
	if start > 0 && joins(data[start-1]) {
		return false
	}
	if end >= len(data) {
		return true
	}
	if data[end] == '.' || data[end] == '-' {
		// The end of a sentence, or of a word with one.
		return end+1 >= len(data) || !joins(data[end+1])
	}
	return !joins(data[end]) && data[end] != '(' && data[end] != '`'
}

const maxDocument = 1 << 20

// documents reads the written files of the project, and lists files that are
// named after the term.
func (s *source) documents(req Request, plan *Plan, look func(file string, data []byte, start, end int)) (map[string][]byte, error) {
	out := map[string][]byte{}
	err := filepath.WalkDir(s.root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != s.root && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules" || name == "testdata" || name == "dist") {
				return filepath.SkipDir
			}
		}
		rel, err := filepath.Rel(s.root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !InScope(req.Scope, rel) {
			return nil
		}
		if path != s.root && len(applying(strings.TrimSuffix(name, filepath.Ext(name)), req.Swaps)) > 0 {
			plan.Review = append(plan.Review, rel+" is named after it")
		}
		if !entry.Type().IsRegular() || !slices.Contains(documents, strings.ToLower(filepath.Ext(name))) {
			return nil
		}
		info, err := entry.Info()
		if err != nil || info.Size() > maxDocument || strings.HasPrefix(strings.ToUpper(name), "CHANGELOG") || strings.HasPrefix(strings.ToUpper(name), "LICENSE") {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[rel] = data
		look(rel, data, 0, len(data))
		return nil
	})
	return out, err
}

// AddForeign takes the changes in other languages into the plan.
func (p *Plan) AddForeign() {
	p.Changes = append(p.Changes, p.Foreign...)
	p.Foreign = nil
}

// ErrMoved says a file changed after the plan was made.
var ErrMoved = errors.New("glossary: a file changed since the plan was made; make it again")

// Apply writes a plan: all of it or nothing.
func (p *Plan) Apply() (err error) {
	if len(p.Conflicts) > 0 {
		return errors.New("glossary: a plan with conflicts is not applied")
	}
	modes := make([]fs.FileMode, len(p.Changes))
	for i, c := range p.Changes {
		path := filepath.Join(p.Root, filepath.FromSlash(c.File))
		now, err := os.ReadFile(path)
		if c.New && errors.Is(err, fs.ErrNotExist) {
			modes[i] = 0o644
			continue
		}
		if err != nil {
			return err
		}
		if string(now) != string(c.Before) {
			return fmt.Errorf("%w: %s", ErrMoved, c.File)
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		modes[i] = info.Mode().Perm()
	}
	for i, c := range p.Changes {
		path := filepath.Join(p.Root, filepath.FromSlash(c.File))
		if err := base.WriteFileAtomic(path, c.After, modes[i]); err != nil {
			return errors.Join(err, p.undo(p.Changes[:i], modes))
		}
	}
	return nil
}

func (p *Plan) undo(written []Change, modes []fs.FileMode) error {
	var errs []error
	for i, c := range written {
		path := filepath.Join(p.Root, filepath.FromSlash(c.File))
		if c.New {
			errs = append(errs, os.Remove(path))
			continue
		}
		errs = append(errs, base.WriteFileAtomic(path, c.Before, modes[i]))
	}
	return errors.Join(errs...)
}

// Swap is the swap that fits the name best.
func (n Name) Swap() int { return n.swaps[0] }

// SwapIn is the first swap that applies to a line of text, or Keep.
func SwapIn(line string, swaps []Swap) int {
	if places := find(line, swaps, true); len(places) > 0 {
		return places[0].swap
	}
	return Keep
}
