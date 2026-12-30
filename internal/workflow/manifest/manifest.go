// Package manifest reads workflows written as files: what a workflow is
// called, what its sessions are told, and the stages its runs go through.
package manifest

import (
	"bytes"
	"cmp"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/flow"
)

// DSL is the version of the format.
const DSL = "2.0.0"

// MaxStages is how many stages a workflow may have.
const MaxStages = 16

// SchemaJSON is the format as a JSON Schema, for editors.
//
//go:embed workflow.schema.json
var SchemaJSON []byte

// Suffixes are how the names of manifest files end.
var Suffixes = []string{".workflow.yaml", ".workflow.yml", ".workflow.json"}

// Manifest is a workflow file.
type Manifest struct {
	Document Document `yaml:"document"`
	// Lead is the model role whose pool leads the sessions.
	Lead string `yaml:"lead"`
	// Prompt is what every session is told, or the Markdown file that has it.
	Prompt string `yaml:"prompt"`
	// Recovery is the stage a recovery pass starts at; empty for the first.
	Recovery string  `yaml:"recovery"`
	Stages   []Stage `yaml:"stages"`
	// Outcomes say what each outcome means here, for the handoff tool.
	Outcomes map[spec.Outcome]string `yaml:"outcomes"`
	// Tools are the tools of a workflow without stages.
	Tools []string `yaml:"tools"`
	// Limits hold the sessions back from what the agent's own tools can do.
	Limits Limits `yaml:"limits"`

	system *prompt.Source
	flow   *flow.Definition
}

// Limits are what sessions may not do with the agent's own tools.
type Limits struct {
	// EditFiles is how many files one request may change; zero is no limit.
	EditFiles int `yaml:"edit_files"`
	// Refuse are tools a session is refused, each with the reason it is told.
	Refuse map[string]string `yaml:"refuse"`
	// ReadOnlyScripts refuses scripts that ask to write, with this reason.
	ReadOnlyScripts string `yaml:"read_only_scripts"`
}

// Document names a workflow.
type Document struct {
	DSL     string `yaml:"dsl"`
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
	Title   string `yaml:"title"`
	// Summary says what the workflow is for; home picks workflows by it.
	Summary string `yaml:"summary"`
}

// Stage is one stage as a manifest writes it; see flow.Stage.
type Stage struct {
	Name     string `yaml:"name"`
	Label    string `yaml:"label"`
	Artifact string `yaml:"artifact"`
	// Contract is what the model reads when the stage starts, or the Markdown
	// file that has it.
	Contract  string                  `yaml:"contract"`
	Starts    string                  `yaml:"starts"`
	Routes    map[spec.Outcome]string `yaml:"routes"`
	Handoff   Handoff                 `yaml:"handoff"`
	Questions int                     `yaml:"questions"`
	Tools     []string                `yaml:"tools"`
	Builds    bool                    `yaml:"builds"`
	Now       string                  `yaml:"now"`
}

// Handoff is the form of what a stage hands on. Research, plan and execute
// have one of their own.
type Handoff struct {
	Headings []string `yaml:"headings"`
	// With are the headings an outcome needs besides.
	With map[spec.Outcome][]string `yaml:"with"`
}

// Sourcer makes the prompt of a text; file is where it is from.
type Sourcer func(file, text string) *prompt.Source

// LoadFile reads a manifest a user wrote. Its texts reach the model as they
// are, and it reads only files in its own directory.
func LoadFile(file string) (m *Manifest, err error) {
	root, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	name := filepath.Base(file)
	return Load(root.FS(), name, func(from, text string) *prompt.Source {
		return prompt.Raw(name+"/"+from, text)
	})
}

// Load reads the manifest called name in fsys.
func Load(fsys fs.FS, name string, source Sourcer) (*Manifest, error) {
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, err
	}
	m := &Manifest{}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(m); errors.Is(err, io.EOF) {
		return nil, errors.New("the workflow file is empty")
	} else if err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("a workflow file holds a single document")
	}
	if err := m.check(); err != nil {
		return nil, err
	}
	if m.system, err = m.source(fsys, "prompt", m.Prompt, source); err != nil {
		return nil, err
	}
	if len(m.Stages) == 0 {
		return m, nil
	}
	stages := make([]flow.Stage, len(m.Stages))
	for i, stage := range m.Stages {
		if stages[i], err = m.stage(fsys, stage, source); err != nil {
			return nil, fmt.Errorf("stage %q: %w", stage.Name, err)
		}
	}
	m.flow, err = flow.New(flow.Definition{
		Name: m.Document.Name, Recovery: cmp.Or(m.Recovery, m.Stages[0].Name), Outcomes: m.Outcomes, Stages: stages,
	})
	return m, err
}

