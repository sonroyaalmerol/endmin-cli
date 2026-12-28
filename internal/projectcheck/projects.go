package projectcheck

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

func Directory(root, dir string) (string, error) {
	if dir == "" || dir == "." {
		return root, nil
	}
	if !filepath.IsLocal(dir) {
		return "", fmt.Errorf("expected a workspace-relative project directory, got %q", dir)
	}
	path := root
	for _, part := range strings.Split(filepath.Clean(dir), string(filepath.Separator)) {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%q is not a project directory", dir)
		}
	}
	return path, nil
}

func skippedDir(name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	switch name {
	case "node_modules", "vendor", "target", "dist", "build", "testdata", "fixtures", "__pycache__", "venv", "tests", "test", "coverage":
		return true
	}
	return false
}

// uncovered are the checks of a nested project that no project above it runs:
// pytest and Node test files belong to the closest project that collects them.
func uncovered(path string, above []Command) []Command {
	collected := func(names ...string) bool {
		return slices.ContainsFunc(above, func(cmd Command) bool { return slices.Contains(names, cmd.Name) })
	}
	return slices.DeleteFunc(Detect(path), func(cmd Command) bool {
		switch cmd.Name {
		case pytestTest:
			return collected(pytestTest) && !exists(filepath.Join(path, "pytest.ini")) && !hasPytestConfig(path)
		case nodeTest:
			return collected(nodeTest, npmTest) && !exists(filepath.Join(path, "package.json"))
		}
		return false
	})
}

// Touched are the checks of the nested projects that hold one of files, which
// are relative to root.
func Touched(root string, files []string) []Command {
	type project struct {
		checks []Command
		sealed bool
	}
	found := map[string]project{".": {checks: Detect(root)}}
	var visit func(string) project
	visit = func(dir string) project {
		if known, ok := found[dir]; ok {
			return known
		}
		here := visit(path.Dir(dir))
		full := filepath.Join(root, filepath.FromSlash(dir))
		here.sealed = here.sealed || skippedDir(path.Base(dir)) || exists(filepath.Join(full, ".git"))
		if !here.sealed {
			own := uncovered(full, here.checks)
			for i := range own {
				own[i].Dir = dir
			}
			here.checks = slices.Concat(here.checks, own)
		}
		found[dir] = here
		return here
	}
	var out []Command
	for _, file := range files {
		if !filepath.IsLocal(filepath.FromSlash(file)) {
			continue
		}
		for _, cmd := range visit(path.Dir(path.Clean(file))).checks {
			if cmd.Dir != "" && !slices.ContainsFunc(out, func(c Command) bool { return c.Dir == cmd.Dir && c.Name == cmd.Name }) {
				out = append(out, cmd)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Command) int { return strings.Compare(a.Dir, b.Dir) })
	return out
}

// Request asks for the same check through a tool call.
func (c Command) Request() Request {
	runner, kind, _ := strings.Cut(c.Name, "-")
	if kind == "vet" {
		kind = c.Kind
	}
	return Request{Dir: c.Dir, Runner: runner, Kind: kind}
}

// OfKind are the checks of kind in each project, and for a project without one
// its tests, or whatever it has instead.
func OfKind(commands []Command, kind string) []Request {
	byDir := map[string][]Request{}
	var dirs []string
	for _, cmd := range commands {
		if _, ok := byDir[cmd.Dir]; !ok {
			dirs = append(dirs, cmd.Dir)
		}
		if req := cmd.Request(); !slices.ContainsFunc(byDir[cmd.Dir], func(r Request) bool { return r.Runner == req.Runner && r.Kind == req.Kind }) {
			byDir[cmd.Dir] = append(byDir[cmd.Dir], req)
		}
	}
	var out []Request
	for _, dir := range dirs {
		for _, want := range []string{kind, KindTest, KindBuild, byDir[dir][0].Kind} {
			before := len(out)
			for _, req := range byDir[dir] {
				if req.Kind == want {
					out = append(out, req)
				}
			}
			if len(out) > before {
				break
			}
		}
	}
	return out
}

func Projects(root string) ([]Command, error) {
	var out []Command
	var visit func(string, int, []Command) error
	visit = func(dir string, depth int, above []Command) error {
		path := filepath.Join(root, dir)
		if dir != "" && exists(filepath.Join(path, ".git")) {
			return nil
		}
		own := uncovered(path, above)
		above = slices.Concat(above, own)
		for _, cmd := range own {
			cmd.Dir = filepath.ToSlash(dir)
			out = append(out, cmd)
			if len(out) > 128 {
				return fmt.Errorf("too many checks under %s, select a project directory", root)
			}
		}
		if depth == 4 {
			return nil
		}
		entries, err := os.ReadDir(path)
		if dir != "" && (errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist)) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if !entry.IsDir() || skippedDir(name) {
				continue
			}
			if err := visit(filepath.Join(dir, name), depth+1, above); err != nil {
				return err
			}
		}
		return nil
	}
	err := visit("", 0, nil)
	return out, err
}

func hasTests(root string, patterns ...string) bool {
	return hasTestsIn(root, []string{"", "test", "tests"}, patterns...)
}

func hasTestsIn(root string, dirs []string, patterns ...string) bool {
	for _, dir := range dirs {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() {
				continue
			}
			for _, pattern := range patterns {
				if match, err := filepath.Match(pattern, entry.Name()); err == nil && match {
					return true
				}
			}
		}
	}
	return false
}
