// Package declared turns the workflows users write as files into types the
// host can run: those with stages on the engine coding runs on, the others as
// a session with their prompt and tools.
package declared

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/contract"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/builtin"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/flow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/limits"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/manifest"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const (
	projectConfigDir = ".endmin"
	userConfigDir    = ".endmin-cli"
	workflowsDir     = "workflows"
)

// DefaultDirs are where the workflows of a project and of the user are, the
// project's first.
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

// Discover loads the workflows of the directories. The first of a name wins,
// and one that cannot be loaded is left out with an error.
func Discover(dirs ...string) ([]adapter.Type, []error) {
	var types []adapter.Type
	var errs []error
	seen := map[string]bool{}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, fmt.Errorf("workflow directory %q: %w", dir, err))
			}
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !manifest.IsFile(entry.Name()) {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			m, err := Load(path)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", path, err))
				continue
			}
			if !seen[m.Document.Name] {
				seen[m.Document.Name] = true
				types = append(types, Type(m))
			}
		}
	}
	return types, errs
}

// Load reads a user's workflow and checks that sessions can have the tools it
// names.
func Load(path string) (*manifest.Manifest, error) {
	m, err := manifest.LoadFile(path)
	if err != nil {
		return nil, err
	}
	if slices.Contains(builtin.Names(), m.Document.Name) {
		return nil, fmt.Errorf("document.name %q is the name of a built-in workflow", m.Document.Name)
	}
	if len(m.Stages) == 0 && len(m.Tools) == 0 {
		return nil, errors.New("the workflow has neither stages nor tools")
	}
	return m, checkTools(m)
}

// Type is a user's workflow as the host sees it.
func Type(m *manifest.Manifest) adapter.Type {
	t := adapter.Type{
		Name:        m.Document.Name,
		Lead:        m.Role(),
		Title:       m.Document.Title,
		Description: m.Document.Summary,
		Prompt:      m.System().Text(),
	}
	if m.Flow() == nil {
		return plain(m, t)
	}
	return stagedType(m, t)
}

// plain is a workflow without stages: one session, which ends the workflow
// itself.
func plain(m *manifest.Manifest, t adapter.Type) adapter.Type {
	tools := func(deps adapter.Deps, servers []toolkit.Tool) []toolkit.Tool {
		return append(ownTools(deps, servers), adapter.FinishTool(m.Document.Name, contract.Schema{}, deps.Finish))
	}
	listed := tools(adapter.Deps{}, serverTools(m))
	t.Tools = toolkit.Names(listed)
	t.Describe = func(spec.ModelConfig) adapter.Description { return toolkit.Describe(listed) }
	t.ToolSets = func(desc adapter.Description) (known, active []string) {
		return knownTools(desc), append(sessionTools(m, m.Tools), adapter.FinishToolName)
	}
	t.New = func(deps adapter.Deps) (adapter.Driver, error) {
		servers, err := connect(m, deps)
		if err != nil {
			return nil, err
		}
		kit, err := toolkit.NewDriver(tools(deps, servers.tools), toolkit.Options{Limits: guard(m, deps), Open: opener(deps)})
		if err != nil {
			return nil, errors.Join(err, servers.close())
		}
		return &plainDriver{Driver: kit, servers: servers}, nil
	}
	return t
}

type plainDriver struct {
	*toolkit.Driver
	servers *servers
}

func (d *plainDriver) Close() error { return errors.Join(d.Driver.Close(), d.servers.close()) }

// opener opens a session with first as its first message.
func opener(deps adapter.Deps) func(context.Context, string) error {
	return func(ctx context.Context, first string) error {
		_, err := deps.Host.NewSession(ctx, spec.NewSessionSpec{Send: &spec.SendSpec{Text: first}})
		return err
	}
}

func guard(m *manifest.Manifest, deps adapter.Deps) *limits.Guard {
	return limits.New(m.Limits, cwdOf(deps))
}

func cwdOf(deps adapter.Deps) func() string {
	return func() string {
		if deps.Host == nil {
			return ""
		}
		return deps.Host.Cwd()
	}
}

// stagedType is a workflow with stages, on the stage engine.
func stagedType(m *manifest.Manifest, t adapter.Type) adapter.Type {
	def := m.Flow()
	t.Prompt = prompt.Join(stagedPrompt.With(map[string]any{"Title": m.Document.Title, "Stages": stageNames(def)}), t.Prompt)
	for _, stage := range def.Stages {
		if stage.Now == "" {
			t.Entries = append(t.Entries, adapter.Entry{Name: stage.Name, Description: stage.Starts})
		}
	}
	offers := func(stage int) []string {
		return append(sessionTools(m, def.Stages[stage].Tools), engine.ToolHandoff, engine.ToolControl)
	}
	var contractErr error
	t.Contracts, contractErr = workflow.ContractFS(def.Stages, nil)
	own := toolkit.Describe(ownTools(adapter.Deps{}, serverTools(m)))
	t.Stages = &adapter.Stages{Flow: def, Tools: offers}
	t.Describe = func(spec.ModelConfig) adapter.Description { return describe(def, -1, own) }
	for _, tool := range t.Describe(spec.ModelConfig{}).Tools {
		t.Tools = append(t.Tools, tool.Name)
	}
	t.ToolSets = func(desc adapter.Description) (known, active []string) {
		var listed []string
		for _, stage := range def.Stages {
			listed = append(listed, stage.Tools...)
		}
		return knownTools(desc), slices.Compact(slices.Sorted(slices.Values(sessionTools(m, listed))))
	}
	t.New = func(deps adapter.Deps) (adapter.Driver, error) {
		if contractErr != nil {
			return nil, contractErr
		}
		return newStaged(m, deps, t.Contracts, offers)
	}
	return t
}

func describe(def *flow.Definition, stage int, own adapter.Description) adapter.Description {
	return adapter.Description{Tools: append(engine.Tools(def, stage), own.Tools...), Commands: engine.Commands()}
}
