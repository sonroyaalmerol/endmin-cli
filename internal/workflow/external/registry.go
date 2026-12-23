package external

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	corespec "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

const (
	projectConfigDir = ".endmin"
	userConfigDir    = ".endmin-cli"
	driversDir       = "drivers"
	routingPrompt    = "Run the external workflow {{.Title}}.\n\n{{.Summary}}\n\nEntries: {{.Entries}}"
	allowProjectEnv  = "ENDMIN_ALLOW_PROJECT_DRIVERS"
)

var manifestSuffixes = []string{".driver.json", ".driver.yaml", ".driver.yml"}

func DefaultDirs(homeDir, projectDir string) []string {
	var dirs []string
	if projectDir != "" {
		dirs = append(dirs, filepath.Join(projectDir, projectConfigDir, driversDir))
	}
	if homeDir != "" {
		dirs = append(dirs, filepath.Join(homeDir, userConfigDir, driversDir))
	}
	return dirs
}

func DiscoverDefault() ([]adapter.Type, []error) {
	homeDir, homeErr := os.UserHomeDir()
	projectDir, projectErr := os.Getwd()
	var errs []error
	if homeErr != nil {
		errs = append(errs, fmt.Errorf("user home directory: %w", homeErr))
	}
	if projectErr != nil {
		errs = append(errs, fmt.Errorf("project directory: %w", projectErr))
	}
	types, discoverErrs := Discover(AllowProject(), DefaultDirs(homeDir, projectDir)...)
	return types, append(errs, discoverErrs...)
}

func AllowProject() bool {
	return os.Getenv(allowProjectEnv) == "1"
}

func Discover(allowProject bool, dirs ...string) ([]adapter.Type, []error) {
	var types []adapter.Type
	var errs []error
	seen := map[string]bool{}
	for _, dir := range dirs {
		if dir == "" || (!allowProject && isProjectDir(dir)) {
			continue
		}
		files, err := manifestFiles(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, path := range files {
			m, err := LoadFile(path)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", path, err))
				continue
			}
			if seen[m.Name] {
				continue
			}
			seen[m.Name] = true
			types = append(types, ToAdapterType(m))
		}
	}
	return types, errs
}

func isProjectDir(dir string) bool {
	clean := filepath.Clean(dir)
	return filepath.Base(clean) == driversDir && filepath.Base(filepath.Dir(clean)) == projectConfigDir
}

func manifestFiles(dir string) ([]string, error) {
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("driver directory %q: %w", dir, err)
	}
	var files []string
	for _, entry := range entries {
		if entry.IsDir() || !isManifestFile(entry.Name()) {
			continue
		}
		files = append(files, filepath.Join(dir, entry.Name()))
	}
	return files, nil
}

func isManifestFile(name string) bool {
	for _, suffix := range manifestSuffixes {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

func ToAdapterType(m *Manifest) adapter.Type {
	title := strings.TrimSpace(m.Title)
	if title == "" {
		title = m.Name
	}
	toolNames := make([]string, 0, len(m.Tools))
	for _, tool := range m.Tools {
		toolNames = append(toolNames, tool.Name)
	}
	if len(toolNames) > 0 {
		prompt.Tools(toolNames...)
	}
	entries := slices.Clone(m.Entries)
	mount := prompt.New("external/"+m.Name, routingPrompt, "Title", "Summary", "Entries").With(map[string]any{
		"Title":   title,
		"Summary": strings.TrimSpace(m.Description),
		"Entries": entryNames(entries),
	})
	return adapter.Type{
		Name:        m.Name,
		Title:       title,
		Description: m.Description,
		Entries:     entries,
		Lead:        corespec.Orchestrator,
		Prompt:      mount,
		Describe: func(corespec.ModelConfig) adapter.Description {
			return adapter.Description{Tools: slices.Clone(m.Tools)}
		},
		Tools: toolNames,
		New: func(deps adapter.Deps) (adapter.Driver, error) {
			return newDriver(m, deps)
		},
	}
}

func entryNames(entries []adapter.Entry) string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name)
	}
	return strings.Join(names, ", ")
}
