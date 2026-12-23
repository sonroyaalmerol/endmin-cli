package spec

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corespec "github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestParseAcceptsYAMLAndAppliesDefaults(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "prompt.md"), []byte("check the release"), 0o644); err != nil {
		t.Fatal(err)
	}
	data := `document:
  dsl: 1.0.0
  namespace: default
  name: release-check
  version: 0.1.0
  title: Release check
  summary: Check release readiness
input:
  env: prod
do:
  - prepare:
      call: endmin:stage
      with:
        role: orchestrator
        prompt: ./prompt.md
        tools: [read_file, grep_search]
        read_only: true
        output_artifact: analysis.md
        export:
          as: analysis
  - decide:
      switch:
        - when: outcome == "done"
          then: finish
        - when: analysis in ["ok", "ready"]
          then: finish
        - when: outcome != "blocked"
          then: end
  - finish:
      wait:
        seconds: 1
`
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected valid YAML: %v", err)
	}
	if err := Validate(m, dir); err != nil {
		t.Fatalf("Validate rejected valid YAML: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(dir, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Do[0].Call.With.Prompt; got != resolved {
		t.Fatalf("prompt path = %q; want resolved path %q", got, resolved)
	}
	if m.Limits.MaxSteps != DefaultMaxSteps || m.Limits.MaxRetries != DefaultMaxRetries {
		t.Fatalf("default limits = {%d, %d}; want {%d, %d}", m.Limits.MaxSteps, m.Limits.MaxRetries, DefaultMaxSteps, DefaultMaxRetries)
	}
	if m.Limits.Timeout != Duration(DefaultStepTimeout) {
		t.Fatalf("default limits timeout = %s; want %s", time.Duration(m.Limits.Timeout), DefaultStepTimeout)
	}
	if m.Do[0].Timeout != Duration(DefaultStepTimeout) {
		t.Fatalf("default step timeout = %s; want %s", time.Duration(m.Do[0].Timeout), DefaultStepTimeout)
	}
	if got := m.Do[0].Call.With.Export.As; got != "analysis" {
		t.Fatalf("export.as = %q; want %q", got, "analysis")
	}
	if m.Input["env"] != "prod" {
		t.Fatalf("input.env = %q; want %q", m.Input["env"], "prod")
	}
}

func TestParseAcceptsJSON(t *testing.T) {
	data := `{
  "document": {"dsl": "1.0.0", "name": "json-flow", "title": "JSON flow"},
  "limits": {"max_steps": 5, "max_retries": 3},
  "do": [
    {"work": {"call": "endmin:stage", "with": {"prompt": "Summarize the change."}}}
  ]
}`
	dir := t.TempDir()
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected valid JSON: %v", err)
	}
	if err := Validate(m, dir); err != nil {
		t.Fatalf("Validate rejected valid JSON: %v", err)
	}
	if m.Do[0].Call.With.Prompt != "Summarize the change." {
		t.Fatalf("inline prompt = %q; want unchanged", m.Do[0].Call.With.Prompt)
	}
	if got := m.Do[0].Call.With.Role; got != corespec.Orchestrator.String() {
		t.Fatalf("default role = %q; want %q", got, corespec.Orchestrator.String())
	}
	if m.Limits.MaxSteps != 5 || m.Limits.MaxRetries != 3 {
		t.Fatalf("limits = {%d, %d}; want {5, 3}", m.Limits.MaxSteps, m.Limits.MaxRetries)
	}
	if m.Limits.Timeout != Duration(DefaultStepTimeout) {
		t.Fatalf("partial limits timeout = %s; want default %s", time.Duration(m.Limits.Timeout), DefaultStepTimeout)
	}
	if m.Do[0].Timeout != Duration(DefaultStepTimeout) {
		t.Fatalf("step timeout = %s; want default %s", time.Duration(m.Do[0].Timeout), DefaultStepTimeout)
	}
}

