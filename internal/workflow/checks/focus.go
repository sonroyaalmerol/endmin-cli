package checks

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/changes"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

type Focus struct {
	Root   string
	Graph  codegraph.Options
	Failed func() []projectcheck.TestID
}

func (f Focus) Select(ctx context.Context, req projectcheck.Request) (projectcheck.Selection, error) {
	if req.Scope == projectcheck.ScopePreviouslyFailed {
		return f.previouslyFailed(req), nil
	}
	f.Root = filepath.Join(f.Root, filepath.FromSlash(req.Dir))
	if req.Runner != "" && req.Runner != projectcheck.RunnerGo {
		return f.nativeTests(ctx, req)
	}
	files, unfollowed, err := f.changedGoFiles(ctx, req.Dir != "")
	if err != nil || unfollowed != "" {
		return projectcheck.Selection{Fallback: unfollowed}, err
	}
	if req.Scope == projectcheck.ScopeImpacted {
		return f.impacted(ctx, req.Kind, files), nil
	}
	return f.changedPackages(req.Kind, files), nil
}

func compiled(kind string, files []string) []string {
	if kind != projectcheck.KindBuild {
		return files
	}
	return slices.DeleteFunc(slices.Clone(files), func(file string) bool { return strings.HasSuffix(file, "_test.go") })
}

func (f Focus) previouslyFailed(req projectcheck.Request) projectcheck.Selection {
	if req.Kind != projectcheck.KindTest {
		return projectcheck.Selection{Fallback: "previously_failed applies to tests"}
	}
	native := req.Runner != "" && req.Runner != projectcheck.RunnerGo
	var packages, names []string
	if f.Failed != nil {
		for _, test := range f.Failed() {
			if path.Clean(test.Dir) != path.Clean(req.Dir) || native != (test.Runner != "") || native && test.Runner != req.Runner {
				continue
			}
			if native {
				names = append(names, test.Name)
				continue
			}
			top, _, _ := strings.Cut(test.Name, "/")
			if test.Package == "" || top == "" {
				continue
			}
			packages = append(packages, test.Package)
			names = append(names, regexp.QuoteMeta(top))
		}
	}
	if len(names) == 0 {
		return projectcheck.Selection{Fallback: "no earlier test failure is known"}
	}
	slices.Sort(packages)
	slices.Sort(names)
	if native {
		return failedNative(req.Runner, slices.Compact(names))
	}
	packages = slices.Compact(packages)
	pattern, ok := cappedTestPattern(slices.Compact(names))
	if !ok {
		return projectcheck.Selection{Packages: packages, Fallback: tooManyTestsForNames}
	}
	return projectcheck.Selection{Packages: packages, Run: pattern}
}

// changedFiles are the uncommitted files under root, relative to it, and one
// changed file outside it, if any.
func changedFiles(ctx context.Context, root string) (files []string, outside string, err error) {
	root = fspath.ResolveLenient(root)
	top, err := git.Open(root).Toplevel(ctx)
	if err != nil {
		return nil, "", err
	}
	top = fspath.ResolveLenient(top)
	dirty, err := changes.Uncommitted(ctx, top)
	if err != nil {
		return nil, "", err
	}
	files = make([]string, 0, len(dirty))
	for _, changed := range slices.Sorted(maps.Keys(dirty)) {
		file, err := filepath.Rel(root, filepath.Join(top, filepath.FromSlash(changed)))
		if err != nil || !filepath.IsLocal(file) {
			outside = changed
			continue
		}
		files = append(files, filepath.ToSlash(file))
	}
	return files, outside, nil
}

const nothingChanged = "no file has changed since the last commit"

func (f Focus) changedGoFiles(ctx context.Context, nested bool) ([]string, string, error) {
	files, outside, err := changedFiles(ctx, f.Root)
	switch {
	case err != nil:
		return nil, "", err
	case outside != "" && !nested:
		return nil, "changed outside the workspace: " + outside, nil
	case len(files) == 0:
		return nil, nothingChanged, nil
	}
	for _, file := range files {
		if !inGoPackage(file) || inNestedModule(f.Root, file) {
			return nil, "the code graph cannot follow " + file, nil
		}
	}
	return files, "", nil
}

func inGoPackage(file string) bool {
	if path.Ext(file) != ".go" {
		return false
	}
	for dir := range strings.SplitSeq(path.Dir(file), "/") {
		if dir == "testdata" || dir != "." && (strings.HasPrefix(dir, "_") || strings.HasPrefix(dir, ".")) {
			return false
		}
	}
	return true
}

func inNestedModule(root, file string) bool {
	for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(dir), "go.mod")); err == nil {
			return true
		}
	}
	return false
}

func (f Focus) changedPackages(kind string, files []string) projectcheck.Selection {
	for _, file := range files {
		matches, err := filepath.Glob(filepath.Join(f.Root, filepath.FromSlash(path.Dir(file)), "*.go"))
		if err != nil || len(matches) == 0 {
			return projectcheck.Selection{Fallback: "no Go package is left at " + path.Dir(file)}
		}
	}
	return projectcheck.Selection{Packages: packageDirs(compiled(kind, files))}
}

func (f Focus) impacted(ctx context.Context, kind string, files []string) projectcheck.Selection {
	graph, err := codegraph.Build(ctx, f.Root, f.Graph)
	if err != nil {
		return f.broaden(kind, files, fmt.Sprintf("the code graph could not be built: %v", err))
	}
	for _, file := range files {
		if len(graph.Impact([]string{file}, nil).Decls) == 0 {
			return projectcheck.Selection{Fallback: "the code graph has no declaration of " + file}
		}
	}
	impact := graph.Impact(files, nil)
	if kind != projectcheck.KindTest {
		return projectcheck.Selection{Packages: packageDirs(compiled(kind, declFiles(impact.Decls)))}
	}
	names := declNames(impact.Tests)
	if len(names) == 0 {
		return f.broaden(kind, files, "no test reaches the change")
	}
	pattern, ok := cappedTestPattern(names)
	if !ok {
		return projectcheck.Selection{Packages: packageDirs(declFiles(impact.Tests)), Fallback: tooManyTestsForNames}
	}
	return projectcheck.Selection{Packages: packageDirs(declFiles(impact.Tests)), Run: pattern}
}

func (f Focus) broaden(kind string, files []string, reason string) projectcheck.Selection {
	selection := f.changedPackages(kind, files)
	if selection.Narrows() {
		selection.Fallback = reason + ", the changed packages run"
		return selection
	}
	selection.Fallback = reason + "; " + selection.Fallback
	return selection
}
