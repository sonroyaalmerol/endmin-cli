package registry_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corespec "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/driver"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/registry"
	declspec "github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/call"
)

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func manifest(name, title string) string {
	return fmt.Sprintf(`document:
  dsl: 1.0.0
  name: %s
  title: %s
do:
  - work:
      call: endmin:stage
`, name, title)
}

func loadManifest(t *testing.T, dir, file, data string) *declspec.Manifest {
	t.Helper()
	path := filepath.Join(dir, file)
	writeFile(t, path, data)
	m, err := declspec.LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	return m
}

func TestDiscoverLoadsProjectAndUserManifests(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()
	projectWorkflows := filepath.Join(project, ".endmin", "workflows")
	userWorkflows := filepath.Join(home, ".endmin-cli", "workflows")
	writeFile(t, filepath.Join(projectWorkflows, "alpha.workflow.yaml"), manifest("alpha", "Alpha"))
	writeFile(t, filepath.Join(projectWorkflows, "beta.workflow.json"), `{"document":{"dsl":"1.0.0","name":"beta","title":"Beta"},"do":[{"work":{"call":"endmin:stage"}}]}`)
	writeFile(t, filepath.Join(userWorkflows, "gamma.workflow.yml"), manifest("gamma", "Gamma"))
	types, errs := registry.Discover(registry.DefaultDirs(home, project)...)
	if len(errs) != 0 {
		t.Fatalf("Discover errors = %v; want none", errs)
	}
	got := make([]string, 0, len(types))
	for _, typ := range types {
		got = append(got, typ.Name)
	}
	if strings.Join(got, ",") != "alpha,beta,gamma" {
		t.Fatalf("discovered types = %v; want [alpha beta gamma]", got)
	}
}

func TestDiscoverPrefersProjectManifestOverUserManifest(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()
	writeFile(t, filepath.Join(project, ".endmin", "workflows", "release.workflow.yaml"), manifest("release", "Project Release"))
	writeFile(t, filepath.Join(home, ".endmin-cli", "workflows", "release.workflow.yaml"), manifest("release", "User Release"))
	types, errs := registry.Discover(registry.DefaultDirs(home, project)...)
	if len(errs) != 0 {
		t.Fatalf("Discover errors = %v; want none", errs)
	}
	if len(types) != 1 {
		t.Fatalf("discovered types = %d; want 1", len(types))
	}
	if types[0].Title != "Project Release" {
		t.Fatalf("type title = %q; want project manifest title %q", types[0].Title, "Project Release")
	}
}

func TestDiscoverRejectsBuiltinWorkflowNames(t *testing.T) {
	for _, name := range []string{"home", "coding", "ops"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, name+".workflow.yaml"), manifest(name, name))
			types, errs := registry.Discover(dir)
			if len(types) != 0 {
				t.Fatalf("discovered types = %d; want none for built-in name %q", len(types), name)
			}
			if len(errs) != 1 {
				t.Fatalf("Discover errors = %v; want one error for built-in name %q", errs, name)
			}
			if !strings.Contains(errs[0].Error(), "reserved") {
				t.Fatalf("error = %q; want a reserved built-in name error", errs[0])
			}
		})
	}
}

func TestDiscoverIsolatesMalformedManifests(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "good.workflow.yaml"), manifest("good", "Good"))
	badPath := filepath.Join(dir, "bad.workflow.yaml")
	writeFile(t, badPath, `document:
  dsl: 2.0.0
  name: bad
do:
  - work:
      call: endmin:stage
`)
	types, errs := registry.Discover(dir)
	if len(types) != 1 || types[0].Name != "good" {
		t.Fatalf("discovered types = %v; want only good", types)
	}
	if len(errs) != 1 {
		t.Fatalf("Discover errors = %v; want one error", errs)
	}
	if !strings.Contains(errs[0].Error(), badPath) {
		t.Fatalf("error = %q; want it to name %q", errs[0], badPath)
	}
}

func TestDiscoverRejectsNonCanonicalWorkflowNames(t *testing.T) {
	for _, yamlName := range []string{"Release", `" release "`} {
		t.Run(yamlName, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "release.workflow.yaml"), manifest(yamlName, "Release"))
			types, errs := registry.Discover(dir)
			if len(types) != 0 {
				t.Fatalf("discovered types = %v; want none for non-canonical name %s", types, yamlName)
			}
			if len(errs) != 1 {
				t.Fatalf("Discover errors = %v; want one error for non-canonical name %s", errs, yamlName)
			}
			if !strings.Contains(errs[0].Error(), "lowercase") {
				t.Fatalf("error = %q; want a lowercase name error", errs[0])
			}
		})
	}
}

func TestDiscoverRejectsMixedCaseStepNames(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "mixed.workflow.yaml"), `document:
  dsl: 1.0.0
  name: mixed
do:
  - runTests:
      call: endmin:stage
`)
	types, errs := registry.Discover(dir)
	if len(types) != 0 {
		t.Fatalf("discovered types = %v; want none for a mixed-case step name", types)
	}
	if len(errs) != 1 {
		t.Fatalf("Discover errors = %v; want one error", errs)
	}
	if !strings.Contains(errs[0].Error(), "runTests") || !strings.Contains(errs[0].Error(), "lowercase") {
		t.Fatalf("error = %q; want a lowercase step name error naming runTests", errs[0])
	}
}

