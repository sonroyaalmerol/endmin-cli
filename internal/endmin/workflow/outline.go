package workflow

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

type OutlineGroup struct {
	File  string
	Decls []Decl
}

func (g *CodeGraph) FileDecls(rel string) []Decl {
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

func (g *CodeGraph) OutlineFiles(prefix string) []string {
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
