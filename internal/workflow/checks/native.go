package checks

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

var nativeSources = map[string][]string{
	projectcheck.RunnerPytest: {".py"},
	projectcheck.RunnerNode:   {".js", ".cjs", ".mjs", ".jsx", ".ts", ".cts", ".mts", ".tsx"},
	projectcheck.RunnerCargo:  {".rs"},
}

// nativeTests picks the tests of a pytest, Node or cargo project its own
// uncommitted changes reach. Changes to other projects are left out.
func (f Focus) nativeTests(ctx context.Context, req projectcheck.Request) (projectcheck.Selection, error) {
	if req.Kind != projectcheck.KindTest {
		return projectcheck.Selection{Fallback: "scope narrows only the tests of " + req.Runner}, nil
	}
	files, _, err := changedFiles(ctx, f.Root)
	if err != nil {
		return projectcheck.Selection{}, err
	}
	if len(files) == 0 {
		return projectcheck.Selection{Fallback: nothingChanged}, nil
	}
	for _, file := range files {
		// Every test below a conftest.py uses it without an import.
		if !slices.Contains(nativeSources[req.Runner], path.Ext(file)) || path.Base(file) == "conftest.py" {
			return projectcheck.Selection{Fallback: "the tests that use " + file + " are unknown"}, nil
		}
	}
	var tests []string
	if req.Runner == projectcheck.RunnerCargo {
		tests, err = f.rustTests(ctx, files)
	} else {
		tests, err = importingTests(ctx, f.Root, req.Runner, files, req.Scope == projectcheck.ScopeImpacted)
	}
	if err != nil {
		return projectcheck.Selection{}, err
	}
	return nativeSelection(tests), nil
}

func nativeSelection(tests []string) projectcheck.Selection {
	switch {
	case len(tests) == 0:
		return projectcheck.Selection{Fallback: "no test reaches the change"}
	case len(tests) > MaxCheckEntries || len(strings.Join(tests, " ")) >= maxTestPatternBytes:
		return projectcheck.Selection{Fallback: tooManyTests}
	case slices.ContainsFunc(tests, func(test string) bool { return strings.HasPrefix(test, "-") }):
		return projectcheck.Selection{Fallback: "a test is named like a flag"}
	}
	return projectcheck.Selection{Tests: tests}
}

func (f Focus) rustTests(ctx context.Context, files []string) ([]string, error) {
	graph, err := codegraph.Build(ctx, f.Root, f.Graph)
	if err != nil {
		return nil, fmt.Errorf("the code graph could not be built: %w", err)
	}
	for _, file := range files {
		if len(graph.Impact([]string{file}, nil).Tests) == 0 {
			return nil, nil
		}
	}
	return declNames(slices.DeleteFunc(graph.Impact(files, nil).Tests, func(decl codegraph.Decl) bool { return path.Ext(decl.File) != ".rs" })), nil
}

func failedNative(runner string, names []string) projectcheck.Selection {
	if runner != projectcheck.RunnerNode {
		return nativeSelection(names)
	}
	for i, name := range names {
		names[i] = regexp.QuoteMeta(name)
	}
	pattern, ok := cappedTestPattern(names)
	if !ok {
		return projectcheck.Selection{Fallback: tooManyTests}
	}
	return projectcheck.Selection{Tests: []string{"--test-name-pattern=" + pattern}}
}

// Impacted narrows each test check to the tests the diff reaches.
func (f Focus) Impacted(ctx context.Context, graph *codegraph.Graph, diff string, list []Check) []Check {
	out := slices.Clone(Impacted(graph, diff, list))
	for i, check := range out {
		if check.Kind != CheckTest || check.Source == CheckSourceProject || len(check.Argv) == 0 || projectcheck.IsGoTest(check.Argv) && check.Dir == "" {
			continue
		}
		req := projectcheck.Request{Dir: check.Dir, Runner: filepath.Base(check.Argv[0]), Kind: projectcheck.KindTest, Scope: projectcheck.ScopeImpacted}
		argv, selection, err := req.Select(ctx, filepath.Join(f.Root, filepath.FromSlash(check.Dir)), f.Select)
		if err != nil || !selection.Narrows() {
			continue
		}
		if projectcheck.IsGoTest(argv) {
			argv = slices.Insert(slices.Clone(argv), 2, "-json")
		}
		out[i].Argv = argv
	}
	return out
}
