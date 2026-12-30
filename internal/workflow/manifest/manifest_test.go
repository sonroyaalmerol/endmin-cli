package manifest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/contract"
)

const staged = `document:
  dsl: 2.0.0
  name: release-notes
  summary: Write release notes.
prompt: Work through the {{stages}}.
stages:
  - name: collect
    contract: collect.md
    routes: {advance: write, blocked: recover}
    handoff:
      headings: [Changes]
      with: {blocked: [Evidence]}
  - name: write
    contract: Write the notes.
    routes: {done: end, blocked: recover}
    handoff: {headings: [Notes]}
    builds: true
`

func write(t *testing.T, text string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "collect.md"), []byte("Collect the changes since {{last}}."), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "notes.workflow.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestAUsersWorkflowReachesTheModelAsWritten(t *testing.T) {
	m, err := LoadFile(write(t, staged))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.System().Text().String(); got != "Work through the {{stages}}." {
		t.Fatalf("prompt = %q, want the text with its braces", got)
	}
	if got := m.Flow().Stages[0].Contract.Text().String(); got != "Collect the changes since {{last}}." {
		t.Fatalf("contract = %q, want the file's text", got)
	}
	if m.Document.Title != "Release notes" || m.Role() != spec.Orchestrator || m.Flow().RecoveryStage() != 0 {
		t.Fatalf("title %q, role %q, recovery %d; want the defaults", m.Document.Title, m.Role(), m.Flow().RecoveryStage())
	}
	first := m.Flow().Stages[0]
	if first.Label != "Collect" || first.Artifact != "collect.md" || first.Folder != "01_collect" {
		t.Fatalf("stage = %+v, want its label, artifact and folder from its name", first)
	}
	if !slices.Equal(first.Schema.Outcomes, []spec.Outcome{spec.OutcomeAdvance, spec.OutcomeBlocked}) || !slices.Equal(first.Schema.OutcomeHeadings[spec.OutcomeBlocked], []string{"Evidence"}) {
		t.Fatalf("schema = %+v, want the outcomes of the routes and the headings of blocked", first.Schema)
	}
}

func TestAWorkflowThatCannotRunIsRefused(t *testing.T) {
	for name, tc := range map[string]struct{ old, new, want string }{
		"version":       {"dsl: 2.0.0", "dsl: 1.0.0", "this version reads 2.0.0"},
		"name":          {"name: release-notes", "name: Release Notes", "must be lowercase"},
		"summary":       {"summary: Write release notes.", "summary: ''", "summary is missing"},
		"unknown field": {"builds: true", "build: true", "field build not found"},
		"role":          {"prompt: Work", "lead: nobody\nprompt: Work", `lead "nobody"`},
		"no headings":   {"handoff: {headings: [Notes]}", "questions: 1", "no headings"},
		"nowhere":       {"advance: write", "advance: nowhere", `leads to "nowhere"`},
		"outside":       {"contract: collect.md", "contract: ../collect.md", "contract"},
		"missing file":  {"contract: collect.md", "contract: gone.md", "gone.md"},
		"session tools": {"stages:", "tools: [read_file]\nstages:", "give each stage its own"},
		"artifact":      {"builds: true", "artifact: a/b.md", "name of a Markdown file"},
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(staged, tc.old) {
				t.Fatalf("the manifest has no %q", tc.old)
			}
			_, err := LoadFile(write(t, strings.Replace(staged, tc.old, tc.new, 1)))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to hold %q", err, tc.want)
			}
		})
	}
}

func TestTheSchemaTakesWhatTheLoaderTakes(t *testing.T) {
	schema, err := contract.Parse(SchemaJSON)
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob("../builtin/*/*.workflow.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("built-in workflows = %v, %v", files, err)
	}
	examples, err := filepath.Glob("../../../docs/extending/examples/*.workflow.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range append(files, examples...) {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var document any
		if err := yaml.Unmarshal(data, &document); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(raw); err != nil {
			t.Errorf("%s: %v", file, err)
		}
	}
}
