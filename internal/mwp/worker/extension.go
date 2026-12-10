package worker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const (
	ollamaPackage    = "pi-ollama-cloud"
	ollamaGitPath    = "github.com/fgrehm/pi-ollama-cloud"
	packageEntryFile = "index.ts"
)

func (c Config) ollamaExtension(agentDir string) string {
	if c.OllamaExtension != "" {
		return c.OllamaExtension
	}
	return resolvePackageEntry(agentDir, ollamaPackage, ollamaGitPath)
}

func resolvePackageEntry(agentDir, name, gitPath string) string {
	fallback := filepath.Join(agentDir, "git", filepath.FromSlash(gitPath))
	dirs := settingsPackageDirs(agentDir, name)
	dirs = append(dirs, filepath.Join(agentDir, "npm", "node_modules", name), fallback)
	for _, dir := range dirs {
		if entry := packageEntry(dir); entry != "" {
			return entry
		}
	}
	return filepath.Join(fallback, packageEntryFile)
}

func settingsPackageDirs(agentDir, name string) []string {
	data, err := os.ReadFile(filepath.Join(agentDir, "settings.json"))
	if err != nil {
		return nil
	}
	var settings struct {
		Packages []json.RawMessage `json:"packages"`
	}
	if json.Unmarshal(data, &settings) != nil {
		return nil
	}
	var dirs []string
	for _, raw := range settings.Packages {
		if dir := packageSourceDir(agentDir, name, packageSource(raw)); dir != "" {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

func packageSource(raw json.RawMessage) string {
	var source string
	if json.Unmarshal(raw, &source) == nil {
		return source
	}
	var entry struct {
		Source string `json:"source"`
	}
	if json.Unmarshal(raw, &entry) == nil {
		return entry.Source
	}
	return ""
}

func packageSourceDir(agentDir, name, source string) string {
	source = strings.TrimSpace(source)
	if spec, ok := strings.CutPrefix(source, "npm:"); ok {
		pkg := spec
		if i := strings.LastIndex(spec, "@"); i > 0 {
			pkg = spec[:i]
		}
		if pkg != name {
			return ""
		}
		return filepath.Join(agentDir, "npm", "node_modules", filepath.FromSlash(pkg))
	}
	if path := gitSourcePath(source); path != "" {
		if filepath.Base(path) != name {
			return ""
		}
		return filepath.Join(agentDir, "git", filepath.FromSlash(path))
	}
	if strings.HasPrefix(source, "/") || strings.HasPrefix(source, "./") || strings.HasPrefix(source, "../") || strings.HasPrefix(source, "~/") {
		path, err := expandHome(source)
		if err != nil {
			return ""
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(agentDir, path)
		}
		if filepath.Base(path) != name {
			return ""
		}
		return path
	}
	return ""
}

func gitSourcePath(source string) string {
	rest, ok := strings.CutPrefix(source, "git:")
	if !ok {
		for _, scheme := range []string{"https://", "http://", "ssh://"} {
			if after, found := strings.CutPrefix(source, scheme); found {
				rest, ok = after, true
				break
			}
		}
	}
	if !ok {
		return ""
	}
	for _, scheme := range []string{"https://", "http://", "ssh://"} {
		rest = strings.TrimPrefix(rest, scheme)
	}
	if at := strings.Index(rest, "@"); at >= 0 && at < strings.IndexAny(rest, ":/") {
		rest = rest[at+1:]
	}
	if host, path, found := strings.Cut(rest, ":"); found && !strings.Contains(host, "/") {
		rest = host + "/" + path
	}
	if slash := strings.LastIndex(rest, "/"); slash >= 0 {
		if at := strings.LastIndex(rest[slash:], "@"); at >= 0 {
			rest = rest[:slash+at]
		}
	}
	rest = strings.TrimSuffix(strings.TrimSuffix(rest, "/"), ".git")
	if strings.Contains(rest, "..") || strings.Count(rest, "/") < 2 {
		return ""
	}
	return rest
}

func packageEntry(dir string) string {
	if data, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil {
		var manifest struct {
			Pi struct {
				Extensions []string `json:"extensions"`
			} `json:"pi"`
		}
		if json.Unmarshal(data, &manifest) == nil {
			for _, ext := range manifest.Pi.Extensions {
				if ext == "" || strings.ContainsAny(ext, "*?[!") {
					continue
				}
				path := filepath.Join(dir, filepath.FromSlash(ext))
				if regularFile(path) {
					return path
				}
			}
		}
	}
	if path := filepath.Join(dir, packageEntryFile); regularFile(path) {
		return path
	}
	return ""
}

func regularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