func TestParseRejectsUnknownAndDuplicateFields(t *testing.T) {
	tests := []struct {
		name     string
		data     string
		want     string
		validate bool
	}{
		{
			name: "unknown top level field",
			data: "document:\n  dsl: 1.0.0\n  name: flow\nbogus: true\ndo:\n  - work:\n      call: endmin:stage\n",
			want: "bogus",
		},
		{
			name: "unknown step field",
			data: "document:\n  dsl: 1.0.0\n  name: flow\ndo:\n  - work:\n      call: endmin:stage\n      bogus: true\n",
			want: "bogus",
		},
		{
			name: "unknown with field",
			data: "document:\n  dsl: 1.0.0\n  name: flow\ndo:\n  - work:\n      call: endmin:stage\n      with:\n        bogus: true\n",
			want: "bogus",
		},
		{
			name: "duplicate step names",
			data: "document:\n  dsl: 1.0.0\n  name: flow\ndo:\n  - work:\n      call: endmin:stage\n  - work:\n      call: endmin:stage\n",
			want: "duplicate step name",
		},
		{
			name: "duplicate keys",
			data: "document:\n  dsl: 1.0.0\n  name: flow\ndo:\n  - work:\n      call: endmin:stage\n      call: endmin:stage\n",
			want: "already defined",
		},
		{
			name: "with without call",
			data: "document:\n  dsl: 1.0.0\n  name: flow\ndo:\n  - work:\n      with:\n        read_only: true\n",
			want: "with requires call",
		},
		{
			name: "multiple documents",
			data: "document:\n  dsl: 1.0.0\n  name: flow\ndo:\n  - work:\n      call: endmin:stage\n---\ndocument:\n  dsl: 1.0.0\n  name: other\ndo:\n  - work:\n      call: endmin:stage\n",
			want: "single document",
		},
		{
			name: "invalid duration",
			data: "document:\n  dsl: 1.0.0\n  name: flow\nlimits:\n  timeout: soon\ndo:\n  - work:\n      call: endmin:stage\n",
			want: "invalid duration",
		},
		{
			name:     "empty step mapping",
			data:     "document:\n  dsl: 1.0.0\n  name: flow\ndo:\n  - broken: {}\n",
			want:     "exactly one",
			validate: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			m, err := Parse([]byte(tt.data), dir)
			if err == nil && tt.validate {
				err = Validate(m, dir)
			}
			if err == nil {
				t.Fatalf("Parse/Validate accepted %s; want error containing %q", tt.name, tt.want)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error for %s = %q; want substring %q", tt.name, err.Error(), tt.want)
			}
		})
	}
}

