package glossary

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
)

// Finding is something an audit found.
type Finding struct {
	File string
	Line int
	Text string
}

func (f Finding) String() string {
	if f.File == "" {
		return f.Text
	}
	return fmt.Sprintf("%s:%d: %s", f.File, f.Line, f.Text)
}

// Audit looks for former names in what the project declares and writes, for
// names of a term cased as if it were one word, and for terms nothing uses.
func Audit(root string, g *Glossary) ([]Finding, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	s, err := readGo(root)
	if err != nil {
		return nil, err
	}
	var out []Finding
	used := map[string]bool{}
	name := func(file string, line int, name string) {
		for i := range g.Terms {
			t := &g.Terms[i]
			words := Words(t.Canonical)
			if _, is := Replace(name, Swap{words, words}); is {
				used[t.ID] = true
			} else if len(words) > 1 && strings.Contains(strings.ToLower(name), strings.ToLower(strings.Join(words, ""))) {
				right, _ := Replace("x", Swap{[]string{"x"}, words})
				out = append(out, Finding{file, line, fmt.Sprintf("%s writes the words of %q as one; it would be %s", name, t.Canonical, right)})
			}
			if !t.InScope(file) {
				continue
			}
			for _, alias := range t.Aliases {
				if next, is := Replace(name, NewSwap(alias, t.Canonical)); is {
					out = append(out, Finding{file, line, fmt.Sprintf("%s has a former name of %q; it would be %s", name, t.Canonical, next)})
				}
			}
		}
	}
	text := func(file string, data []byte, start, end int) {
		part := borrow.View(data[start:end])
		for i := range g.Terms {
			t := &g.Terms[i]
			if len(find(part, []Swap{NewSwap(t.Canonical, t.Canonical)}, true)) > 0 {
				used[t.ID] = true
			}
			for _, alias := range t.Aliases {
				// One word may well mean something else in a text.
				if len(Words(alias)) < 2 || !t.InScope(file) {
					continue
				}
				for _, f := range find(part, []Swap{NewSwap(alias, t.Canonical)}, true) {
					if alone(data, start+f.start, start+f.end) {
						line := 1 + strings.Count(borrow.View(data[:start+f.start]), "\n")
						out = append(out, Finding{file, line, fmt.Sprintf("%q is a former name; it would be %q", part[f.start:f.end], f.text)})
					}
				}
			}
		}
	}
	for file, data := range s.files {
		if generated.Match(data[:min(len(data), 2048)]) {
			continue
		}
		idents, fset, tree, err := declared(file, data)
		if err != nil {
			continue
		}
		for _, ident := range idents {
			name(file, fset.PositionFor(ident.Pos(), false).Line, ident.Name)
		}
		for _, group := range tree.Comments {
			for _, c := range group.List {
				start := fset.PositionFor(c.Pos(), false).Offset
				text(file, data, start, min(start+len(c.Text), len(data)))
			}
		}
	}
	if _, err := s.documents(Request{}, &Plan{}, text); err != nil {
		return nil, err
	}
	for _, t := range g.Terms {
		if !used[t.ID] {
			out = append(out, Finding{Text: fmt.Sprintf("nothing uses %q (%s)", t.Canonical, t.ID)})
		}
	}
	slices.SortFunc(out, func(a, b Finding) int {
		if c := strings.Compare(a.File, b.File); c != 0 {
			return c
		}
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		return strings.Compare(a.Text, b.Text)
	})
	return slices.Compact(out), nil
}

// Check says which names that after has and before does not are former ones;
// empty for none.
func (n Names) Check(before, after string) string {
	g, ok := n.load()
	if !ok {
		return ""
	}
	swaps := g.old()
	if len(swaps) == 0 {
		return ""
	}
	var lines []string
	for _, name := range identifier.FindAllString(after, -1) {
		next, former := Replace(name, swaps...)
		// A word by itself may mean something else.
		if !former || len(Words(name)) < 2 && !startsUpper(name) || has(before, name) {
			continue
		}
		if line := fmt.Sprintf("- %s: use %s", name, next); !slices.Contains(lines, line) {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "\n\nThese new names use former terms of this project (" + File + "); rename them now:\n" + strings.Join(lines, "\n")
}

// Foreign is a name in a file of another language than Go.
type Foreign struct {
	Name              string
	Start, End        int
	Member, Shorthand bool
}

// Reader reads the names in a file and which of them it declares; ok is false
// for a file it does not know the language of.
type Reader func(file string, src []byte) (names []Foreign, declared []string, ok bool, err error)

// foreign works out the names to change in other languages. Syntax is all
// there is to go by, so what comes of it is shown to a person first.
func (s *source) foreign(req Request) (changes []Change, names map[string]string, conflicts []string, err error) {
	type file struct {
		src   []byte
		names []Foreign
	}
	files := map[string]file{}
	declared := map[string]bool{}
	err = filepath.WalkDir(s.root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != s.root && (strings.HasPrefix(name, ".") || slices.Contains([]string{"vendor", "node_modules", "testdata", "dist", "build", "target"}, name)) {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || strings.HasSuffix(name, ".go") || strings.Contains(name, ".min.") {
			return nil
		}
		rel, err := filepath.Rel(s.root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		info, err := entry.Info()
		if err != nil || info.Size() > maxDocument || !InScope(req.Scope, rel) {
			return err
		}
		if _, _, known, err := req.Foreign(rel, nil); !known || err != nil {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		found, own, known, err := req.Foreign(rel, src)
		if err != nil || !known {
			return nil // a file that does not parse is left alone
		}
		for _, d := range own {
			declared[d] = true
		}
		files[rel] = file{src, found}
		return nil
	})
	if err != nil {
		return nil, nil, nil, err
	}
	names = map[string]string{}
	for rel, f := range files {
		there := map[string]bool{}
		for _, n := range f.names {
			there[n.Name] = true
		}
		var edits []edit
		for _, n := range f.names {
			to, ok := Replace(n.Name, req.Swaps...)
			if !ok || n.Member && !declared[n.Name] {
				continue
			}
			if there[to] {
				conflicts = append(conflicts, fmt.Sprintf("%s has %s already, beside %s", rel, to, n.Name))
			}
			names[n.Name] = to
			if n.Shorthand {
				to = n.Name + ": " + to
			}
			edits = append(edits, edit{n.Start, n.End, to})
		}
		if len(edits) > 0 {
			changes = append(changes, Change{File: rel, Before: f.src, After: apply(f.src, edits)})
		}
	}
	slices.Sort(conflicts)
	return changes, names, slices.Compact(conflicts), nil
}
