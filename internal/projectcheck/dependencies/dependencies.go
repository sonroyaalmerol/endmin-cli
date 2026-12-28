// Package dependencies reads from a project's manifests, lock files and imports
// which version of a dependency it uses, what asks for it and which files use it.
package dependencies

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"golang.org/x/mod/modfile"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	maxFileBytes = 16 << 20
	maxListed    = 40
	nodeModules  = "node_modules/"
)

var ErrNotUsed = errors.New("no manifest, lock file or import names it")

type Version struct {
	File     string
	Version  string
	Note     string
	Required []string
}

type Report struct {
	Name     string
	Declared []Version
	Resolved []Version
	Files    []string
	Unread   []string
}

type reader func(file string, data []byte, name string, r *Report) error

var readers = map[string]reader{
	"go.mod":            goModule,
	"package.json":      packageJSON,
	"package-lock.json": packageLock,
	"Cargo.toml":        cargoManifest,
	"Cargo.lock":        tomlLock,
	"uv.lock":           tomlLock,
	"poetry.lock":       tomlLock,
	"pyproject.toml":    pyproject,
	"requirements.txt":  requirements,
}

var unread = []string{"pnpm-lock.yaml", "yarn.lock", "bun.lock", "Pipfile.lock", "Gemfile.lock", "composer.lock"}

func Inspect(ctx context.Context, root, name string) (Report, error) {
	r := Report{Name: name}
	uses := importers(name)
	err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if file == root {
				return err
			}
			return nil
		}
		if entry.IsDir() {
			if file != root && (strings.HasPrefix(entry.Name(), ".") || slices.Contains([]string{"node_modules", "vendor", "target", "dist", "__pycache__", "venv"}, entry.Name())) {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if slices.Contains(unread, entry.Name()) {
			r.Unread = append(r.Unread, rel)
			return nil
		}
		read, manifest := readers[entry.Name()]
		use := uses[path.Ext(entry.Name())]
		if !manifest && use == nil || !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil || info.Size() > maxFileBytes {
			return nil
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return nil
		}
		if manifest {
			if err := read(rel, data, name, &r); err != nil {
				r.Unread = append(r.Unread, rel)
			}
			return nil
		}
		if use.Match(data) {
			r.Files = append(r.Files, rel)
		}
		return nil
	})
	if err == nil && len(r.Declared)+len(r.Resolved)+len(r.Files) == 0 {
		err = fmt.Errorf("%w: %s", ErrNotUsed, name)
	}
	return r, err
}

func importers(name string) map[string]*regexp.Regexp {
	quoted := regexp.QuoteMeta(name)
	module := regexp.QuoteMeta(strings.ReplaceAll(name, "-", "_"))
	script := regexp.MustCompile(`(?m)(?:from|import|require\(|import\()\s*["']` + quoted + `(?:/[^"']*)?["']`)
	out := map[string]*regexp.Regexp{
		".go": regexp.MustCompile(`(?m)^\s*(?:import\s+)?(?:[\w.]+\s+)?"` + quoted + `(?:/[^"]*)?"\s*(?://.*)?$`),
		".py": regexp.MustCompile(`(?mi)^\s*(?:import|from)\s+` + module + `\b`),
		".rs": regexp.MustCompile(`(?m)(?:\buse\s+|[^\w:])` + module + `::|\bextern\s+crate\s+` + module + `\b`),
	}
	for _, ext := range []string{".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts", ".vue", ".svelte"} {
		out[ext] = script
	}
	return out
}

func goModule(file string, data []byte, name string, r *Report) error {
	mod, err := modfile.Parse(file, data, nil)
	if err != nil {
		if mod, err = modfile.ParseLax(file, data, nil); err != nil {
			return err
		}
	}
	for _, req := range mod.Require {
		if req.Mod.Path != name && !strings.HasPrefix(name, req.Mod.Path+"/") {
			continue
		}
		found := Version{File: file, Version: req.Mod.Path + " " + req.Mod.Version}
		if req.Indirect {
			found.Note = "indirect, `go mod why -m " + req.Mod.Path + "` names what needs it"
		}
		for _, swap := range mod.Replace {
			if swap.Old.Path == req.Mod.Path && (swap.Old.Version == "" || swap.Old.Version == req.Mod.Version) {
				found.Note = strings.TrimPrefix(found.Note+", replaced by "+strings.TrimSpace(swap.New.Path+" "+swap.New.Version), ", ")
			}
		}
		r.Declared = append(r.Declared, found)
	}
	return nil
}

