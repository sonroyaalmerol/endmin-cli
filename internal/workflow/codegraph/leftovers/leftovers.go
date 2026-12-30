// Package leftovers finds what a clean-up is for: declarations nothing uses
// any more, and code that repeats. Its rules are fixed and go by names, so
// what it finds are candidates for a reader to judge.
package leftovers

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

const maxFileBytes = 1 << 20

// Use says what, if anything, still names a declaration.
type Use uint8

const (
	// Unused is what no code names.
	Unused Use = iota + 1
	// TestsOnly is what only tests name.
	TestsOnly
	// Method is a method no code names, which an interface of a dependency or
	// reflection may still call.
	Method
	// Public is what a package others can import offers and this project does
	// not use itself.
	Public
)

// Declaration is a declaration that may be left over.
type Declaration struct {
	codegraph.Decl
	Use Use
}

// Place is the lines Line to EndLine of File.
type Place struct {
	File          string
	Line, EndLine int
}

// Repeat is code that stands in several places, apart from its names and
// literals.
type Repeat struct {
	Places []Place
	Lines  int
}

type Report struct {
	Declarations []Declaration
	Repeats      []Repeat
}

func (r Report) Empty() bool { return len(r.Declarations) == 0 && len(r.Repeats) == 0 }

// Change is what an edit touched.
type Change struct {
	ranges  map[string][]codegraph.DiffRange
	removed map[string]bool
}

// ChangeOf reads a unified diff.
func ChangeOf(diff string) Change {
	c := Change{ranges: map[string][]codegraph.DiffRange{}, removed: map[string]bool{}}
	for _, r := range codegraph.DiffRanges(diff) {
		c.ranges[r.File] = append(c.ranges[r.File], r)
	}
	for line := range strings.Lines(diff) {
		if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "--- ") {
			words([]byte(line[1:]), func(name []byte) { c.removed[string(name)] = true })
		}
	}
	return c
}

// Create adds files the diff leaves out because they are new.
func (c Change) Create(files ...string) {
	for _, file := range files {
		c.ranges[file] = append(c.ranges[file], codegraph.DiffRange{File: file, Start: 1, End: math.MaxInt})
	}
}

func (c Change) touches(p Place) bool {
	return slices.ContainsFunc(c.ranges[p.File], func(r codegraph.DiffRange) bool {
		return r.Start <= p.EndLine && p.Line <= r.End
	})
}

// Find looks through the whole project.
func Find(ctx context.Context, g *codegraph.Graph) (Report, error) {
	files, err := read(ctx, g)
	if err != nil {
		return Report{}, err
	}
	return Report{Declarations: unused(g, files), Repeats: repeats(files)}, nil
}

// After is what of a report an edit left behind: declarations it wrote or
// took the last use of, and copies one side of which it wrote.
func (r Report) After(c Change) Report {
	var out Report
	for _, d := range r.Declarations {
		if c.removed[d.Name] || c.touches(Place{File: d.File, Line: d.Line, EndLine: d.EndLine}) {
			out.Declarations = append(out.Declarations, d)
		}
	}
	for _, repeat := range r.Repeats {
		if slices.ContainsFunc(repeat.Places, c.touches) {
			out.Repeats = append(out.Repeats, repeat)
		}
	}
	return out
}

// Under is what of a report lies at or below path.
func (r Report) Under(path string) Report {
	path = strings.Trim(filepath.ToSlash(filepath.Clean(path)), "/")
	if path == "." || path == "" {
		return r
	}
	in := func(file string) bool { return file == path || strings.HasPrefix(file, path+"/") }
	var out Report
	for _, d := range r.Declarations {
		if in(d.File) {
			out.Declarations = append(out.Declarations, d)
		}
	}
	for _, repeat := range r.Repeats {
		if slices.ContainsFunc(repeat.Places, func(p Place) bool { return in(p.File) }) {
			out.Repeats = append(out.Repeats, repeat)
		}
	}
	return out
}

var useHeadings = []struct {
	use  Use
	text string
}{
	{Unused, "Nothing uses these"},
	{TestsOnly, "Only tests use these (delete them with the tests that cover nothing else; helpers written for tests are fine)"},
	{Method, "Methods no code calls by name (an interface of a dependency, reflection or a template may)"},
	{Public, "Offered to importers, unused here (callers outside this project are not seen)"},
}

