package checks

import (
	"context"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
)

var (
	nodeImport   = base.LazyRegexp(`(?:\bfrom\s*|\bimport\s*\(?\s*|\brequire\s*\(\s*)["'](\.{1,2}(?:/[^"'\n]*)?)["']`)
	pythonImport = base.LazyRegexp(`(?m)^[ \t]*import[ \t]+([^\n#]+)`)
	pythonFrom   = base.LazyRegexp(`(?m)^[ \t]*from[ \t]+(\.*[\w.]*)[ \t]+import[ \t]+(\([^)]*\)|[^\n#]+)`)
	pythonName   = base.LazyRegexp(`^[A-Za-z_]\w*(?:\.\w+)*`)
)

// importingTests are the test files among changed, and with follow those that
// import a changed file, directly or through others. It returns none when a
// changed file is reached by no test.
func importingTests(ctx context.Context, root, runner string, changed []string, follow bool) ([]string, error) {
	sources, err := sourceFiles(ctx, root, nativeSources[runner])
	if err != nil {
		return nil, err
	}
	known := make(map[string]bool, len(sources))
	for _, file := range sources {
		known[file] = true
	}
	users := map[string][]string{}
	if follow {
		for _, file := range sources {
			data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
			if err != nil {
				return nil, err
			}
			for _, used := range importsOf(runner, file, string(data), known) {
				users[used] = append(users[used], file)
			}
		}
	}
	var tests []string
	for _, start := range changed {
		reached, queue := map[string]bool{start: true}, []string{start}
		found := false
		for len(queue) > 0 {
			file := queue[0]
			queue = queue[1:]
			if known[file] && isTestSource(runner, file) {
				tests, found = append(tests, file), true
			}
			for _, user := range users[file] {
				if !reached[user] {
					reached[user] = true
					queue = append(queue, user)
				}
			}
		}
		if !found {
			return nil, nil
		}
	}
	slices.Sort(tests)
	return slices.Compact(tests), nil
}

func sourceFiles(ctx context.Context, root string, extensions []string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			switch name := entry.Name(); {
			case file == root:
				return nil
			case strings.HasPrefix(name, "."), name == "node_modules", name == "venv", name == "__pycache__":
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !slices.Contains(extensions, filepath.Ext(file)) {
			return nil
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	return out, err
}

func isTestSource(runner, file string) bool {
	name := strings.TrimSuffix(path.Base(file), path.Ext(file))
	if runner == projectcheck.RunnerPytest {
		return strings.HasPrefix(name, "test_") || strings.HasSuffix(name, "_test")
	}
	return strings.HasSuffix(name, ".test") || strings.HasSuffix(name, "-test") || strings.HasSuffix(name, "_test") || strings.HasPrefix(name, "test-") || name == "test"
}

func importsOf(runner, file, source string, known map[string]bool) []string {
	if runner == projectcheck.RunnerPytest {
		return pythonImports(file, source, known)
	}
	var out []string
	for _, match := range nodeImport().FindAllStringSubmatch(source, -1) {
		target := path.Join(path.Dir(file), match[1])
		candidates := []string{target}
		// TypeScript names the compiled .js file of a .ts source.
		stem := strings.TrimSuffix(target, path.Ext(target))
		for _, ext := range nativeSources[runner] {
			candidates = append(candidates, target+ext, path.Join(target, "index"+ext), stem+ext)
		}
		for _, candidate := range candidates {
			if known[candidate] && candidate != file {
				out = append(out, candidate)
				break
			}
		}
	}
	return out
}

func pythonImports(file, source string, known map[string]bool) []string {
	var out []string
	here := path.Dir(file)
	add := func(bases []string, module string) {
		rel := strings.ReplaceAll(module, ".", "/")
		for _, dir := range bases {
			target := path.Join(dir, rel)
			for _, candidate := range []string{target + ".py", path.Join(target, "__init__.py")} {
				if known[candidate] && candidate != file {
					out = append(out, candidate)
				}
			}
			// Importing a.b runs a/__init__.py too.
			for part := path.Dir(rel); part != "." && part != "/"; part = path.Dir(part) {
				if parent := path.Join(dir, part, "__init__.py"); known[parent] && parent != file {
					out = append(out, parent)
				}
			}
		}
	}
	// Python finds a module from the project, its src, or the test's own directory.
	anywhere := []string{".", "src", here}
	for _, match := range pythonImport().FindAllStringSubmatch(source, -1) {
		for name := range strings.SplitSeq(match[1], ",") {
			if module := pythonName().FindString(strings.TrimSpace(name)); module != "" {
				add(anywhere, module)
			}
		}
	}
	for _, match := range pythonFrom().FindAllStringSubmatch(source, -1) {
		module := strings.TrimLeft(match[1], ".")
		bases := anywhere
		if dots := len(match[1]) - len(module); dots > 0 {
			base := here
			for range dots - 1 {
				base = path.Dir(base)
			}
			bases = []string{base}
		}
		if module != "" {
			add(bases, module)
		}
		for line := range strings.Lines(strings.Trim(match[2], "()")) {
			line, _, _ = strings.Cut(line, "#")
			for name := range strings.SplitSeq(line, ",") {
				if name = pythonName().FindString(strings.TrimSpace(name)); name != "" {
					add(bases, strings.TrimPrefix(module+"."+name, "."))
				}
			}
		}
	}
	return out
}