// System is what every session of the workflow is told.
func (m *Manifest) System() *prompt.Source { return m.system }

// Flow is the stages of the workflow; nil when it has none.
func (m *Manifest) Flow() *flow.Definition { return m.flow }

// Role is the model role that leads the sessions.
func (m *Manifest) Role() spec.Role {
	role, ok := spec.ParseRole(m.Lead)
	if !ok {
		return spec.Orchestrator
	}
	return role
}

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9]*([_-][a-z0-9]+)*$`)

func (m *Manifest) check() error {
	doc := &m.Document
	switch {
	case doc.DSL != DSL:
		return fmt.Errorf("document.dsl is %q; this version reads %s", doc.DSL, DSL)
	case !nameRe.MatchString(doc.Name):
		return fmt.Errorf("document.name %q must be lowercase words joined by - or _", doc.Name)
	case strings.TrimSpace(doc.Summary) == "":
		return errors.New("document.summary is missing: home picks a workflow by it")
	case strings.TrimSpace(m.Prompt) == "":
		return errors.New("prompt is missing")
	case len(m.Stages) > MaxStages:
		return fmt.Errorf("%d stages are more than the %d a workflow may have", len(m.Stages), MaxStages)
	case len(m.Stages) > 0 && len(m.Tools) > 0:
		return errors.New("tools are for a workflow without stages; give each stage its own")
	case m.Limits.EditFiles < 0:
		return errors.New("limits.edit_files must not be negative")
	case len(m.Stages) == 0 && (m.Recovery != "" || len(m.Outcomes) > 0):
		return errors.New("recovery and outcomes are for a workflow with stages")
	}
	if m.Lead != "" {
		if _, ok := spec.ParseRole(m.Lead); !ok {
			return fmt.Errorf("lead %q is not a model role", m.Lead)
		}
	}
	doc.Title = cmp.Or(strings.TrimSpace(doc.Title), title(doc.Name))
	return nil
}

func title(name string) string {
	words := strings.NewReplacer("-", " ", "_", " ").Replace(name)
	return strings.ToUpper(words[:1]) + words[1:]
}

func (m *Manifest) stage(fsys fs.FS, s Stage, source Sourcer) (flow.Stage, error) {
	if !nameRe.MatchString(s.Name) {
		return flow.Stage{}, errors.New("its name must be lowercase words joined by - or _")
	}
	out := flow.Stage{
		Name: s.Name, Label: cmp.Or(s.Label, title(s.Name)), Artifact: cmp.Or(s.Artifact, s.Name+".md"),
		Starts: s.Starts, Routes: s.Routes, Questions: s.Questions, Tools: s.Tools, Builds: s.Builds, Now: s.Now,
	}
	if path.Base(out.Artifact) != out.Artifact || path.Ext(out.Artifact) != ".md" {
		return flow.Stage{}, fmt.Errorf("artifact %q must be the name of a Markdown file", s.Artifact)
	}
	if s.Questions < 0 {
		return flow.Stage{}, errors.New("questions must not be negative")
	}
	if s.Now != "" {
		return out, nil
	}
	if len(s.Handoff.Headings) > 0 {
		out.Schema = spec.Schema{Name: s.Name, File: out.Artifact, MaxBytes: spec.DefaultOutputMaxBytes, Headings: s.Handoff.Headings, OutcomeHeadings: s.Handoff.With}
		for _, outcome := range flow.Outcomes {
			if s.Routes[outcome] != "" {
				out.Schema.Outcomes = append(out.Schema.Outcomes, outcome)
			}
		}
	}
	var err error
	out.Contract, err = m.source(fsys, "contract", s.Contract, source)
	return out, err
}

// source is the prompt of a field: its text, or that of the Markdown file it
// names.
func (m *Manifest) source(fsys fs.FS, field, text string, source Sourcer) (*prompt.Source, error) {
	name := strings.TrimPrefix(strings.TrimSpace(text), "./")
	if path.Ext(name) != ".md" || strings.ContainsAny(name, " \t\n") {
		if strings.TrimSpace(text) == "" {
			return nil, fmt.Errorf("%s is missing", field)
		}
		return source(field, text), nil
	}
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", field, err)
	}
	return source(name, string(data)), nil
}

// IsFile says whether a file is named like a manifest.
func IsFile(name string) bool {
	return slices.ContainsFunc(Suffixes, func(suffix string) bool { return strings.HasSuffix(name, suffix) })
}