func packageJSON(file string, data []byte, name string, r *Report) error {
	var kinds map[string]json.RawMessage
	if err := json.Unmarshal(data, &kinds); err != nil {
		return err
	}
	for _, kind := range []string{"dependencies", "devDependencies", "peerDependencies", "optionalDependencies"} {
		var wanted map[string]string
		if kinds[kind] == nil {
			continue
		}
		if err := json.Unmarshal(kinds[kind], &wanted); err != nil {
			return err
		}
		if version, ok := wanted[name]; ok {
			r.Declared = append(r.Declared, Version{File: file, Version: version, Note: kind})
		}
	}
	return nil
}

func packageLock(file string, data []byte, name string, r *Report) error {
	var lock struct {
		Packages map[string]struct {
			Version      string            `json:"version"`
			Dependencies map[string]string `json:"dependencies"`
			Dev          map[string]string `json:"devDependencies"`
			Optional     map[string]string `json:"optionalDependencies"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		return err
	}
	if lock.Packages == nil {
		return errors.New("the lock file lists no packages")
	}
	required := map[string][]string{}
	for _, at := range slices.Sorted(maps.Keys(lock.Packages)) {
		pkg := lock.Packages[at]
		for _, wanted := range []map[string]string{pkg.Dependencies, pkg.Dev, pkg.Optional} {
			if _, ok := wanted[name]; !ok {
				continue
			}
			who := at
			if i := strings.LastIndex(at, nodeModules); i >= 0 {
				who = at[i+len(nodeModules):]
			}
			if at == "" {
				who = "this project"
			}
			for dir := at; ; dir = strings.TrimSuffix(dir[:max(0, strings.LastIndex(dir, nodeModules))], "/") {
				key := strings.TrimPrefix(dir+"/"+nodeModules+name, "/")
				if _, ok := lock.Packages[key]; ok {
					required[key] = append(required[key], who)
					break
				}
				if dir == "" {
					break
				}
			}
			break
		}
	}
	for _, at := range slices.Sorted(maps.Keys(lock.Packages)) {
		if strings.HasSuffix("/"+at, "/"+nodeModules+name) {
			r.Resolved = append(r.Resolved, Version{File: file, Version: lock.Packages[at].Version, Note: at, Required: required[at]})
		}
	}
	return nil
}

func tomlLock(file string, data []byte, name string, r *Report) error {
	var lock struct {
		Package []struct {
			Name         string `toml:"name"`
			Version      string `toml:"version"`
			Dependencies any    `toml:"dependencies"`
		} `toml:"package"`
	}
	if err := toml.Unmarshal(data, &lock); err != nil {
		return err
	}
	var required []string
	for _, pkg := range lock.Package {
		if slices.ContainsFunc(dependencyNames(pkg.Dependencies), func(dep string) bool { return same(dep, name) }) {
			required = append(required, pkg.Name+" "+pkg.Version)
		}
	}
	for _, pkg := range lock.Package {
		if same(pkg.Name, name) {
			r.Resolved = append(r.Resolved, Version{File: file, Version: pkg.Version, Required: required})
		}
	}
	return nil
}

// dependencyNames reads the three forms lock files use: Cargo's "name version"
// strings, uv's tables with a name, and Poetry's table keyed by name.
func dependencyNames(value any) []string {
	var names []string
	switch deps := value.(type) {
	case map[string]any:
		names = slices.Sorted(maps.Keys(deps))
	case []map[string]any:
		for _, dep := range deps {
			if name, ok := dep["name"].(string); ok {
				names = append(names, name)
			}
		}
	case []any:
		for _, dep := range deps {
			switch dep := dep.(type) {
			case string:
				name, _, _ := strings.Cut(dep, " ")
				names = append(names, name)
			case map[string]any:
				if name, ok := dep["name"].(string); ok {
					names = append(names, name)
				}
			}
		}
	}
	return names
}

func same(a, b string) bool {
	fold := func(name string) string {
		return strings.ToLower(strings.NewReplacer("_", "-", ".", "-").Replace(name))
	}
	return fold(a) == fold(b)
}

func cargoManifest(file string, data []byte, name string, r *Report) error {
	var manifest map[string]any
	if err := toml.Unmarshal(data, &manifest); err != nil {
		return err
	}
	var visit func(table map[string]any, at string)
	visit = func(table map[string]any, at string) {
		for _, key := range slices.Sorted(maps.Keys(table)) {
			inner, ok := table[key].(map[string]any)
			if !ok {
				continue
			}
			where := strings.TrimPrefix(at+"."+key, ".")
			if !strings.HasSuffix(key, "dependencies") {
				if at == "" || strings.HasPrefix(at, "target") {
					visit(inner, where)
				}
				continue
			}
			for _, dep := range slices.Sorted(maps.Keys(inner)) {
				if same(dep, name) {
					r.Declared = append(r.Declared, Version{File: file, Version: constraint(inner[dep]), Note: where})
				}
			}
		}
	}
	visit(manifest, "")
	return nil
}

func constraint(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case map[string]any:
		for _, key := range []string{"version", "path", "git", "workspace"} {
			if v, ok := value[key]; ok {
				return fmt.Sprintf("%s %v", key, v)
			}
		}
	}
	return "unspecified version"
}

var requirement = regexp.MustCompile(`^\s*([A-Za-z0-9][\w.-]*)(?:\[[^\]]*\])?\s*([^#;]*)`)

func declareRequirement(file, line, note, name string, r *Report) {
	if m := requirement.FindStringSubmatch(line); m != nil && same(m[1], name) {
		version := strings.TrimSpace(m[2])
		if version == "" {
			version = "any version"
		}
		r.Declared = append(r.Declared, Version{File: file, Version: version, Note: note})
	}
}

func requirements(file string, data []byte, name string, r *Report) error {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		declareRequirement(file, scanner.Text(), "", name, r)
	}
	return scanner.Err()
}

func pyproject(file string, data []byte, name string, r *Report) error {
	var manifest struct {
		Project struct {
			Dependencies []string            `toml:"dependencies"`
			Optional     map[string][]string `toml:"optional-dependencies"`
		} `toml:"project"`
		Groups map[string][]any `toml:"dependency-groups"`
		Tool   struct {
			Poetry struct {
				Dependencies map[string]any `toml:"dependencies"`
			} `toml:"poetry"`
		} `toml:"tool"`
	}
	if err := toml.Unmarshal(data, &manifest); err != nil {
		return err
	}
	for _, line := range manifest.Project.Dependencies {
		declareRequirement(file, line, "dependencies", name, r)
	}
	for _, extra := range slices.Sorted(maps.Keys(manifest.Project.Optional)) {
		for _, line := range manifest.Project.Optional[extra] {
			declareRequirement(file, line, "optional "+extra, name, r)
		}
	}
	for _, group := range slices.Sorted(maps.Keys(manifest.Groups)) {
		for _, line := range manifest.Groups[group] {
			if line, ok := line.(string); ok {
				declareRequirement(file, line, "group "+group, name, r)
			}
		}
	}
	for _, dep := range slices.Sorted(maps.Keys(manifest.Tool.Poetry.Dependencies)) {
		if same(dep, name) {
			r.Declared = append(r.Declared, Version{File: file, Version: constraint(manifest.Tool.Poetry.Dependencies[dep]), Note: "poetry"})
		}
	}
	return nil
}

func (r Report) String() string {
	var out base.TextBuffer
	list := func(title string, versions []Version) {
		for _, v := range versions[:min(len(versions), maxListed)] {
			out.Addf("%s %s: %s", title, v.File, v.Version)
			if v.Note != "" {
				out.Addf(" (%s)", v.Note)
			}
			if len(v.Required) > 0 {
				out.Addf(", required by %s", capped(v.Required))
			}
			out.Add("\n")
		}
		if hidden := len(versions) - maxListed; hidden > 0 {
			out.Addf("%s: %d more\n", title, hidden)
		}
	}
	list("declared", r.Declared)
	list("resolved", r.Resolved)
	if len(r.Files) > 0 {
		out.Addf("imported by %d files: %s\n", len(r.Files), capped(r.Files))
	} else {
		out.Add("no source file imports it by this name\n")
	}
	if len(r.Unread) > 0 {
		out.Addf("not read: %s\n", capped(r.Unread))
	}
	return strings.TrimSpace(out.String())
}

func capped(items []string) string {
	shown := strings.Join(items[:min(len(items), maxListed)], ", ")
	if hidden := len(items) - maxListed; hidden > 0 {
		shown += fmt.Sprintf(" and %d more", hidden)
	}
	return shown
}