func TestDiscoverSkipsMissingDirectories(t *testing.T) {
	types, errs := registry.Discover(filepath.Join(t.TempDir(), "absent"))
	if len(types) != 0 || len(errs) != 0 {
		t.Fatalf("Discover = (%v, %v); want no types and no errors", types, errs)
	}
}

func TestDefaultDirsOrdersProjectBeforeUserAndOmitsEmptyRoots(t *testing.T) {
	got := registry.DefaultDirs("/home/u", "/repo")
	want := []string{
		filepath.Join("/repo", ".endmin", "workflows"),
		filepath.Join("/home/u", ".endmin-cli", "workflows"),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("DefaultDirs = %v; want %v", got, want)
	}
	if empty := registry.DefaultDirs("", ""); len(empty) != 0 {
		t.Fatalf("DefaultDirs with empty roots = %v; want none", empty)
	}
	if onlyProject := registry.DefaultDirs("", "/repo"); !slices.Equal(onlyProject, want[:1]) {
		t.Fatalf("DefaultDirs with project only = %v; want %v", onlyProject, want[:1])
	}
}

func TestToAdapterTypeMapsManifestFields(t *testing.T) {
	m := loadManifest(t, t.TempDir(), "release-check.workflow.yaml", `document:
  dsl: 1.0.0
  name: release-check
  title: Release check
  summary: Check release readiness
do:
  - prepare:
      call: endmin:stage
      with:
        role: orchestrator-ops
  - decide:
      switch:
        - when: outcome == "done"
          then: end
`)
	typ := registry.ToAdapterType(m)
	if typ.Name != "release-check" || typ.Title != "Release check" || typ.Description != "Check release readiness" {
		t.Fatalf("type = %q/%q/%q; want release-check/Release check/Check release readiness", typ.Name, typ.Title, typ.Description)
	}
	entries := make([]string, 0, len(typ.Entries))
	for _, entry := range typ.Entries {
		entries = append(entries, entry.Name)
	}
	if strings.Join(entries, ",") != "prepare,decide" {
		t.Fatalf("entries = %v; want [prepare decide]", entries)
	}
	if typ.Lead != corespec.OpsOrchestrator {
		t.Fatalf("lead = %q; want %q", typ.Lead, corespec.OpsOrchestrator)
	}
	text := typ.Prompt.String()
	if !strings.Contains(text, "Release check") || !strings.Contains(text, "prepare, decide") {
		t.Fatalf("routing prompt = %q; want title and step names", text)
	}
	list := call.List([]adapter.Type{typ})
	if list != "- release-check (Release check): Check release readiness Entries: prepare; decide." {
		t.Fatalf("call list = %q; want entries without an empty when clause", list)
	}
	if desc := typ.Describe(corespec.ModelConfig{}); len(desc.Tools) != 0 {
		t.Fatalf("described tools = %v; want none", desc.Tools)
	}
	drv, err := typ.New(adapter.Deps{AgentDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if drv == nil {
		t.Fatal("New driver = nil; want a driver")
	}
}

func TestToAdapterTypeDefaultsTitleAndLead(t *testing.T) {
	m := loadManifest(t, t.TempDir(), "plain-flow.workflow.yaml", `document:
  dsl: 1.0.0
  name: plain-flow
do:
  - work:
      call: endmin:stage
`)
	typ := registry.ToAdapterType(m)
	if typ.Title != "plain-flow" {
		t.Fatalf("title = %q; want fallback %q", typ.Title, "plain-flow")
	}
	if typ.Lead != corespec.Orchestrator {
		t.Fatalf("lead = %q; want default %q", typ.Lead, corespec.Orchestrator)
	}
}

func TestDiscoverWithOptionsAppliesDriverOptions(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "runner.workflow.yaml"), manifest("runner", "Runner"))
	ran := false
	opts := []driver.Option{driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
		ran = true
		return driver.StepOutput{Report: "ok"}, nil
	})}
	types, errs := registry.DiscoverWithOptions(opts, dir)
	if len(errs) != 0 || len(types) != 1 {
		t.Fatalf("DiscoverWithOptions = (%v, %v); want one type and no errors", types, errs)
	}
	drv, err := types[0].New(adapter.Deps{AgentDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := drv.Start(context.Background(), adapter.Brief{Task: "run"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !ran {
		t.Fatal("step runner was not called; want options applied to discovered workflow")
	}
}

func TestToAdapterTypeCarriesTheManifestDataSchemas(t *testing.T) {
	m := loadManifest(t, t.TempDir(), "typed.workflow.yaml", `document:
  dsl: 1.0.0
  name: typed
input_schema: {type: object, required: [target]}
output_schema: {type: object, required: [failures]}
do:
  - first:
      call: endmin:stage
`)
	typ := registry.ToAdapterType(m)
	if typ.Input.IsZero() || typ.Output.IsZero() {
		t.Fatalf("input zero = %v, output zero = %v; want both schemas on the type", typ.Input.IsZero(), typ.Output.IsZero())
	}
	if err := typ.Input.Validate([]byte(`{"failures":1}`)); err == nil {
		t.Fatal("the input schema accepted an object without target; want the input_schema wired to Input")
	}
	if err := typ.Output.Validate([]byte(`{"target":"x"}`)); err == nil {
		t.Fatal("the output schema accepted an object without failures; want the output_schema wired to Output")
	}
}