// Format lists the report, at most limit entries of each kind.
func (r Report) Format(limit int) string {
	var out base.TextBuffer
	for _, heading := range useHeadings {
		var found []Declaration
		lines := 0
		for _, d := range r.Declarations {
			if d.Use == heading.use {
				found = append(found, d)
				lines += d.EndLine - d.Line + 1
			}
		}
		if len(found) == 0 {
			continue
		}
		out.Addf("%s: %d, %d lines\n", heading.text, len(found), lines)
		for _, d := range found[:min(limit, len(found))] {
			name := d.Name
			if d.Recv != "" {
				name = d.Recv + "." + name
			}
			out.Addf("- %s:%d-%d %s %s\n", d.File, d.Line, d.EndLine, d.Kind, name)
		}
		more(&out, len(found)-limit)
		out.Add("\n")
	}
	if len(r.Repeats) > 0 {
		out.Addf("Repeated code, apart from names and literals: %d\n", len(r.Repeats))
		for _, repeat := range r.Repeats[:min(limit, len(r.Repeats))] {
			out.Addf("- %d lines:", repeat.Lines)
			for i, p := range repeat.Places {
				if i > 0 {
					out.Add(",")
				}
				out.Addf(" %s:%d-%d", p.File, p.Line, p.EndLine)
			}
			out.Add("\n")
		}
		more(&out, len(r.Repeats)-limit)
	}
	return strings.TrimSpace(out.String())
}

func more(out *base.TextBuffer, hidden int) {
	if hidden > 0 {
		out.Addf("- and %d more: give a path to see those below it\n", hidden)
	}
}

type file struct {
	rel   string
	src   []byte
	decls []codegraph.Decl
	test  bool
	made  bool
}

// read loads the project's code, and the files that name code, such as
// templates.
func read(ctx context.Context, g *codegraph.Graph) ([]file, error) {
	var files []file
	err := filepath.WalkDir(g.Root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != g.Root && (codegraph.SkipDir(name) || name == "testdata" || strings.HasPrefix(name, ".")) {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !namesCode(name) {
			return nil
		}
		if info, err := entry.Info(); err != nil || info.Size() > maxFileBytes {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(g.Root, path)
		if err != nil {
			return fmt.Errorf("leftovers: %s: %w", path, err)
		}
		rel = filepath.ToSlash(rel)
		decls := g.FileDecls(rel)
		files = append(files, file{rel: rel, src: src, decls: decls, test: testFile(rel), made: generated(src)})
		return nil
	})
	return files, err
}

func namesCode(name string) bool {
	switch filepath.Ext(name) {
	case ".md", ".css", ".sql":
		return false
	case ".yaml", ".yml", ".toml", ".xml", ".tmpl", ".gotmpl", ".erb", ".html":
		return true
	}
	return codegraph.IsSourceFile(name)
}

func generated(src []byte) bool {
	head := src[:min(len(src), 1024)]
	return bytes.Contains(head, []byte("DO NOT EDIT")) || bytes.Contains(head, []byte("@generated"))
}

func testFile(rel string) bool {
	name := strings.ToLower(filepath.Base(rel))
	stem, _, _ := strings.Cut(name, ".")
	if strings.HasSuffix(stem, "_test") || strings.HasPrefix(stem, "test_") || strings.HasSuffix(stem, "_spec") || stem == "conftest" ||
		strings.Contains(name, ".test.") || strings.Contains(name, ".spec.") {
		return true
	}
	if ext := filepath.Ext(rel); ext == ".java" || ext == ".kt" || ext == ".cs" || ext == ".php" || ext == ".swift" {
		if base := strings.TrimSuffix(filepath.Base(rel), ext); strings.HasSuffix(base, "Test") || strings.HasSuffix(base, "Tests") {
			return true
		}
	}
	for dir := range strings.SplitSeq(filepath.ToSlash(filepath.Dir(rel)), "/") {
		switch dir {
		case "test", "tests", "__tests__", "spec", "testkit", "testutil", "fixtures":
			return true
		}
	}
	return false
}
