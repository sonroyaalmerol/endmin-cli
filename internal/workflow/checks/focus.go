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
		return f.previouslyFailed(req.Kind), nil
	}
	files, unfollowed, err := f.changedGoFiles(ctx)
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

func (f Focus) previouslyFailed(kind string) projectcheck.Selection {
	if kind != projectcheck.KindTest {
		return projectcheck.Selection{Fallback: "previously_failed applies to tests"}
	}
	var packages, names []string
	if f.Failed != nil {
		for _, test := range f.Failed() {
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
	return projectcheck.Selection{Packages: slices.Compact(packages), Run: testPattern(slices.Compact(names))}
}

func (f Focus) changedGoFiles(ctx context.Context) ([]string, string, error) {
	root := fspath.ResolveLenient(f.Root)
	top, err := git.Open(root).Toplevel(ctx)
	if err != nil {
		return nil, "", err
	}
	top = fspath.ResolveLenient(top)
	dirty, err := changes.Uncommitted(ctx, top)
	if err != nil {
		return nil, "", err
	}
	if len(dirty) == 0 {
		return nil, "no file has changed since the last commit", nil
	}
	files := make([]string, 0, len(dirty))
	for _, changed := range slices.Sorted(maps.Keys(dirty)) {
		file, err := filepath.Rel(root, filepath.Join(top, filepath.FromSlash(changed)))
		if err != nil || !filepath.IsLocal(file) {
			return nil, "changed outside the workspace: " + changed, nil
		}
		if !inGoPackage(filepath.ToSlash(file)) || inNestedModule(root, filepath.ToSlash(file)) {
			return nil, "the code graph cannot follow " + changed, nil
		}
		files = append(files, filepath.ToSlash(file))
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
	if len(names) > MaxCheckEntries {
		return projectcheck.Selection{Packages: packageDirs(declFiles(impact.Tests)), Fallback: "too many tests to name, their whole packages run"}
	}
	return projectcheck.Selection{Packages: packageDirs(declFiles(impact.Tests)), Run: testPattern(names)}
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
