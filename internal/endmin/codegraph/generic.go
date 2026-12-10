package codegraph

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxGenericFiles = 4000
	maxGenericBytes = 256 << 10
)

var genericExtensions = map[string]bool{
	".c": true, ".cc": true, ".cjs": true, ".cpp": true, ".cs": true, ".css": true, ".h": true,
	".hpp": true, ".html": true, ".java": true, ".js": true, ".jsx": true, ".kt": true, ".md": true, ".mjs": true,
	".php": true, ".proto": true, ".py": true, ".rb": true, ".rs": true, ".sh": true, ".sql": true, ".svelte": true,
	".swift": true, ".templ": true, ".ts": true, ".tsx": true, ".vue": true,
}

var genericPatterns = []struct {
	kind string
	re   *regexp.Regexp
}{
	{KindFunc, regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?(?:async\s+)?function\s+([A-Za-z_$][\w$]*)\s*\(`)},
	{KindFunc, regexp.MustCompile(`^(?:export\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*=\s*(?:async\s+)?(?:function\b|\([^)]*\)\s*=>|[A-Za-z_$][\w$]*\s*=>)`)},
	{KindType, regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?(?:abstract\s+)?(?:class|interface|type|enum)\s+([A-Za-z_$][\w$]*)`)},
	{KindFunc, regexp.MustCompile(`^(?:async\s+)?def\s+(\w+)\s*\(`)},
	{KindType, regexp.MustCompile(`^class\s+(\w+)`)},
	{KindFunc, regexp.MustCompile(`^(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?fn\s+(\w+)`)},
	{KindType, regexp.MustCompile(`^(?:pub(?:\([^)]*\))?\s+)?(?:struct|enum|trait)\s+(\w+)`)},
	{KindFunc, regexp.MustCompile(`^(?:export\s+)?(?:func|fun)\s+(\w+)`)},
	{KindType, regexp.MustCompile(`^(?:export\s+)?(?:struct|interface|class)\s+(\w+)`)},
	{KindFunc, regexp.MustCompile(`^(?:function\s+)?(\w+)\s*\(\)\s*\{`)},
}

type genericFile struct {
	decls []Decl
}

func sourcePath(name string) bool {
	ext := filepath.Ext(name)
	if genericExtensions[ext] {
		return true
	}
	switch name {
	case "Dockerfile", "Makefile", "go.mod":
		return true
	}
	return false
}

func indexGeneric(root string) map[string]genericFile {
	out := map[string]genericFile{}
	count := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			if path != root && skipWalkDir(entry.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		name := entry.Name()
		if !genericExtensions[filepath.Ext(name)] {
			return nil
		}
		if count >= maxGenericFiles {
			return fs.SkipAll
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		decls, ok := indexGenericFile(path, filepath.ToSlash(rel))
		if !ok {
			return nil
		}
		count++
		out[filepath.ToSlash(rel)] = genericFile{decls: decls}
		return nil
	})
	if err != nil {
		return out
	}
	return out
}

func indexGenericFile(path, rel string) ([]Decl, bool) {
	info, err := os.Stat(path)
	if err != nil || info.Size() > maxGenericBytes {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	dir := filepath.ToSlash(filepath.Dir(rel))
	if dir == "." {
		dir = ""
	}
	var decls []Decl
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "#") {
			continue
		}
		for _, pattern := range genericPatterns {
			match := pattern.re.FindStringSubmatch(line)
			if match == nil {
				continue
			}
			number := i + 1
			decls = append(decls, Decl{
				ID:      rel + ":" + strconv.Itoa(number),
				Pkg:     dir,
				Name:    match[1],
				Kind:    pattern.kind,
				File:    rel,
				Line:    number,
				EndLine: number,
				Test:    strings.HasPrefix(match[1], "Test"),
			})
			break
		}
	}
	return decls, true
}