func TestLoadFileResolvesPromptRelativeToManifest(t *testing.T) {
	dir := t.TempDir()
	prompts := filepath.Join(dir, "prompts")
	if err := os.MkdirAll(prompts, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prompts, "plan.md"), []byte("plan it"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := "document:\n  dsl: 1.0.0\n  name: rel-flow\ndo:\n  - work:\n      call: endmin:stage\n      with:\n        prompt: ./prompts/plan.md\n"
	path := filepath.Join(dir, "rel-flow.workflow.yaml")
	if err := os.WriteFile(path, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile rejected manifest with relative prompt: %v", err)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(prompts, "plan.md"))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Do[0].Call.With.Prompt; got != want {
		t.Fatalf("resolved prompt = %q; want %q", got, want)
	}
}

func TestLoadFileRejectsInvalidManifests(t *testing.T) {
	baseDoc := "document:\n  dsl: 1.0.0\n  name: release-check\n"
	tests := []struct {
		name     string
		files    map[string]string
		manifest string
		want     string
	}{
		{
			name:     "wrong dsl version",
			manifest: "document:\n  dsl: 2.0.0\n  name: release-check\ndo:\n  - work:\n      call: endmin:stage\n",
			want:     "document.dsl",
		},
		{
			name:     "empty document name",
			manifest: "document:\n  dsl: 1.0.0\n  name: \"  \"\ndo:\n  - work:\n      call: endmin:stage\n",
			want:     "document.name",
		},
		{
			name:     "empty do",
			manifest: baseDoc + "do: []\n",
			want:     "at least one step",
		},
		{
			name:     "step with no primitive",
			manifest: baseDoc + "do:\n  - work:\n      then: end\n",
			want:     "exactly one",
		},
		{
			name:     "step with two primitives",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      wait:\n        seconds: 1\n",
			want:     "exactly one",
		},
		{
			name:     "call with empty switch",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      switch: []\n",
			want:     "exactly one",
		},
		{
			name:     "call with null try",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      try: null\n",
			want:     "exactly one",
		},
		{
			name:     "call with null wait",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      wait: null\n",
			want:     "exactly one",
		},
		{
			name:     "call null",
			manifest: baseDoc + "do:\n  - work:\n      call: null\n",
			want:     "call must be",
		},
		{
			name:     "switch with no branches",
			manifest: baseDoc + "do:\n  - decide:\n      switch: []\n",
			want:     "switch needs",
		},
		{
			name:     "try null",
			manifest: baseDoc + "do:\n  - attempt:\n      try: null\n",
			want:     "try needs",
		},
		{
			name:     "wait null",
			manifest: baseDoc + "do:\n  - pause:\n      wait: null\n",
			want:     "wait needs",
		},
		{
			name:     "unknown call target",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:other\n",
			want:     "call must be",
		},
		{
			name:     "switch then missing step",
			manifest: baseDoc + "do:\n  - decide:\n      switch:\n        - when: outcome == \"done\"\n          then: missing\n",
			want:     "then target",
		},
		{
			name:     "step then missing step",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      then: missing\n",
			want:     "then target",
		},
		{
			name:     "try with empty do",
			manifest: baseDoc + "do:\n  - attempt:\n      try:\n        do: []\n",
			want:     "try needs",
		},
		{
			name:     "catch with empty do",
			manifest: baseDoc + "do:\n  - attempt:\n      try:\n        do:\n          - work:\n              call: endmin:stage\n        catch:\n          - on: error\n            do: []\n",
			want:     "catch 0 needs",
		},
		{
			name:     "unknown tool",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      with:\n        tools: [shell_exec]\n",
			want:     "unknown tool",
		},
		{
			name:     "empty tool",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      with:\n        tools: [\"\"]\n",
			want:     "must not be empty",
		},
		{
			name:     "wildcard tool",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      with:\n        tools: [\"*\"]\n",
			want:     "wildcards",
		},
		{
			name:     "read_only with bash",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      with:\n        read_only: true\n        tools: [read_file, bash]\n",
			want:     "read_only",
		},
		{
			name:     "read_only with write",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      with:\n        read_only: true\n        tools: [write]\n",
			want:     "read_only",
		},
		{
			name:     "prompt escapes directory",
			files:    map[string]string{"../outside.md": "outside"},
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      with:\n        prompt: ../outside.md\n",
			want:     "outside the workflow directory",
		},
		{
			name:     "missing prompt file",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      with:\n        prompt: ./missing.md\n",
			want:     "prompt",
		},
		{
			name:     "max_steps zero",
			manifest: baseDoc + "limits:\n  max_steps: 0\ndo:\n  - work:\n      call: endmin:stage\n",
			want:     "max_steps",
		},
		{
			name:     "max_steps too high",
			manifest: baseDoc + "limits:\n  max_steps: 201\ndo:\n  - work:\n      call: endmin:stage\n",
			want:     "max_steps",
		},
		{
			name:     "max_retries zero",
			manifest: baseDoc + "limits:\n  max_retries: 0\ndo:\n  - work:\n      call: endmin:stage\n",
			want:     "max_retries",
		},
		{
			name:     "max_retries too high",
			manifest: baseDoc + "limits:\n  max_retries: 11\ndo:\n  - work:\n      call: endmin:stage\n",
			want:     "max_retries",
		},
		{
			name:     "limits timeout zero",
			manifest: baseDoc + "limits:\n  timeout: 0s\ndo:\n  - work:\n      call: endmin:stage\n",
			want:     "limits.timeout",
		},
		{
			name:     "limits timeout negative",
			manifest: baseDoc + "limits:\n  timeout: -1m\ndo:\n  - work:\n      call: endmin:stage\n",
			want:     "limits.timeout",
		},
		{
			name:     "step timeout zero",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      timeout: 0s\n",
			want:     "timeout",
		},
		{
			name:     "step timeout negative",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      timeout: -5s\n",
			want:     "timeout",
		},
		{
			name:     "step timeout excessive",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      timeout: 25h\n",
			want:     "timeout",
		},
		{
			name:     "workflow timeout excessive",
			manifest: "document:\n  dsl: 1.0.0\n  name: release-check\ntimeout: 25h\ndo:\n  - work:\n      call: endmin:stage\n",
			want:     "timeout",
		},
		{
			name:     "workflow timeout zero",
			manifest: "document:\n  dsl: 1.0.0\n  name: release-check\ntimeout: 0s\ndo:\n  - work:\n      call: endmin:stage\n",
			want:     "timeout",
		},
		{
			name:     "wait negative seconds",
			manifest: baseDoc + "do:\n  - pause:\n      wait:\n        seconds: -1\n",
			want:     "wait seconds",
		},
		{
			name:     "wait negative duration",
			manifest: baseDoc + "do:\n  - pause:\n      wait:\n        duration: -5s\n",
			want:     "wait duration",
		},
		{
			name:     "wait seconds over maximum",
			manifest: baseDoc + "do:\n  - pause:\n      wait:\n        seconds: 86401\n",
			want:     "wait seconds exceed",
		},
		{
			name:     "wait seconds overflow",
			manifest: baseDoc + "do:\n  - pause:\n      wait:\n        seconds: 9223372037\n",
			want:     "wait seconds exceed",
		},
		{
			name:     "wait without target",
			manifest: baseDoc + "do:\n  - pause:\n      wait: {}\n",
			want:     "wait needs",
		},
		{
			name:     "when undeclared key",
			manifest: baseDoc + "do:\n  - decide:\n      switch:\n        - when: missing == \"done\"\n          then: end\n",
			want:     "undeclared key",
		},
		{
			name:     "when shell characters",
			manifest: baseDoc + "do:\n  - decide:\n      switch:\n        - when: outcome == \"done\"; rm -rf /\n          then: end\n",
			want:     "disallowed characters",
		},
		{
			name:     "when function call",
			manifest: baseDoc + "do:\n  - decide:\n      switch:\n        - when: outcome == lower(\"done\")\n          then: end\n",
			want:     "undeclared key",
		},
		{
			name:     "when unsupported operator",
			manifest: baseDoc + "do:\n  - decide:\n      switch:\n        - when: outcome matches \"done\"\n          then: end\n",
			want:     "Syntax error",
		},
		{
			name:     "reserved name home",
			manifest: "document:\n  dsl: 1.0.0\n  name: home\ndo:\n  - work:\n      call: endmin:stage\n",
			want:     "reserved",
		},
		{
			name:     "reserved name coding mixed case",
			manifest: "document:\n  dsl: 1.0.0\n  name: \" Coding \"\ndo:\n  - work:\n      call: endmin:stage\n",
			want:     "reserved",
		},
		{
			name:     "reserved name ops",
			manifest: "document:\n  dsl: 1.0.0\n  name: ops\ndo:\n  - work:\n      call: endmin:stage\n",
			want:     "reserved",
		},
		{
			name:     "unknown role",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      with:\n        role: wizard\n",
			want:     "unknown role",
		},
		{
			name:     "output artifact escapes",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      with:\n        output_artifact: ../escape.md\n",
			want:     "output_artifact",
		},
		{
			name:     "output artifact shadows outcome",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      with:\n        output_artifact: outcome\n",
			want:     "may not be",
		},
		{
			name:     "export as shadows outcome",
			manifest: baseDoc + "do:\n  - work:\n      call: endmin:stage\n      with:\n        export:\n          as: outcome\n",
			want:     "may not be",
		},
		{
			name:     "try sub-step then top-level step",
			manifest: baseDoc + "do:\n  - top:\n      call: endmin:stage\n  - attempt:\n      try:\n        do:\n          - work:\n              call: endmin:stage\n              then: top\n",
			want:     "then target",
		},
		{
			name:     "step named end",
			manifest: baseDoc + "do:\n  - end:\n      call: endmin:stage\n",
			want:     "reserved",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			root := dir
			if len(tt.files) > 0 {
				root = filepath.Join(dir, "workflow")
				if err := os.MkdirAll(root, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for name, content := range tt.files {
				if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(root, "workflow.yaml")
			if err := os.WriteFile(path, []byte(tt.manifest), 0o644); err != nil {
				t.Fatal(err)
			}
			m, err := LoadFile(path)
			if err == nil {
				t.Fatalf("LoadFile accepted %s; want error containing %q", tt.name, tt.want)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("LoadFile error for %s = %q; want substring %q", tt.name, err.Error(), tt.want)
			}
			if m != nil {
				t.Fatalf("LoadFile returned a manifest for %s; want nil", tt.name)
			}
		})
	}
}

func TestLoadFileRejectsPromptSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	workflowDir := filepath.Join(root, "workflow")
	if err := os.MkdirAll(workflowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside.md")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(workflowDir, "link.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	manifest := "document:\n  dsl: 1.0.0\n  name: release-check\ndo:\n  - work:\n      call: endmin:stage\n      with:\n        prompt: ./link.md\n"
	path := filepath.Join(workflowDir, "workflow.yaml")
	if err := os.WriteFile(path, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFile(path); err == nil || !strings.Contains(err.Error(), "outside the workflow directory") {
		t.Fatalf("LoadFile symlink prompt error = %v; want outside the workflow directory", err)
	}
}

func TestLoadFileAcceptsRelativeManifestPath(t *testing.T) {
	root := t.TempDir()
	flows := filepath.Join(root, "flows")
	if err := os.MkdirAll(flows, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(flows, "prompt.md"), []byte("check it"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := "document:\n  dsl: 1.0.0\n  name: relative-flow\ndo:\n  - work:\n      call: endmin:stage\n      with:\n        prompt: ./prompt.md\n"
	if err := os.WriteFile(filepath.Join(flows, "relative.workflow.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	m, err := LoadFile(filepath.Join("flows", "relative.workflow.yaml"))
	if err != nil {
		t.Fatalf("LoadFile rejected manifest at a relative path: %v", err)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(flows, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Do[0].Call.With.Prompt; got != want {
		t.Fatalf("resolved prompt = %q; want %q", got, want)
	}
}

func TestLoadFileAcceptsLimitBoundaries(t *testing.T) {
	dir := t.TempDir()
	data := "document:\n  dsl: 1.0.0\n  name: boundary-flow\nlimits:\n  max_steps: 200\n  max_retries: 10\n  timeout: 24h\ndo:\n  - work:\n      call: endmin:stage\n      timeout: 24h\n  - pause:\n      wait:\n        seconds: 86400\n"
	path := filepath.Join(dir, "boundary.workflow.yaml")
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile rejected boundary limits: %v", err)
	}
	if m.Limits.MaxSteps != MaxStepsLimit || m.Limits.MaxRetries != MaxRetriesLimit || time.Duration(m.Limits.Timeout) != MaxTimeout {
		t.Fatalf("boundary limits = {%d, %d, %s}; want {%d, %d, %s}", m.Limits.MaxSteps, m.Limits.MaxRetries, time.Duration(m.Limits.Timeout), MaxStepsLimit, MaxRetriesLimit, MaxTimeout)
	}
}

func TestValidateAcceptsDeclaredOutputArtifactKey(t *testing.T) {
	dir := t.TempDir()
	data := "document:\n  dsl: 1.0.0\n  name: artifact-flow\ndo:\n  - work:\n      call: endmin:stage\n      with:\n        output_artifact: report.md\n  - decide:\n      switch:\n        - when: report.md in [\"ok\"]\n          then: end\n"
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected artifact flow: %v", err)
	}
	if err := Validate(m, dir); err != nil {
		t.Fatalf("Validate rejected declared output_artifact key: %v", err)
	}
}

func TestValidateRejectsNilManifest(t *testing.T) {
	if err := Validate(nil, t.TempDir()); err == nil || !strings.Contains(err.Error(), "nil") {
		t.Fatalf("Validate(nil) error = %v; want nil manifest error", err)
	}
}

func TestEvalWhen(t *testing.T) {
	tests := []struct {
		name    string
		expr    string
		outcome string
		vars    map[string]string
		want    bool
		wantErr string
	}{
		{name: "equal matches", expr: `outcome == "done"`, outcome: "done", want: true},
		{name: "equal differs", expr: `outcome == "done"`, outcome: "blocked", want: false},
		{name: "not equal matches", expr: `outcome != "done"`, outcome: "blocked", want: true},
		{name: "not equal differs", expr: `outcome != "blocked"`, outcome: "blocked", want: false},
		{name: "in matches", expr: `outcome in ["done", "advance"]`, outcome: "advance", want: true},
		{name: "in differs", expr: `outcome in ["done", "advance"]`, outcome: "blocked", want: false},
		{name: "single quotes", expr: `outcome == 'done'`, outcome: "done", want: true},
		{name: "bare value", expr: `outcome == done`, outcome: "done", want: true},
		{name: "declared variable", expr: `analysis == "ok"`, vars: map[string]string{"analysis": "ok"}, want: true},
		{name: "missing variable", expr: `analysis == "ok"`, vars: map[string]string{}, wantErr: "unknown key"},
		{name: "shell rejected", expr: `outcome == "done"; ls`, outcome: "done", wantErr: "disallowed"},
		{name: "function rejected", expr: `outcome == lower("done")`, outcome: "done", wantErr: "unknown key"},
		{name: "operator rejected", expr: `outcome matches "done"`, outcome: "done", wantErr: "Syntax error"},
		{name: "unterminated quote", expr: `outcome == "done`, outcome: "done", wantErr: "Syntax error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := EvalWhen(tt.expr, tt.outcome, tt.vars)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("EvalWhen(%q) error = %v; want substring %q", tt.expr, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("EvalWhen(%q) error = %v; want result %v", tt.expr, err, tt.want)
			}
			if got != tt.want {
				t.Fatalf("EvalWhen(%q) = %v; want %v", tt.expr, got, tt.want)
			}
		})
	}
}

func TestValidateWhen(t *testing.T) {
	declared := map[string]bool{"analysis": true, "report.md": true}
	tests := []struct {
		name    string
		expr    string
		wantErr string
	}{
		{name: "outcome", expr: `outcome == "done"`},
		{name: "declared key", expr: `analysis in ["ok"]`},
		{name: "artifact key", expr: `report.md != ""`},
		{name: "undeclared key", expr: `other == "done"`, wantErr: "undeclared key"},
		{name: "empty expression", expr: "  ", wantErr: "empty"},
		{name: "empty list", expr: `outcome in []`},
		{name: "unterminated list", expr: `outcome in ["done"`, wantErr: "Syntax error"},
		{name: "missing comma", expr: `outcome in ["done" "advance"]`, wantErr: "Syntax error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateWhen(tt.expr, declared)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateWhen(%q) error = %v; want nil", tt.expr, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ValidateWhen(%q) error = %v; want substring %q", tt.expr, err, tt.wantErr)
			}
		})
	}
}

func TestValidateAcceptsCELWhenExpression(t *testing.T) {
	data := `document:
  dsl: 1.0.0
  name: cel-flow
do:
  - prepare:
      call: endmin:stage
      with:
        export:
          as: status
  - decide:
      switch:
        - when: outcome == "done" && status.startsWith("ok") && size(status) > 2
          then: end
`
	dir := t.TempDir()
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected CEL when manifest: %v", err)
	}
	if err := Validate(m, dir); err != nil {
		t.Fatalf("Validate rejected CEL when expression: %v", err)
	}
}

func TestValidateRejectsNonBooleanCELWhenExpression(t *testing.T) {
	data := "document:\n  dsl: 1.0.0\n  name: cel-flow\ndo:\n  - decide:\n      switch:\n        - when: size(outcome)\n          then: end\n"
	dir := t.TempDir()
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected manifest: %v", err)
	}
	err = Validate(m, dir)
	if err == nil {
		t.Fatal("Validate accepted non-boolean when expression; want error")
	}
}

func TestValidateAcceptsInputKeyInWhenExpression(t *testing.T) {
	data := `document:
  dsl: 1.0.0
  name: input-flow
input:
  env: prod
do:
  - decide:
      switch:
        - when: env == "prod"
          then: end
`
	dir := t.TempDir()
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected input when manifest: %v", err)
	}
	if err := Validate(m, dir); err != nil {
		t.Fatalf("Validate rejected input key in when expression: %v", err)
	}
}

func TestValidateRejectsWhenReferencingKeyDeclaredByLaterStep(t *testing.T) {
	data := "document:\n  dsl: 1.0.0\n  name: order-flow\ndo:\n  - decide:\n      switch:\n        - when: status == \"ok\"\n          then: end\n  - prepare:\n      call: endmin:stage\n      with:\n        export:\n          as: status\n"
	dir := t.TempDir()
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected manifest: %v", err)
	}
	err = Validate(m, dir)
	if err == nil {
		t.Fatal("Validate accepted when expression referring to a later step's export; want error")
	}
}

func TestParseApprovalGate(t *testing.T) {
	tests := []struct {
		name     string
		approval string
		enabled  bool
		expr     string
	}{
		{name: "true", approval: "true", enabled: true},
		{name: "false", approval: "false", enabled: false},
		{name: "expression", approval: `'outcome == "done"'`, enabled: true, expr: `outcome == "done"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := "document:\n  dsl: 1.0.0\n  name: approval-flow\ndo:\n  - ship:\n      call: endmin:stage\n      with:\n        approval: " + tt.approval + "\n"
			m, err := Parse([]byte(data), t.TempDir())
			if err != nil {
				t.Fatalf("Parse rejected approval %s: %v", tt.approval, err)
			}
			gate := m.Do[0].Call.With.Approval
			if gate.Enabled != tt.enabled || gate.Expr != tt.expr {
				t.Fatalf("approval gate = %+v; want Enabled=%v Expr=%q", gate, tt.enabled, tt.expr)
			}
		})
	}
}

func TestParseRejectsEmptyApprovalExpression(t *testing.T) {
	data := "document:\n  dsl: 1.0.0\n  name: approval-flow\ndo:\n  - ship:\n      call: endmin:stage\n      with:\n        approval: \"  \"\n"
	_, err := Parse([]byte(data), t.TempDir())
	if err == nil {
		t.Fatal("Parse accepted empty approval expression; want error")
	}
}

func TestParseRejectsMappingApproval(t *testing.T) {
	data := "document:\n  dsl: 1.0.0\n  name: approval-flow\ndo:\n  - ship:\n      call: endmin:stage\n      with:\n        approval:\n          when: outcome == \"done\"\n"
	_, err := Parse([]byte(data), t.TempDir())
	if err == nil {
		t.Fatal("Parse accepted invalid approval gate; want error")
	}
}

func TestParseRejectsNumericApproval(t *testing.T) {
	data := "document:\n  dsl: 1.0.0\n  name: approval-flow\ndo:\n  - ship:\n      call: endmin:stage\n      with:\n        approval: 1\n"
	_, err := Parse([]byte(data), t.TempDir())
	if err == nil {
		t.Fatal("Parse accepted numeric approval gate; want error")
	}
}

func TestValidateRejectsApprovalExpressionWithUndeclaredKey(t *testing.T) {
	data := "document:\n  dsl: 1.0.0\n  name: approval-flow\ndo:\n  - ship:\n      call: endmin:stage\n      with:\n        approval: 'missing == \"ok\"'\n"
	dir := t.TempDir()
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected manifest: %v", err)
	}
	err = Validate(m, dir)
	if err == nil {
		t.Fatal("Validate accepted approval expression with an undeclared key; want error")
	}
}

func TestValidateAcceptsApprovalExpressionWithExportedKey(t *testing.T) {
	data := `document:
  dsl: 1.0.0
  name: approval-flow
do:
  - prepare:
      call: endmin:stage
      with:
        export:
          as: status
  - ship:
      call: endmin:stage
      with:
        approval: 'status == "ok"'
`
	dir := t.TempDir()
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected manifest: %v", err)
	}
	if err := Validate(m, dir); err != nil {
		t.Fatalf("Validate rejected approval expression with exported key: %v", err)
	}
}

func TestValidateAcceptsToolRule(t *testing.T) {
	data := `document:
  dsl: 1.0.0
  name: rule-flow
do:
  - work:
      call: endmin:stage
      with:
        tools: [write]
        tool_rules:
          - tool: write
            when: outcome == "done"
`
	dir := t.TempDir()
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected tool rule manifest: %v", err)
	}
	if err := Validate(m, dir); err != nil {
		t.Fatalf("Validate rejected tool rule: %v", err)
	}
}

func TestValidateRejectsToolRuleForUnlistedTool(t *testing.T) {
	data := `document:
  dsl: 1.0.0
  name: rule-flow
do:
  - work:
      call: endmin:stage
      with:
        tools: [read_file]
        tool_rules:
          - tool: write
            when: outcome == "done"
`
	dir := t.TempDir()
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected manifest: %v", err)
	}
	err = Validate(m, dir)
	if err == nil {
		t.Fatal("Validate accepted tool rule for an unlisted tool; want error")
	}
}

func TestValidateRejectsToolRuleWithUndeclaredKey(t *testing.T) {
	data := `document:
  dsl: 1.0.0
  name: rule-flow
do:
  - work:
      call: endmin:stage
      with:
        tools: [write]
        tool_rules:
          - tool: write
            when: missing == "ok"
`
	dir := t.TempDir()
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected manifest: %v", err)
	}
	err = Validate(m, dir)
	if err == nil {
		t.Fatal("Validate accepted tool rule with an undeclared key; want error")
	}
}

func TestValidateRejectsToolRuleWithNonBooleanExpression(t *testing.T) {
	data := `document:
  dsl: 1.0.0
  name: rule-flow
do:
  - work:
      call: endmin:stage
      with:
        tools: [write]
        tool_rules:
          - tool: write
            when: size(outcome)
`
	dir := t.TempDir()
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected manifest: %v", err)
	}
	err = Validate(m, dir)
	if err == nil {
		t.Fatal("Validate accepted non-boolean tool rule expression; want error")
	}
}

func TestValidateAcceptsExternalMCPToolsWithPolicy(t *testing.T) {
	data := `document:
  dsl: 1.0.0
  name: mcp-flow
mcp:
  allow_tools:
    - mcp:github:list_issues
  allow_read_only:
    - mcp:github:list_issues
  bypass_approval:
    - mcp:github:list_issues
do:
  - work:
      call: endmin:stage
      with:
        read_only: true
        tools:
          - mcp:github:list_issues
`
	dir := t.TempDir()
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected manifest with external MCP tools: %v", err)
	}
	if err := Validate(m, dir); err != nil {
		t.Fatalf("Validate rejected external MCP tools with policy: %v", err)
	}
	if !slices.Equal(m.MCP.AllowTools, []string{"mcp:github:list_issues"}) {
		t.Fatalf("mcp.allow_tools = %v; want mcp:github:list_issues", m.MCP.AllowTools)
	}
	if !slices.Equal(m.MCP.AllowReadOnly, []string{"mcp:github:list_issues"}) {
		t.Fatalf("mcp.allow_read_only = %v; want mcp:github:list_issues", m.MCP.AllowReadOnly)
	}
	if !slices.Equal(m.MCP.BypassApproval, []string{"mcp:github:list_issues"}) {
		t.Fatalf("mcp.bypass_approval = %v; want mcp:github:list_issues", m.MCP.BypassApproval)
	}
}

func TestValidateRejectsExternalMCPToolOutsideAllowList(t *testing.T) {
	data := `document:
  dsl: 1.0.0
  name: mcp-flow
mcp:
  allow_tools:
    - mcp:github:list_issues
do:
  - work:
      call: endmin:stage
      with:
        tools:
          - mcp:github:create_issue
`
	dir := t.TempDir()
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected mcp allow_tools manifest: %v", err)
	}
	err = Validate(m, dir)
	if !errors.Is(err, errMCPToolNotAllowed) {
		t.Fatalf("Validate error = %v; want errMCPToolNotAllowed for tool outside mcp.allow_tools", err)
	}
}

func TestValidateRejectsExternalMCPToolInReadOnlyStepWithoutOptIn(t *testing.T) {
	data := `document:
  dsl: 1.0.0
  name: mcp-flow
do:
  - work:
      call: endmin:stage
      with:
        read_only: true
        tools:
          - mcp:github:list_issues
`
	dir := t.TempDir()
	m, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse rejected read_only mcp manifest: %v", err)
	}
	err = Validate(m, dir)
	if !errors.Is(err, errMCPReadOnly) {
		t.Fatalf("Validate error = %v; want errMCPReadOnly for external MCP tool in a read_only step without mcp.allow_read_only", err)
	}
}

func TestValidateRejectsInvalidMCPPolicyEntries(t *testing.T) {
	for _, field := range []string{"allow_tools", "allow_read_only", "bypass_approval"} {
		t.Run(field, func(t *testing.T) {
			data := "document:\n  dsl: 1.0.0\n  name: mcp-flow\nmcp:\n  " + field + ":\n    - mcp:github:*\ndo:\n  - work:\n      call: endmin:stage\n"
			dir := t.TempDir()
			m, err := Parse([]byte(data), dir)
			if err != nil {
				t.Fatalf("Parse rejected mcp policy manifest: %v", err)
			}
			err = Validate(m, dir)
			if !errors.Is(err, errMCPPolicyEntry) {
				t.Fatalf("Validate error = %v; want errMCPPolicyEntry for invalid mcp.%s entry", err, field)
			}
		})
	}
}

func TestSchemaMatchesConstants(t *testing.T) {
	if !json.Valid(SchemaJSON) {
		t.Fatal("embedded workflow.schema.json is not valid JSON")
	}
	var schema struct {
		Schema               string `json:"$schema"`
		AdditionalProperties *bool  `json:"additionalProperties"`
		Defs                 struct {
			Document struct {
				AdditionalProperties *bool `json:"additionalProperties"`
				Properties           struct {
					DSL struct {
						Const string `json:"const"`
					} `json:"dsl"`
				} `json:"properties"`
			} `json:"document"`
			StepBody struct {
				AdditionalProperties *bool `json:"additionalProperties"`
			} `json:"stepBody"`
			CallWith struct {
				AdditionalProperties *bool `json:"additionalProperties"`
				Properties           struct {
					Tools struct {
						Items struct {
							Enum []string `json:"enum"`
						} `json:"items"`
					} `json:"tools"`
				} `json:"properties"`
			} `json:"callWith"`
			Limits struct {
				Properties struct {
					MaxSteps struct {
						Maximum int `json:"maximum"`
					} `json:"max_steps"`
					MaxRetries struct {
						Maximum int `json:"maximum"`
					} `json:"max_retries"`
				} `json:"properties"`
			} `json:"limits"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(SchemaJSON, &schema); err != nil {
		t.Fatalf("unmarshal embedded schema: %v", err)
	}
	if schema.Schema != "https://json-schema.org/draft/2020-12/schema" {
		t.Fatalf("schema dialect = %q; want draft 2020-12", schema.Schema)
	}
	if schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		t.Fatal("top-level schema must set additionalProperties false")
	}
	if schema.Defs.Document.Properties.DSL.Const != DSLVersion {
		t.Fatalf("schema document.dsl const = %q; want %q", schema.Defs.Document.Properties.DSL.Const, DSLVersion)
	}
	for name, value := range map[string]*bool{
		"document": schema.Defs.Document.AdditionalProperties,
		"stepBody": schema.Defs.StepBody.AdditionalProperties,
		"callWith": schema.Defs.CallWith.AdditionalProperties,
	} {
		if value == nil || *value {
			t.Fatalf("schema definition %s must set additionalProperties false", name)
		}
	}
	if schema.Defs.Limits.Properties.MaxSteps.Maximum != MaxStepsLimit {
		t.Fatalf("schema max_steps maximum = %d; want %d", schema.Defs.Limits.Properties.MaxSteps.Maximum, MaxStepsLimit)
	}
	if schema.Defs.Limits.Properties.MaxRetries.Maximum != MaxRetriesLimit {
		t.Fatalf("schema max_retries maximum = %d; want %d", schema.Defs.Limits.Properties.MaxRetries.Maximum, MaxRetriesLimit)
	}
	enum := slices.Clone(schema.Defs.CallWith.Properties.Tools.Items.Enum)
	slices.Sort(enum)
	wantTools := slices.Sorted(maps.Keys(allowedTools))
	if !slices.Equal(enum, wantTools) {
		t.Fatalf("schema tools enum = %v; want %v", enum, wantTools)
	}
	if _, ok := corespec.ParseRole(corespec.Orchestrator.String()); !ok {
		t.Fatal("default orchestrator role is not registered")
	}
}
