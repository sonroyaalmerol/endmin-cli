package codegraph

import (
	"context"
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
	".bash": true, ".c": true, ".cc": true, ".cjs": true, ".cpp": true, ".cs": true, ".css": true, ".cxx": true,
	".h": true, ".hpp": true, ".html": true, ".java": true, ".js": true, ".jsx": true, ".kt": true, ".md": true,
	".mjs": true, ".php": true, ".proto": true, ".py": true, ".rb": true, ".rs": true, ".sh": true, ".sql": true,
	".svelte": true, ".swift": true, ".templ": true, ".ts": true, ".tsx": true, ".vue": true,
}

var regexExtensions = map[string]bool{
	".proto": true, ".svelte": true, ".swift": true, ".templ": true, ".vue": true,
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
	{KindType, regexp.MustCompile(`^(?:export\s+)?(?:struct|interface|class|protocol)\s+(\w+)`)},
	{KindFunc, regexp.MustCompile(`^(?:function\s+)?(\w+)\s*\(\)\s*\{`)},
	{KindFunc, regexp.MustCompile(`^templ\s+(\w+)`)},
	{KindType, regexp.MustCompile(`^(?:message|service|enum)\s+(\w+)`)},
	{KindFunc, regexp.MustCompile(`^rpc\s+(\w+)`)},
}

type genericFile struct {
	decls   []Decl
	refs    []tsRef
	lang    string
	size    int64
	modTime int64
}

func IsSourceFile(name string) bool {
	if genericExtensions[filepath.Ext(name)] || strings.HasSuffix(name, ".go") {
		return true
	}
	switch name {
	case "Dockerfile", "Makefile", "go.mod":
		return true
	}
	return false
}

func indexedFile(rel string) bool {
	ext := filepath.Ext(rel)
	if tsExtensions[ext] != nil {
		return true
	}
	return regexExtensions[ext]
}

func graphInput(name string) bool {
	if strings.HasSuffix(name, ".go") || name == "go.mod" {
		return true
	}
	return indexedFile(name)
}

func indexGeneric(ctx context.Context, root string, prev map[string]genericFile) (map[string]genericFile, int) {
	out := map[string]genericFile{}
	count := 0
	parsed := 0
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
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if !indexedFile(rel) {
			return nil
		}
		if count >= maxGenericFiles {
			return fs.SkipAll
		}
		if ctx.Err() != nil {
			return fs.SkipAll
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return nil
		}
		if cached, ok := prev[rel]; ok && cached.size == info.Size() && cached.modTime == info.ModTime().UnixNano() {
			out[rel] = cached
			count++
			return nil
		}
		if info.Size() > maxGenericBytes {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		count++
		parsed++
		file := genericFile{size: info.Size(), modTime: info.ModTime().UnixNano()}
		if lang, ok := languageFor(rel); ok {
			file.lang = lang.name
			if result, parseErr := parseSource(ctx, lang, rel, data); parseErr == nil {
				file.decls = declsFromTS(rel, lang.name, result.decls)
				file.refs = result.refs
				out[rel] = file
				return nil
			}
		}
		file.decls = indexRegexFile(rel, data)
		out[rel] = file
		return nil
	})
	if err != nil {
		return out, parsed
	}
	return out, parsed
}

// splitCRLFLines splits text into lines and drops the carriage return Windows
// line endings leave in front of every newline. Declaration patterns are
// anchored and a trailing `\r` would hide the end of the line from them.
func splitCRLFLines(text string) []string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}
	return lines
}

func indexRegexFile(rel string, data []byte) []Decl {
	dir := filepath.ToSlash(filepath.Dir(rel))
	if dir == "." {
		dir = ""
	}
	var decls []Decl
	for i, line := range splitCRLFLines(string(data)) {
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
				Test:    isTestDecl(rel, match[1], "", false),
			})
			break
		}
	}
	return decls
}
