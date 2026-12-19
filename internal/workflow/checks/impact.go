package checks

import (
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
	var names []string
	dirs := make(map[string]bool)
	for _, decl := range impact.Tests {
		if !slices.Contains(names, decl.Name) {
			names = append(names, decl.Name)
		}
		dir := filepath.Dir(decl.File)
		if dir == "" || dir == "." {
			dir = "."
		} else {
			dir = "./" + dir
		}
		dirs[dir] = true
	}
	if len(names) == 0 {
		return list
	}
	slices.Sort(names)
	packages := make([]string, 0, len(dirs))
	for dir := range dirs {
		packages = append(packages, dir)
	}
	slices.Sort(packages)
	pattern := "^(" + strings.Join(names, "|") + ")$"
	out := make([]Check, 0, len(list))
	narrowed := false
	for _, check := range list {
		if !narrowed && check.Kind == CheckTest && isGoTest(check.Argv) {
			argv := []string{"go", "test", "-json", "-count=1", "-run", pattern}
			argv = append(argv, packages...)
			check.Argv = argv
			narrowed = true
		}
		out = append(out, check)
	}
	return out
}
