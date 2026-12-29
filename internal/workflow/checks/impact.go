package checks

import (
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

const (
	maxTestPatternBytes  = 16 << 10
	tooManyTests         = "too many tests to name"
	tooManyTestsForNames = tooManyTests + ", their whole packages run"
)

func Impacted(graph *codegraph.Graph, diff string, list []Check) []Check {
	if graph == nil || strings.TrimSpace(diff) == "" {
		return list
	}
	impact := graph.DiffImpact(diff)
	if len(impact.Tests) == 0 {
		return list
	}
	packages := packageDirs(declFiles(impact.Tests))
	pattern, ok := cappedTestPattern(declNames(impact.Tests))
	out := make([]Check, 0, len(list))
	narrowed := false
	for _, check := range list {
		if !narrowed && check.Dir == "" && check.Kind == CheckTest && projectcheck.IsGoTest(check.Argv) {
			argv := []string{"go", "test", "-json", "-count=1"}
			if ok {
				argv = append(argv, "-run", pattern)
			}
			argv = append(argv, packages...)
			check.Argv = argv
			narrowed = true
		}
		out = append(out, check)
	}
	return out
}

func declNames(decls []codegraph.Decl) []string {
	names := make([]string, 0, len(decls))
	for _, decl := range decls {
		names = append(names, decl.Name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func declFiles(decls []codegraph.Decl) []string {
	files := make([]string, 0, len(decls))
	for _, decl := range decls {
		files = append(files, decl.File)
	}
	return files
}

func packageDirs(files []string) []string {
	dirs := make([]string, 0, len(files))
	for _, file := range files {
		dir := path.Dir(filepath.ToSlash(file))
		if dir != "." {
			dir = "./" + dir
		}
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)
	return slices.Compact(dirs)
}

func cappedTestPattern(names []string) (string, bool) {
	if len(names) > MaxCheckEntries {
		return "", false
	}
	pattern := "^(" + strings.Join(names, "|") + ")$"
	return pattern, len(pattern) <= maxTestPatternBytes
}
