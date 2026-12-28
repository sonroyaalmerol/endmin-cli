package checks

import (
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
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
	pattern := testPattern(declNames(impact.Tests))
	out := make([]Check, 0, len(list))
	narrowed := false
	for _, check := range list {
		if !narrowed && check.Dir == "" && check.Kind == CheckTest && isGoTest(check.Argv) {
			argv := []string{"go", "test", "-json", "-count=1", "-run", pattern}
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

func testPattern(names []string) string {
	return "^(" + strings.Join(names, "|") + ")$"
}
