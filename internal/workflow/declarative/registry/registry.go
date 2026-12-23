// Package registry discovers declarative workflow manifests from user and
// project directories and exposes them as workflow types.
package registry

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	corespec "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/driver"
	declspec "github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/spec"
)

const (
	projectConfigDir = ".endmin"
	userConfigDir    = ".endmin-cli"
	workflowsDir     = "workflows"
	routingPrompt    = "Run the declarative workflow {{.Title}}.\n\n{{.Summary}}\n\nSteps: {{.Steps}}"
)

var manifestSuffixes = []string{".workflow.yaml", ".workflow.yml", ".workflow.json"}

func DefaultDirs(homeDir, projectDir string) []string {
	var dirs []string
	if projectDir != "" {
		dirs = append(dirs, filepath.Join(projectDir, projectConfigDir, workflowsDir))
	}
	if homeDir != "" {
		dirs = append(dirs, filepath.Join(homeDir, userConfigDir, workflowsDir))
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
	types, discoverErrs := Discover(DefaultDirs(homeDir, projectDir)...)
	return types, append(errs, discoverErrs...)
}

func Discover(dirs ...string) ([]adapter.Type, []error) {
	return DiscoverWithOptions(nil, dirs...)
}

func DiscoverWithOptions(opts []driver.Option, dirs ...string) ([]adapter.Type, []error) {
	var types []adapter.Type
	var errs []error
	seen := map[string]bool{}
	for _, dir := range dirs {
		files, err := manifestFiles(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, path := range files {
			m, err := declspec.LoadFile(path)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", path, err))
				continue
			}
			if err := validateNames(m); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", path, err))
				continue
			}
			if seen[m.Document.Name] {
				continue
			}
			seen[m.Document.Name] = true
			types = append(types, toAdapterType(m, opts))
		}
	}
	return types, errs
}

func validateNames(m *declspec.Manifest) error {
	if !canonicalName(m.Document.Name) {
		return fmt.Errorf("workflow name %q must be lowercase with no surrounding spaces", m.Document.Name)
	}
	for i := range m.Do {
		name := m.Do[i].Name
		if !canonicalName(name) {
			return fmt.Errorf("step name %q must be lowercase with no surrounding spaces", name)
		}
	}
	return nil
}

func canonicalName(name string) bool {
	return name == strings.ToLower(strings.TrimSpace(name))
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
		return nil, fmt.Errorf("workflow directory %q: %w", dir, err)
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

func ToAdapterType(m *declspec.Manifest) adapter.Type {
	return toAdapterType(m, nil)
}

func toAdapterType(m *declspec.Manifest, opts []driver.Option) adapter.Type {
	title := strings.TrimSpace(m.Document.Title)
	if title == "" {
		title = m.Document.Name
	}
	entries := make([]adapter.Entry, 0, len(m.Do))
	for i := range m.Do {
		entries = append(entries, adapter.Entry{Name: m.Do[i].Name})
	}
	return adapter.Type{
		Name:        m.Document.Name,
		Title:       title,
		Description: m.Document.Summary,
		Entries:     entries,
		Lead:        leadRole(m.Do),
		Prompt:      routingPromptFor(m, title),
		Describe: func(corespec.ModelConfig) adapter.Description {
			return adapter.Description{}
		},
		New: func(deps adapter.Deps) (adapter.Driver, error) {
			return driver.New(m, deps, opts...)
		},
	}
}

func routingPromptFor(m *declspec.Manifest, title string) prompt.Text {
	steps := make([]string, 0, len(m.Do))
	for i := range m.Do {
		steps = append(steps, m.Do[i].Name)
	}
	return prompt.New("declarative/"+m.Document.Name, routingPrompt, "Title", "Summary", "Steps").With(map[string]any{
		"Title":   title,
		"Summary": strings.TrimSpace(m.Document.Summary),
		"Steps":   strings.Join(steps, ", "),
	})
}

func leadRole(steps []declspec.Step) corespec.Role {
	role, ok := findRole(steps)
	if !ok || role == "" {
		return corespec.Orchestrator
	}
	return role
}

func findRole(steps []declspec.Step) (corespec.Role, bool) {
	for i := range steps {
		step := &steps[i]
		if step.Call != nil {
			role, _ := corespec.ParseRole(step.Call.With.Role)
			return role, true
		}
		if step.Try == nil {
			continue
		}
		if role, ok := findRole(step.Try.Do); ok {
			return role, true
		}
		for j := range step.Try.Catch {
			if role, ok := findRole(step.Try.Catch[j].Do); ok {
				return role, true
			}
		}
	}
	return "", false
}
