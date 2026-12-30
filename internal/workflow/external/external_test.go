package external

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/jsonrpc"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	corespec "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/contract"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

const (
	helperEnv             = "GO_WANT_EXTERNAL_DRIVER_HELPER"
	helperCrashEnv        = "GO_WANT_EXTERNAL_DRIVER_CRASH"
	helperMalformedEnv    = "GO_WANT_EXTERNAL_DRIVER_MALFORMED"
	helperHangEnv         = "GO_WANT_EXTERNAL_DRIVER_HANG"
	helperCancelPathEnv   = "GO_WANT_EXTERNAL_DRIVER_CANCEL_PATH"
	helperTraceEnv        = "GO_WANT_EXTERNAL_DRIVER_TRACE_PATH"
	helperPidEnv          = "GO_WANT_EXTERNAL_DRIVER_PID_PATH"
	helperNoHooksEnv      = "GO_WANT_EXTERNAL_DRIVER_NO_HOOKS"
	helperRPCErrorEnv     = "GO_WANT_EXTERNAL_DRIVER_RPC_ERROR"
	helperStopReadEnv     = "GO_WANT_EXTERNAL_DRIVER_STOP_READING"
	helperCloseOutEnv     = "GO_WANT_EXTERNAL_DRIVER_CLOSE_STDOUT"
	helperNoDescribeEnv   = "GO_WANT_EXTERNAL_DRIVER_NO_DESCRIBE"
	helperFinishEnv       = "GO_WANT_EXTERNAL_DRIVER_FINISH"
	helperHoldAfterEnv    = "GO_WANT_EXTERNAL_DRIVER_HOLD_AFTER"
	helperHoldReadyEnv    = "GO_WANT_EXTERNAL_DRIVER_HOLD_READY"
	helperHoldReleaseEnv  = "GO_WANT_EXTERNAL_DRIVER_HOLD_RELEASE"
	helperExitAfterEnv    = "GO_WANT_EXTERNAL_DRIVER_EXIT_AFTER"
	helperPadEnv          = "GO_WANT_EXTERNAL_DRIVER_PAD"
	helperOrphanSpawn     = "GO_WANT_EXTERNAL_DRIVER_ORPHAN_SPAWN"
	helperOrphanHoldEnv   = "GO_WANT_EXTERNAL_DRIVER_ORPHAN_HOLD"
	helperProbeEnv        = "GO_WANT_EXTERNAL_DRIVER_PROBE_PATH"
	helperEnvValueEnv     = "GO_WANT_EXTERNAL_DRIVER_PROBE_VALUE"
	helperDriverName      = "helper-driver"
	helperToolName        = "echo"
	helperPromptSnippet   = "Echo snippet for the model."
	helperPromptGuideline = "Echo guideline for the model."
	helperEntryName       = "work"
	helperRunID           = "run-1"
	helperToolArgsJSON    = `{"x":1}`
	helperRPCErrorCode    = -32000
	helperInvalidParams   = -32602
	helperValueReplyEnv   = "GO_WANT_EXTERNAL_DRIVER_REPLY_VALUE"
	helperOutcomeEnv      = "GO_WANT_EXTERNAL_DRIVER_REPLY_OUTCOME"
	helperInputSchema     = `{"type":"object","properties":{"target":{"type":"string"}},"required":["target"]}`
	helperOutputSchema    = `{"type":"object","properties":{"failures":{"type":"integer"}},"required":["failures"]}`
	helperOptionalSchema  = `{"type":"object","properties":{"target":{"type":"string"}}}`
)

var helperEmptyResult = json.RawMessage(`{}`)

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	must.OK(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must.OK(t, os.WriteFile(path, []byte(data), 0o600))
}

func driverManifestJSON(name string) string {
	return fmt.Sprintf(`{"name":%q,"command":"echo"}`, name)
}

func helperManifest(t *testing.T, extra map[string]string, timeout string) *Manifest {
	t.Helper()
	exe, err := os.Executable()
	must.OK(t, err)
	env := map[string]string{helperEnv: "1"}
	for key, value := range extra {
		env[key] = value
	}
	m := &Manifest{
		Name:        helperDriverName,
		Title:       "Helper Driver",
		Description: "Helper driver for tests",
		Command:     exe,
		Args:        []string{"-test.run=^TestHelperProcess$"},
		Env:         env,
		Entries:     []adapter.Entry{{Name: helperEntryName, Description: "Do the work"}},
		Timeout:     timeout,
	}
	if err := Validate(m); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	return m
}

func newHelperDriver(t *testing.T, extra map[string]string, timeout string, deps adapter.Deps) adapter.Driver {
	t.Helper()
	drv, err := ToAdapterType(helperManifest(t, extra, timeout)).New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = drv.Close() })
	return drv
}

func readTrace(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read trace %s: %v", path, err)
	}
	return string(data)
}

func TestLoadFileReadsJSONManifest(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "json-driver.driver.json")
	writeFile(t, path, `{"name":"json-driver","title":"JSON Driver","description":"Runs tasks","command":"echo","args":["hello"],"env":{"A":"B"},"entries":[{"name":"work","description":"Work"}],"timeout":"45s","tools":[{"name":"echo","label":"Echo","description":"Echo tool","parameters":{"type":"object"}}]}`)
	m, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if m.Name != "json-driver" || m.Title != "JSON Driver" || m.Description != "Runs tasks" || m.Command != "echo" {
		t.Fatalf("manifest = %+v; want json-driver fields", m)
	}
	must.Equal(t, strings.Join(m.Args, ","), "hello")
	if len(m.Entries) != 1 || m.Entries[0].Name != helperEntryName {
		t.Fatalf("entries = %+v; want one work entry", m.Entries)
	}
	if len(m.Tools) != 1 || m.Tools[0].Name != helperToolName {
		t.Fatalf("tools = %+v; want one echo tool", m.Tools)
	}
	timeout, err := m.rpcTimeout()
	if err != nil {
		t.Fatalf("rpcTimeout: %v", err)
	}
	if timeout != 45*time.Second {
		t.Fatalf("timeout = %s; want 45s", timeout)
	}
}

func TestLoadFileReadsYAMLManifest(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "yaml-driver.driver.yaml")
	writeFile(t, path, `name: yaml-driver
title: YAML Driver
description: Runs YAML tasks
command: echo
args:
  - hello
timeout: 45s
entries:
  - name: work
    description: Work
tools:
  - name: echo
    label: Echo
    description: Echo tool
    parameters:
      type: object
`)
	m, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if m.Name != "yaml-driver" || m.Title != "YAML Driver" || m.Command != "echo" {
		t.Fatalf("manifest = %+v; want yaml-driver fields", m)
	}
	if len(m.Tools) != 1 || m.Tools[0].Name != helperToolName || !json.Valid(m.Tools[0].Parameters) {
		t.Fatalf("tools = %+v; want one echo tool with valid JSON parameters", m.Tools)
	}
	if len(m.Entries) != 1 || m.Entries[0].Name != helperEntryName {
		t.Fatalf("entries = %+v; want one work entry", m.Entries)
	}
}

func TestLoadFileRejectsMalformedJSON(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "bad.driver.json")
	writeFile(t, path, `{"name":`)
	if _, err := LoadFile(path); err == nil {
		t.Fatal("LoadFile accepted malformed JSON; want an error")
	}
}

func TestLoadFileRejectsMissingCommand(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "no-command.driver.yaml")
	writeFile(t, path, "name: no-command\n")
	_, err := LoadFile(path)
	if !errors.Is(err, errCommandMissing) {
		t.Fatalf("LoadFile error = %v; want errCommandMissing", err)
	}
}

func TestLoadFileRejectsNonCanonicalName(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "upper.driver.yaml")
	writeFile(t, path, "name: Upper\ncommand: echo\n")
	_, err := LoadFile(path)
	if !errors.Is(err, errNameNotCanonical) {
		t.Fatalf("LoadFile error = %v; want errNameNotCanonical", err)
	}
}

func TestLoadFileRejectsReservedBuiltinName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"home", "coding", "ops"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "reserved.driver.yaml")
			writeFile(t, path, "name: "+name+"\ncommand: echo\n")
			_, err := LoadFile(path)
			if !errors.Is(err, errNameReserved) {
				t.Fatalf("LoadFile error = %v; want errNameReserved for %s", err, name)
			}
		})
	}
}

func TestLoadFileRejectsTimeoutAboveMaximum(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "slow.driver.yaml")
	writeFile(t, path, "name: slow-driver\ncommand: echo\ntimeout: 6m\n")
	_, err := LoadFile(path)
	if !errors.Is(err, errTimeoutTooLong) {
		t.Fatalf("LoadFile error = %v; want errTimeoutTooLong", err)
	}
}

func TestLoadFileRejectsNonPositiveTimeout(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "zero.driver.yaml")
	writeFile(t, path, "name: zero-driver\ncommand: echo\ntimeout: 0s\n")
	_, err := LoadFile(path)
	if !errors.Is(err, errTimeoutNotPositive) {
		t.Fatalf("LoadFile error = %v; want errTimeoutNotPositive", err)
	}
}

func TestLoadFileAcceptsMaximumTimeout(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "max.driver.yaml")
	writeFile(t, path, "name: max-driver\ncommand: echo\ntimeout: 5m\n")
	m, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile: %v; want 5m accepted", err)
	}
	timeout, err := m.rpcTimeout()
	if err != nil {
		t.Fatalf("rpcTimeout: %v", err)
	}
	if timeout != maxTimeout || maxTimeout != 5*time.Minute {
		t.Fatalf("timeout = %s; want 5m maximum", timeout)
	}
}

func TestManifestTimeoutDefaultsToThirtySeconds(t *testing.T) {
	t.Parallel()
	m := &Manifest{Name: "default-driver", Command: "echo"}
	if err := Validate(m); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	timeout, err := m.rpcTimeout()
	if err != nil {
		t.Fatalf("rpcTimeout: %v", err)
	}
	if timeout != defaultTimeout || defaultTimeout != 30*time.Second {
		t.Fatalf("timeout = %s; want 30s default", timeout)
	}
}

func TestToAdapterTypeMapsManifestFields(t *testing.T) {
	t.Parallel()
	m := &Manifest{
		Name:        "typed-driver",
		Title:       "Typed Driver",
		Description: "Does typed work",
		Command:     "echo",
		Entries:     []adapter.Entry{{Name: helperEntryName, Description: "Work"}},
		Tools:       []toolWire{{Name: helperToolName, Label: "Echo", Description: "Echo", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}
	typ := ToAdapterType(m)
	if typ.Name != "typed-driver" || typ.Title != "Typed Driver" || typ.Description != "Does typed work" {
		t.Fatalf("type = %+v; want typed-driver fields", typ)
	}
	if len(typ.Entries) != 1 || typ.Entries[0].Name != helperEntryName {
		t.Fatalf("entries = %+v; want one work entry", typ.Entries)
	}
	if len(typ.Tools) != 1 || typ.Tools[0] != helperToolName {
		t.Fatalf("tools = %v; want [echo]", typ.Tools)
	}
	desc := typ.Describe(corespec.ModelConfig{})
	if len(desc.Tools) != 1 || desc.Tools[0].Name != helperToolName {
		t.Fatalf("described tools = %+v; want one echo tool", desc.Tools)
	}
	if text := typ.Prompt.String(); !strings.Contains(text, "Typed Driver") || !strings.Contains(text, helperEntryName) {
		t.Fatalf("routing prompt = %q; want title and entry", text)
	}
}

func TestToAdapterTypeDefaultsTitleToName(t *testing.T) {
	t.Parallel()
	typ := ToAdapterType(&Manifest{Name: "plain-driver", Command: "echo"})
	if typ.Title != "plain-driver" {
		t.Fatalf("title = %q; want fallback plain-driver", typ.Title)
	}
}

func schemaManifest(t *testing.T, input, output string, env map[string]string) *Manifest {
	t.Helper()
	m := helperManifest(t, env, "")
	if input != "" {
		must.OK(t, m.InputSchema.UnmarshalJSON([]byte(input)))
	}
	if output != "" {
		must.OK(t, m.OutputSchema.UnmarshalJSON([]byte(output)))
	}
	return m
}

func schemaDriver(t *testing.T, input, output string, env map[string]string) (adapter.Driver, *[]adapter.Finished) {
	t.Helper()
	finished := new([]adapter.Finished)
	drv, err := ToAdapterType(schemaManifest(t, input, output, env)).New(adapter.Deps{Finish: func(f adapter.Finished) { *finished = append(*finished, f) }})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		if err := drv.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return drv, finished
}

func TestLoadFileReadsSchemas(t *testing.T) {
	t.Parallel()
	manifests := map[string]string{
		"s.driver.json": `{"name":"s","command":"echo","input_schema":` + helperInputSchema + `,"output_schema":` + helperOutputSchema + "}",
		"s.driver.yaml": "name: s\ncommand: echo\ninput_schema: " + helperInputSchema + "\noutput_schema: " + helperOutputSchema + "\n",
	}
	for file, text := range manifests {
		t.Run(file, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), file)
			writeFile(t, path, text)
			m, err := LoadFile(path)
			if err != nil {
				t.Fatalf("LoadFile: %v; want both schemas accepted", err)
			}
			if err := m.InputSchema.Validate([]byte(`{"target":"x"}`)); err != nil {
				t.Fatalf("input schema: %v; want the declared input_schema", err)
			}
			if err := m.OutputSchema.Validate([]byte(`{"failures":1}`)); err != nil {
				t.Fatalf("output schema: %v; want the declared output_schema", err)
			}
		})
	}
}

func TestLoadFileRejectsSchemaThatDoesNotCompile(t *testing.T) {
	t.Parallel()
	manifests := map[string]string{
		"input.driver.json":  `{"name":"s","command":"echo","input_schema":{"type":"nothing"}}`,
		"output.driver.json": `{"name":"s","command":"echo","output_schema":{"type":"nothing"}}`,
		"input.driver.yaml":  "name: s\ncommand: echo\ninput_schema: {type: nothing}\n",
		"output.driver.yaml": "name: s\ncommand: echo\noutput_schema: {type: nothing}\n",
	}
	for file, text := range manifests {
		t.Run(file, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), file)
			writeFile(t, path, text)
			if _, err := LoadFile(path); !errors.Is(err, contract.ErrSchema) {
				t.Fatalf("LoadFile error = %v; want contract.ErrSchema", err)
			}
		})
	}
}

func TestToAdapterTypeCarriesManifestSchemas(t *testing.T) {
	t.Parallel()
	typ := ToAdapterType(schemaManifest(t, helperInputSchema, helperOutputSchema, nil))
	if got := string(typ.Input.Raw()); got != helperInputSchema {
		t.Fatalf("Input = %s; want the input_schema", got)
	}
	if got := string(typ.Output.Raw()); got != helperOutputSchema {
		t.Fatalf("Output = %s; want the output_schema", got)
	}
}

func TestDriverStartForwardsArgsThatMatchInputSchema(t *testing.T) {
	t.Parallel()
	drv, finished := schemaDriver(t, helperInputSchema, "", nil)
	if err := drv.Start(t.Context(), adapter.Brief{Args: json.RawMessage(`{"target":"web1"}`)}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(*finished) != 1 || string((*finished)[0].Value) != `{"target":"web1"}` {
		t.Fatalf("finished = %+v; want the child to echo the args it got", *finished)
	}
}

func TestDriverStartAcceptsAbsentArgsWhenNoFieldIsRequired(t *testing.T) {
	t.Parallel()
	drv, finished := schemaDriver(t, helperOptionalSchema, "", nil)
	if err := drv.Start(t.Context(), adapter.Brief{}); err != nil {
		t.Fatalf("Start: %v; want absent args checked as an empty object", err)
	}
	must.Equal(t, len(*finished), 1)
}

func TestDriverStartRefusesArgsThatMissARequiredField(t *testing.T) {
	t.Parallel()
	drv, finished := schemaDriver(t, helperInputSchema, "", nil)
	err := drv.Start(t.Context(), adapter.Brief{})
	if !errors.Is(err, contract.ErrValue) || len(*finished) != 0 {
		t.Fatalf("error = %v, finished = %+v; want contract.ErrValue before the child is called", err, *finished)
	}
}

func TestDriverForwardsDoneValueThatMatchesOutputSchema(t *testing.T) {
	t.Parallel()
	drv, finished := schemaDriver(t, "", helperOutputSchema, map[string]string{helperValueReplyEnv: `{"failures":2}`})
	if err := drv.Start(t.Context(), adapter.Brief{}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(*finished) != 1 || (*finished)[0].Outcome != adapter.OutcomeDone || string((*finished)[0].Value) != `{"failures":2}` {
		t.Fatalf("finished = %+v; want done with the value", *finished)
	}
}

func TestDriverBlocksDoneValueThatMissesOutputSchema(t *testing.T) {
	t.Parallel()
	drv, finished := schemaDriver(t, "", helperOutputSchema, map[string]string{helperValueReplyEnv: `{"failures":"two"}`})
	if err := drv.Start(t.Context(), adapter.Brief{Task: "count"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(*finished) != 1 || (*finished)[0].Outcome != adapter.OutcomeBlocked || (*finished)[0].Value != nil {
		t.Fatalf("finished = %+v; want blocked without a value", *finished)
	}
	if report := (*finished)[0].Report; !strings.HasPrefix(report, "started:count") || !strings.Contains(report, "/failures") {
		t.Fatalf("report = %q; want the child's report and the failing path", report)
	}
}

func TestDriverAcceptsDoneWithoutValueWhenNoFieldIsRequired(t *testing.T) {
	t.Parallel()
	drv, finished := schemaDriver(t, "", helperOptionalSchema, nil)
	if err := drv.Start(t.Context(), adapter.Brief{}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(*finished) != 1 || (*finished)[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want an absent value checked as an empty object", *finished)
	}
}

func TestDriverLeavesBlockedOutcomeUnchecked(t *testing.T) {
	t.Parallel()
	drv, finished := schemaDriver(t, "", helperOutputSchema, map[string]string{helperOutcomeEnv: string(adapter.OutcomeBlocked)})
	if err := drv.Start(t.Context(), adapter.Brief{Task: "count"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(*finished) != 1 || (*finished)[0].Report != "started:count" {
		t.Fatalf("finished = %+v; want the child's report with no schema error", *finished)
	}
}

func TestDriverResumeForwardsResultValue(t *testing.T) {
	t.Parallel()
	drv, finished := schemaDriver(t, "", "", nil)
	err := drv.Resume(t.Context(), adapter.Return{Result: &adapter.Finished{Value: json.RawMessage(`{"failures":3}`)}})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if len(*finished) != 1 || string((*finished)[0].Value) != `{"failures":3}` {
		t.Fatalf("finished = %+v; want the result value the child got", *finished)
	}
}

func TestDefaultDirsOrdersProjectBeforeUserAndOmitsEmptyRoots(t *testing.T) {
	t.Parallel()
	got := DefaultDirs("/home/u", "/repo")
	want := []string{
		filepath.Join("/repo", projectConfigDir, driversDir),
		filepath.Join("/home/u", userConfigDir, driversDir),
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("DefaultDirs = %v; want %v", got, want)
	}
	if empty := DefaultDirs("", ""); len(empty) != 0 {
		t.Fatalf("DefaultDirs with empty roots = %v; want none", empty)
	}
}

func TestDiscoverDeniesProjectDriversByDefault(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	project := t.TempDir()
	writeFile(t, filepath.Join(home, userConfigDir, driversDir, "user.driver.json"), driverManifestJSON("user-driver"))
	writeFile(t, filepath.Join(project, projectConfigDir, driversDir, "project.driver.json"), driverManifestJSON("project-driver"))
	types, errs := Discover(false, DefaultDirs(home, project)...)
	if len(errs) != 0 {
		t.Fatalf("Discover errors = %v; want none", errs)
	}
	if len(types) != 1 || types[0].Name != "user-driver" {
		t.Fatalf("discovered types = %v; want only user-driver", types)
	}
}

func TestDiscoverAllowsProjectDriversWhenOptedIn(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	project := t.TempDir()
	writeFile(t, filepath.Join(home, userConfigDir, driversDir, "user.driver.json"), driverManifestJSON("user-driver"))
	writeFile(t, filepath.Join(project, projectConfigDir, driversDir, "project.driver.json"), driverManifestJSON("project-driver"))
	types, errs := Discover(true, DefaultDirs(home, project)...)
	if len(errs) != 0 {
		t.Fatalf("Discover errors = %v; want none", errs)
	}
	names := make([]string, 0, len(types))
	for _, typ := range types {
		names = append(names, typ.Name)
	}
	if got := strings.Join(names, ","); got != "project-driver,user-driver" {
		t.Fatalf("discovered types = %v; want project-driver,user-driver", names)
	}
}

func TestDiscoverProjectDriverWinsOverUserDriverWithSameName(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	project := t.TempDir()
	writeFile(t, filepath.Join(home, userConfigDir, driversDir, "shared.driver.json"), `{"name":"shared-driver","title":"User Driver","command":"user-command"}`)
	writeFile(t, filepath.Join(project, projectConfigDir, driversDir, "shared.driver.json"), `{"name":"shared-driver","title":"Project Driver","command":"project-command"}`)
	types, errs := Discover(true, DefaultDirs(home, project)...)
	if len(errs) != 0 {
		t.Fatalf("Discover errors = %v; want none", errs)
	}
	if len(types) != 1 || types[0].Name != "shared-driver" || types[0].Title != "Project Driver" {
		t.Fatalf("discovered types = %+v; want only the project driver titled Project Driver", types)
	}
}

func TestDiscoverRequiresAllowProjectEnv(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()
	writeFile(t, filepath.Join(project, projectConfigDir, driversDir, "project.driver.json"), driverManifestJSON("project-driver"))
	t.Setenv(allowProjectEnv, "")
	types, errs := Discover(AllowProject(), DefaultDirs(home, project)...)
	if len(errs) != 0 {
		t.Fatalf("Discover errors = %v; want none", errs)
	}
	if len(types) != 0 {
		t.Fatalf("discovered types = %v; want none without %s", types, allowProjectEnv)
	}
	t.Setenv(allowProjectEnv, "1")
	types, errs = Discover(AllowProject(), DefaultDirs(home, project)...)
	if len(errs) != 0 {
		t.Fatalf("Discover errors = %v; want none", errs)
	}
	if len(types) != 1 || types[0].Name != "project-driver" {
		t.Fatalf("discovered types = %v; want project-driver with %s=1", types, allowProjectEnv)
	}
}

func TestDiscoverSkipsMissingDirectories(t *testing.T) {
	t.Parallel()
	types, errs := Discover(true, filepath.Join(t.TempDir(), "absent"))
	if len(types) != 0 || len(errs) != 0 {
		t.Fatalf("Discover = (%v, %v); want no types and no errors", types, errs)
	}
}

func TestDiscoverIsolatesInvalidManifest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "good.driver.json"), driverManifestJSON("good-driver"))
	badPath := filepath.Join(dir, "bad.driver.json")
	writeFile(t, badPath, `{"name":`)
	types, errs := Discover(true, dir)
	if len(types) != 1 || types[0].Name != "good-driver" {
		t.Fatalf("discovered types = %v; want only good-driver", types)
	}
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), badPath) {
		t.Fatalf("Discover errors = %v; want one error naming %s", errs, badPath)
	}
}

func TestDriverDescribeReturnsChildDescription(t *testing.T) {
	t.Parallel()
	drv := newHelperDriver(t, nil, "", adapter.Deps{})
	desc := drv.Describe()
	if len(desc.Tools) != 1 || desc.Tools[0].Name != helperToolName || desc.Tools[0].Label != "Echo" {
		t.Fatalf("described tools = %+v; want one echo tool", desc.Tools)
	}
	if len(desc.Commands) != 1 || desc.Commands[0].Name != "ping" {
		t.Fatalf("described commands = %+v; want one ping command", desc.Commands)
	}
}

func TestDriverDescribeMapsToolPromptToItsSpec(t *testing.T) {
	t.Parallel()
	drv := newHelperDriver(t, nil, "", adapter.Deps{})
	desc := drv.Describe()
	if len(desc.Tools) != 1 {
		t.Fatalf("described tools = %+v; want one echo tool", desc.Tools)
	}
	want := helperPromptSnippet + "\n" + helperPromptGuideline
	if got := desc.Tools[0].Prompt.String(); got != want {
		t.Fatalf("described tool prompt = %q; want %q from promptSnippet and promptGuidelines", got, want)
	}
}

func TestToAdapterTypeMapsToolPromptToItsSpec(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "prompted-driver.driver.json")
	writeFile(t, path, fmt.Sprintf(`{"name":"prompted-driver","command":"echo","entries":[{"name":%q,"description":"Work"}],"tools":[{"name":%q,"promptSnippet":%q,"promptGuidelines":[%q]}]}`, helperEntryName, helperToolName, helperPromptSnippet, helperPromptGuideline))
	m, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	typ := ToAdapterType(m)
	desc := typ.Describe(corespec.ModelConfig{})
	if len(desc.Tools) != 1 {
		t.Fatalf("described tools = %+v; want one echo tool", desc.Tools)
	}
	want := helperPromptSnippet + "\n" + helperPromptGuideline
	if got := desc.Tools[0].Prompt.String(); got != want {
		t.Fatalf("manifest tool prompt = %q; want %q from promptSnippet and promptGuidelines", got, want)
	}
}

func TestManifestToolTextIsPassedOnUnrendered(t *testing.T) {
	t.Parallel()
	const written = `Keep {{tool "no_such_tool"}} as written.`
	path := filepath.Join(t.TempDir(), "verbatim-driver.driver.json")
	writeFile(t, path, fmt.Sprintf(`{"name":"verbatim-driver","command":"echo","entries":[{"name":%q,"description":"Work"}],"tools":[{"name":%q,"description":%q,"promptSnippet":%q}]}`, helperEntryName, helperToolName, written, written))
	m, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	desc := ToAdapterType(m).Describe(corespec.ModelConfig{})
	if len(desc.Tools) != 1 {
		t.Fatalf("described tools = %+v; want one echo tool", desc.Tools)
	}
	tool := desc.Tools[0]
	if description, guidance := tool.Description.String(), tool.Prompt.String(); description != written || guidance != written {
		t.Fatalf("description = %q, prompt = %q; want both %q, untemplated", description, guidance, written)
	}
	if sources := len(tool.Description.Sources()) + len(tool.Prompt.Sources()); sources != 0 {
		t.Fatalf("manifest tool text has %d sources; want none, the harness did not write it", sources)
	}
}

func TestDriverStartForwardsBriefAndFinishes(t *testing.T) {
	t.Parallel()
	var finished []adapter.Finished
	drv := newHelperDriver(t, nil, "", adapter.Deps{Finish: func(f adapter.Finished) { finished = append(finished, f) }})
	if err := drv.Start(t.Context(), adapter.Brief{Task: "do work", Entry: helperEntryName}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	must.Equal(t, len(finished), 1)
	got := finished[0]
	if got.Workflow != helperDriverName || got.RunID != helperRunID || got.Outcome != adapter.OutcomeDone || got.Report != "started:do work" {
		t.Fatalf("finished = %+v; want helper-driver run-1 done started:do work", got)
	}
}

func TestDriverSuspendReturnsCheckpoint(t *testing.T) {
	t.Parallel()
	drv := newHelperDriver(t, nil, "", adapter.Deps{})
	checkpoint, err := drv.Suspend(t.Context(), adapter.Call{
		Workflow: "other-workflow",
		Why:      "needs input",
		Brief:    adapter.Brief{Task: "the task"},
	})
	if err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	must.Equal(t, checkpoint, "cp:other-workflow:needs input:the task")
}

func TestDriverResumeForwardsCheckpointAndFinishes(t *testing.T) {
	t.Parallel()
	var finished []adapter.Finished
	drv := newHelperDriver(t, nil, "", adapter.Deps{Finish: func(f adapter.Finished) { finished = append(finished, f) }})
	err := drv.Resume(t.Context(), adapter.Return{
		Workflow:   helperDriverName,
		RunID:      helperRunID,
		Checkpoint: "cp:saved",
	})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	must.Equal(t, len(finished), 1)
	got := finished[0]
	if got.Workflow != helperDriverName || got.RunID != helperRunID || got.Outcome != adapter.OutcomeDone || got.Report != "resumed:cp:saved" {
		t.Fatalf("finished = %+v; want helper-driver run-1 done resumed:cp:saved", got)
	}
}

func TestDriverExecuteReturnsChildResult(t *testing.T) {
	t.Parallel()
	drv := newHelperDriver(t, nil, "", adapter.Deps{})
	result, err := drv.Execute(t.Context(), helperToolName, "call-1", json.RawMessage(helperToolArgsJSON), nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if result.Text != "echo:echo:call-1:"+helperToolArgsJSON {
		t.Fatalf("result text = %q; want echoed tool, call id and arguments", result.Text)
	}
	if result.IsError {
		t.Fatal("result IsError = true; want false")
	}
	if result.Details["tool"] != helperToolName {
		t.Fatalf("result details = %v; want tool=%s", result.Details, helperToolName)
	}
}

func TestDriverBlocksToolCallFromChild(t *testing.T) {
	t.Parallel()
	drv := newHelperDriver(t, nil, "", adapter.Deps{})
	block, _ := drv.OnToolCall(t.Context(), adapter.ToolCallEvent{ID: "call-1", ToolName: "blocked"})
	if block == nil || !block.Block || block.Reason != "blocked by driver" {
		t.Fatalf("block = %+v; want blocked with driver reason", block)
	}
}

func TestDriverAllowsUnblockedToolCall(t *testing.T) {
	t.Parallel()
	drv := newHelperDriver(t, nil, "", adapter.Deps{})
	block, details := drv.OnToolCall(t.Context(), adapter.ToolCallEvent{ID: "call-2", ToolName: helperToolName})
	if block != nil {
		t.Fatalf("block = %+v; want nil for an allowed tool", block)
	}
	if details["tool"] != helperToolName {
		t.Fatalf("details = %v; want tool=%s", details, helperToolName)
	}
}

func TestDriverTransformsInputFromChild(t *testing.T) {
	t.Parallel()
	drv := newHelperDriver(t, nil, "", adapter.Deps{})
	result := drv.OnInput(t.Context(), adapter.InputEvent{Text: "transform-me", Source: "rpc"})
	if result.Action != adapter.InputTransform || result.Text != "transformed" {
		t.Fatalf("input result = %+v; want transform to transformed", result)
	}
}

func TestDriverRunCommandReachesChild(t *testing.T) {
	t.Parallel()
	trace := filepath.Join(t.TempDir(), "trace")
	drv := newHelperDriver(t, map[string]string{helperTraceEnv: trace}, "", adapter.Deps{})
	if err := drv.RunCommand(t.Context(), "ping", "now"); err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	if got := readTrace(t, trace); got != methodRunCommand+"\n" {
		t.Fatalf("trace = %q; want only %s", got, methodRunCommand)
	}
}

func TestDriverStopReachesChild(t *testing.T) {
	t.Parallel()
	trace := filepath.Join(t.TempDir(), "trace")
	drv := newHelperDriver(t, map[string]string{helperTraceEnv: trace}, "", adapter.Deps{})
	stopper, ok := drv.(adapter.Stopper)
	if !ok {
		t.Fatalf("driver %T does not implement adapter.Stopper", drv)
	}
	if err := stopper.Stop(t.Context()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got := readTrace(t, trace); got != methodStop+"\n" {
		t.Fatalf("trace = %q; want only %s", got, methodStop)
	}
}

func TestOptionalHooksMissingReturnSafeDefaults(t *testing.T) {
	t.Parallel()
	trace := filepath.Join(t.TempDir(), "trace")
	drv := newHelperDriver(t, map[string]string{helperNoHooksEnv: "1", helperTraceEnv: trace}, "", adapter.Deps{})
	if block, details := drv.OnToolCall(t.Context(), adapter.ToolCallEvent{ToolName: helperToolName}); block != nil || details != nil {
		t.Fatalf("OnToolCall = (%+v, %v); want nil results when the hook is missing", block, details)
	}
	if result := drv.OnInput(t.Context(), adapter.InputEvent{Text: "hello"}); result.Action != adapter.InputContinue {
		t.Fatalf("OnInput action = %q; want continue when the hook is missing", result.Action)
	}
	if err := drv.RunCommand(t.Context(), "ping", ""); err != nil {
		t.Fatalf("RunCommand error = %v; want nil when the hook is missing", err)
	}
	stopper, ok := drv.(adapter.Stopper)
	if !ok {
		t.Fatalf("driver %T does not implement adapter.Stopper", drv)
	}
	if err := stopper.Stop(t.Context()); err != nil {
		t.Fatalf("Stop error = %v; want nil when the hook is missing", err)
	}
	drv.OnSessionStart(t.Context())
	drv.OnAgentSettled(t.Context(), adapter.SettledEvent{Aborted: true})
	want := strings.Join([]string{
		methodOnToolCall,
		methodOnInput,
		methodRunCommand,
		methodStop,
		methodOnSessionStart,
		methodOnAgentSettled,
	}, "\n") + "\n"
	must.Equal(t, readTrace(t, trace), want)
}

func TestDriverTimesOutHangingRPCAndCancels(t *testing.T) {
	t.Parallel()
	cancelPath := filepath.Join(t.TempDir(), "cancel")
	drv := newHelperDriver(t, map[string]string{
		helperHangEnv:       methodExecute,
		helperCancelPathEnv: cancelPath,
	}, "100ms", adapter.Deps{})
	_, err := drv.Execute(t.Context(), helperToolName, "call-1", json.RawMessage(helperToolArgsJSON), nil)
	if err == nil {
		t.Fatal("Execute succeeded on a hanging driver; want a timeout")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Execute error = %v; want timeout wrapping context.DeadlineExceeded", err)
	}
	testkit.WaitFor(t, 2*time.Second, func() bool {
		_, statErr := os.Stat(cancelPath)
		return statErr == nil
	}, "cancel notification")
	data, readErr := os.ReadFile(cancelPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(data) != "cancelled" {
		t.Fatalf("cancel file = %q; want cancelled", data)
	}
}

func TestDriverFailsOnMalformedJSONResponse(t *testing.T) {
	t.Parallel()
	drv := newHelperDriver(t, map[string]string{helperMalformedEnv: methodExecute}, "", adapter.Deps{})
	_, err := drv.Execute(t.Context(), helperToolName, "call-1", json.RawMessage(helperToolArgsJSON), nil)
	if !errors.Is(err, jsonrpc.ErrMalformed) {
		t.Fatalf("Execute error = %v; want jsonrpc.ErrMalformed", err)
	}
}

func TestDriverReportsChildCrashWithStderr(t *testing.T) {
	t.Parallel()
	drv := newHelperDriver(t, map[string]string{helperCrashEnv: methodExecute}, "", adapter.Deps{})
	_, err := drv.Execute(t.Context(), helperToolName, "call-1", json.RawMessage(helperToolArgsJSON), nil)
	var exitErr *processExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("Execute error = %v; want a *processExitError", err)
	}
	must.Equal(t, exitErr.stderr, "driver crashed")
}

func TestDriverPropagatesRPCError(t *testing.T) {
	t.Parallel()
	drv := newHelperDriver(t, map[string]string{helperRPCErrorEnv: methodExecute}, "", adapter.Deps{})
	_, err := drv.Execute(t.Context(), helperToolName, "call-1", json.RawMessage(helperToolArgsJSON), nil)
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) {
		t.Fatalf("Execute error = %v; want a *jsonrpc.Error", err)
	}
	if rpcErr.Code != helperRPCErrorCode || rpcErr.Message != "child failure" {
		t.Fatalf("rpc error = %+v; want code %d and child failure", rpcErr, helperRPCErrorCode)
	}
}

func TestDriverDescribeFallsBackToManifestTools(t *testing.T) {
	t.Parallel()
	m := helperManifest(t, map[string]string{helperNoDescribeEnv: "1"}, "")
	m.Tools = []toolWire{{Name: "manifest-tool", Label: "Manifest", Parameters: json.RawMessage(`{"type":"object"}`)}}
	if err := Validate(m); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	drv, err := ToAdapterType(m).New(adapter.Deps{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = drv.Close() })
	desc := drv.Describe()
	if len(desc.Tools) != 1 || desc.Tools[0].Name != "manifest-tool" {
		t.Fatalf("described tools = %+v; want manifest-tool fallback", desc.Tools)
	}
}

func TestDriverExecuteFinishesWorkflow(t *testing.T) {
	t.Parallel()
	var finished []adapter.Finished
	drv := newHelperDriver(t, map[string]string{helperFinishEnv: methodExecute}, "", adapter.Deps{Finish: func(f adapter.Finished) { finished = append(finished, f) }})
	if _, err := drv.Execute(t.Context(), helperToolName, "call-1", json.RawMessage(helperToolArgsJSON), nil); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	must.Equal(t, len(finished), 1)
	if got := finished[0]; got.RunID != helperRunID || got.Outcome != adapter.OutcomeDone || got.Report != "finished:"+methodExecute {
		t.Fatalf("finished = %+v; want run-1 done finished:%s", got, methodExecute)
	}
}

func TestDriverRunCommandFinishesWorkflow(t *testing.T) {
	t.Parallel()
	var finished []adapter.Finished
	drv := newHelperDriver(t, map[string]string{helperFinishEnv: methodRunCommand}, "", adapter.Deps{Finish: func(f adapter.Finished) { finished = append(finished, f) }})
	if err := drv.RunCommand(t.Context(), "ping", "now"); err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	must.Equal(t, len(finished), 1)
	if got := finished[0]; got.RunID != helperRunID || got.Outcome != adapter.OutcomeDone || got.Report != "finished:"+methodRunCommand {
		t.Fatalf("finished = %+v; want run-1 done finished:%s", got, methodRunCommand)
	}
}

func TestDriverUsesHostCwdAndDepsEnv(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	resolved, err := filepath.EvalSymlinks(dir)
	must.OK(t, err)
	probe := filepath.Join(t.TempDir(), "probe")
	env := append(os.Environ(), helperEnvValueEnv+"=from-deps")
	drv := newHelperDriver(t, map[string]string{helperProbeEnv: probe}, "", adapter.Deps{
		Host: testkit.NewFakePorts(t.TempDir(), dir),
		Env:  env,
	})
	if err := drv.Start(t.Context(), adapter.Brief{Task: "x"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(readTrace(t, probe)), "\n")
	if len(lines) != 2 || !sameDir(t, lines[0], resolved) || lines[1] != "from-deps" {
		t.Fatalf("child probe = %q; want cwd %q and env from-deps", lines, resolved)
	}
}

func TestDriverExecuteTimesOutOnNonReadingChild(t *testing.T) {
	t.Parallel()
	pidPath := filepath.Join(t.TempDir(), "pid")
	drv := newHelperDriver(t, map[string]string{helperStopReadEnv: "1", helperPidEnv: pidPath}, "", adapter.Deps{})
	if desc := drv.Describe(); len(desc.Tools) != 1 {
		t.Fatalf("described tools = %+v; want the helper tool from the child", desc.Tools)
	}
	data, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatalf("read child pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("parse child pid %q: %v", data, err)
	}
	t.Cleanup(func() { killIfAlive(t, pid) })
	large := json.RawMessage(fmt.Sprintf(`{"blob":%q}`, strings.Repeat("a", 1<<20)))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err = drv.Execute(ctx, helperToolName, "call-1", large, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Execute error = %v; want timeout wrapping context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(started); elapsed > 30*time.Second {
		t.Fatalf("Execute took %s; want write bounded by its 100ms deadline", elapsed)
	}
	closeDone := make(chan error, 1)
	go func() { closeDone <- drv.Close() }()
	select {
	case closeErr := <-closeDone:
		if !errors.Is(closeErr, context.DeadlineExceeded) {
			t.Fatalf("Close error = %v; want the bounded close RPC timeout", closeErr)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Close did not return; want the kill to run despite the blocked write")
	}
	if process.Alive(pid) {
		t.Fatalf("child pid %d is still alive after Close; want it killed", pid)
	}
}

func TestDriverFailsPendingCallsOnCleanStdoutEOF(t *testing.T) {
	t.Parallel()
	drv := newHelperDriver(t, map[string]string{helperCloseOutEnv: methodExecute}, "60s", adapter.Deps{})
	started := time.Now()
	_, err := drv.Execute(t.Context(), helperToolName, "call-1", json.RawMessage(helperToolArgsJSON), nil)
	if !errors.Is(err, errConnClosed) {
		t.Fatalf("Execute error = %v; want errConnClosed on clean stdout EOF", err)
	}
	if elapsed := time.Since(started); elapsed > 30*time.Second {
		t.Fatalf("Execute took %s; want EOF to fail the call before its timeout", elapsed)
	}
}

func TestDriverCancelsRequestQueuedAfterTimeout(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	release := filepath.Join(dir, "release")
	cancelPath := filepath.Join(dir, "cancel")
	trace := filepath.Join(dir, "trace")
	drv := newHelperDriver(t, map[string]string{
		helperHoldAfterEnv:   methodDescribe,
		helperHoldReadyEnv:   ready,
		helperHoldReleaseEnv: release,
		helperCancelPathEnv:  cancelPath,
		helperTraceEnv:       trace,
	}, "10s", adapter.Deps{})
	if desc := drv.Describe(); len(desc.Tools) != 1 {
		t.Fatalf("described tools = %+v; want the helper echo tool", desc.Tools)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(ready)
		return err == nil
	}, "child to stop reading stdin")
	large := json.RawMessage(fmt.Sprintf(`{"blob":%q}`, strings.Repeat("a", 1<<20)))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err := drv.Execute(ctx, helperToolName, "call-1", large, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Execute error = %v; want timeout wrapping context.DeadlineExceeded", err)
	}
	writeFile(t, release, "resume")
	testkit.WaitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(cancelPath)
		return err == nil
	}, "cancel notification after the child resumes reading")
	want := strings.Join([]string{methodDescribe, methodExecute, jsonrpc.CancelMethod}, "\n") + "\n"
	must.Equal(t, readTrace(t, trace), want)
}

func TestDriverReceivesReplyBeforeChildExit(t *testing.T) {
	t.Parallel()
	var finished []adapter.Finished
	drv := newHelperDriver(t, map[string]string{
		helperExitAfterEnv: methodExecute,
		helperFinishEnv:    methodExecute,
		helperPadEnv:       strconv.Itoa(1 << 20),
	}, "", adapter.Deps{Finish: func(f adapter.Finished) { finished = append(finished, f) }})
	result, err := drv.Execute(t.Context(), helperToolName, "call-1", json.RawMessage(helperToolArgsJSON), nil)
	if err != nil {
		t.Fatalf("Execute error = %v; want the reply the child wrote before exiting", err)
	}
	must.Equal(t, len(result.Text), 1<<20)
	if len(finished) != 1 || finished[0].Report != "finished:"+methodExecute {
		t.Fatalf("finish calls = %+v; want one finished:%s", finished, methodExecute)
	}
}

func TestRPCConnDemuxesOutOfOrderReplies(t *testing.T) {
	t.Parallel()
	clientReader, serverWriter := io.Pipe()
	serverReader, clientWriter := io.Pipe()
	conn := newRPCConn(clientReader, clientWriter, func() error { return errConnClosed })
	var wg sync.WaitGroup
	t.Cleanup(func() {
		conn.Fail(errConnClosed)
		_ = serverReader.Close()
		_ = serverWriter.Close()
		wg.Wait()
	})
	serverErr := make(chan error, 1)
	wg.Go(func() { serverErr <- serveOutOfOrderReplies(serverReader, serverWriter) })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type callResult struct {
		method string
		reply  string
		err    error
	}
	results := make(chan callResult, 2)
	for _, method := range []string{"first", "second"} {
		go func(method string) {
			raw, err := conn.Call(ctx, method, nil)
			reply := ""
			if err == nil {
				var payload struct {
					Method string `json:"method"`
				}
				err = json.Unmarshal(raw, &payload)
				reply = payload.Method
			}
			results <- callResult{method: method, reply: reply, err: err}
		}(method)
	}
	replies := map[string]string{}
	for range 2 {
		result := <-results
		if result.err != nil {
			t.Fatalf("call %s error = %v; want a reply", result.method, result.err)
		}
		replies[result.method] = result.reply
	}
	for _, method := range []string{"first", "second"} {
		if replies[method] != method {
			t.Fatalf("call %s reply = %q; want its own reply", method, replies[method])
		}
	}
	if err := <-serverErr; err != nil {
		t.Fatalf("serve: %v", err)
	}
}

func serveOutOfOrderReplies(reader io.Reader, writer io.Writer) error {
	scanner := bufio.NewScanner(reader)
	requests := make([]helperMessage, 0, 2)
	for len(requests) < 2 {
		if !scanner.Scan() {
			return fmt.Errorf("read request %d: %v", len(requests), scanner.Err())
		}
		var msg helperMessage
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			return err
		}
		requests = append(requests, msg)
	}
	for i := len(requests) - 1; i >= 0; i-- {
		result, err := json.Marshal(struct {
			Method string `json:"method"`
		}{Method: requests[i].Method})
		if err != nil {
			return err
		}
		payload, err := json.Marshal(helperMessage{JSONRPC: "2.0", ID: requests[i].ID, Result: result})
		if err != nil {
			return err
		}
		if _, err := writer.Write(append(payload, '\n')); err != nil {
			return err
		}
	}
	return nil
}

func TestDriverCloseStopsChildProcess(t *testing.T) {
	t.Parallel()
	pidPath := filepath.Join(t.TempDir(), "pid")
	drv := newHelperDriver(t, map[string]string{helperPidEnv: pidPath}, "", adapter.Deps{})
	_ = drv.Describe()
	data, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatalf("read child pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("parse child pid %q: %v", data, err)
	}
	t.Cleanup(func() { killIfAlive(t, pid) })
	if err := drv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if process.Alive(pid) {
		t.Fatalf("child pid %d is still alive after Close; want it stopped", pid)
	}
	if err := drv.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func killIfAlive(t *testing.T, pid int) {
	t.Helper()
	if pid <= 0 || !process.Alive(pid) {
		return
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		t.Error(err)
		return
	}
	if err := proc.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Error(err)
	}
}

func TestHelperProcess(t *testing.T) {
	if path := os.Getenv(helperOrphanHoldEnv); path != "" {
		_ = os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o600)
		helperSleepForever()
	}
	if os.Getenv(helperEnv) != "1" {
		return
	}
	runHelperDriver()
	os.Exit(0)
}

func runHelperDriver() {
	if path := os.Getenv(helperOrphanSpawn); path != "" {
		spawnOrphanHolder(path)
	}
	if path := os.Getenv(helperPidEnv); path != "" {
		_ = os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o600)
	}
	if path := os.Getenv(helperProbeEnv); path != "" {
		cwd, _ := os.Getwd()
		_ = os.WriteFile(path, []byte(cwd+"\n"+os.Getenv(helperEnvValueEnv)), 0o600)
	}
	crashMethod := os.Getenv(helperCrashEnv)
	malformedMethod := os.Getenv(helperMalformedEnv)
	hangMethod := os.Getenv(helperHangEnv)
	rpcErrorMethod := os.Getenv(helperRPCErrorEnv)
	closeOutMethod := os.Getenv(helperCloseOutEnv)
	noDescribe := os.Getenv(helperNoDescribeEnv) == "1"
	stopReading := os.Getenv(helperStopReadEnv) == "1"
	noHooks := os.Getenv(helperNoHooksEnv) == "1"
	reader := bufio.NewReader(os.Stdin)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var req helperRequest
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		if trace := os.Getenv(helperTraceEnv); trace != "" {
			appendHelperTrace(trace, req.Method)
		}
		if req.Method == jsonrpc.CancelMethod {
			if path := os.Getenv(helperCancelPathEnv); path != "" {
				_ = os.WriteFile(path, []byte("cancelled"), 0o600)
			}
			continue
		}
		if crashMethod != "" && req.Method == crashMethod {
			fmt.Fprintln(os.Stderr, "driver crashed")
			os.Exit(1)
		}
		if malformedMethod != "" && req.Method == malformedMethod {
			fmt.Fprintln(os.Stdout, "{malformed")
			continue
		}
		if closeOutMethod != "" && req.Method == closeOutMethod {
			_ = os.Stdout.Close()
			time.Sleep(2 * time.Second)
			os.Exit(0)
		}
		if hangMethod != "" && req.Method == hangMethod {
			continue
		}
		if rpcErrorMethod != "" && req.Method == rpcErrorMethod {
			writeHelperReply(req.ID, nil, &jsonrpc.Error{Code: helperRPCErrorCode, Message: "child failure"})
			continue
		}
		if noDescribe && req.Method == methodDescribe {
			writeHelperReply(req.ID, nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "method not found"})
			continue
		}
		if noHooks && helperOptionalMethod(req.Method) {
			writeHelperReply(req.ID, nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "method not found"})
			continue
		}
		handleHelperMethod(req)
		if holdAfter := os.Getenv(helperHoldAfterEnv); holdAfter != "" && req.Method == holdAfter {
			holdHelperReading(os.Getenv(helperHoldReadyEnv), os.Getenv(helperHoldReleaseEnv))
		}
		if exitAfter := os.Getenv(helperExitAfterEnv); exitAfter != "" && req.Method == exitAfter {
			os.Exit(0)
		}
		if stopReading && req.Method == methodDescribe {
			helperSleepForever()
		}
		if req.Method == methodClose {
			return
		}
	}
}

func holdHelperReading(readyPath, releasePath string) {
	_ = os.WriteFile(readyPath, []byte("ready"), 0o600)
	for {
		if _, err := os.Stat(releasePath); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func helperSleepForever() {
	for {
		time.Sleep(time.Hour)
	}
}

type helperRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type helperMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
}

type helperWire struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *jsonrpc.Error  `json:"error,omitempty"`
}

type helperToolResult struct {
	Text    string            `json:"text"`
	Details map[string]string `json:"details,omitempty"`
	IsError bool              `json:"isError,omitempty"`
}

type helperExecuteWire struct {
	helperToolResult
	Finished *finishedPayload `json:"finished,omitempty"`
}

type helperToolCallResult struct {
	Block   *adapter.Block    `json:"block,omitempty"`
	Details map[string]string `json:"details,omitempty"`
}

func helperFinished(method string) *finishedPayload {
	return &finishedPayload{
		workflowRef: workflowRef{Workflow: helperDriverName},
		RunID:       helperRunID,
		Outcome:     adapter.OutcomeDone,
		Report:      "finished:" + method,
	}
}

func helperOptionalMethod(method string) bool {
	switch method {
	case methodRunCommand, methodOnToolCall, methodOnInput, methodOnSessionStart, methodOnAgentSettled, methodStop:
		return true
	default:
		return false
	}
}

func appendHelperTrace(path, method string) {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintln(file, method)
	_ = file.Close()
}

func writeHelperReply(id json.RawMessage, result json.RawMessage, rpcErr *jsonrpc.Error) {
	payload, err := json.Marshal(helperWire{JSONRPC: "2.0", ID: id, Result: result, Error: rpcErr})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	payload = append(payload, '\n')
	if _, err := os.Stdout.Write(payload); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func writeHelperEncoded(id json.RawMessage, value json.RawMessage, err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	writeHelperReply(id, value, nil)
}

func handleHelperMethod(req helperRequest) {
	switch req.Method {
	case methodDescribe:
		describe := fmt.Sprintf(`{"tools":[{"name":%q,"label":"Echo","description":"Echo arguments","promptSnippet":%q,"promptGuidelines":[%q],"parameters":{"type":"object"}}],"commands":[{"name":"ping","description":"Ping"}]}`, helperToolName, helperPromptSnippet, helperPromptGuideline)
		writeHelperReply(req.ID, json.RawMessage(describe), nil)
	case methodStart:
		var params briefPayload
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeHelperReply(req.ID, nil, &jsonrpc.Error{Code: helperInvalidParams, Message: err.Error()})
			return
		}
		result := startResult{Finished: &finishedPayload{
			workflowRef: workflowRef{Workflow: helperDriverName},
			RunID:       helperRunID,
			Outcome:     adapter.OutcomeDone,
			Report:      "started:" + params.Task,
			Value:       params.Args,
		}}
		if value := os.Getenv(helperValueReplyEnv); value != "" {
			result.Finished.Value = json.RawMessage(value)
		}
		if outcome := os.Getenv(helperOutcomeEnv); outcome != "" {
			result.Finished.Outcome = adapter.Outcome(outcome)
		}
		encoded, err := json.Marshal(result)
		writeHelperEncoded(req.ID, encoded, err)
	case methodSuspend:
		var params callPayload
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeHelperReply(req.ID, nil, &jsonrpc.Error{Code: helperInvalidParams, Message: err.Error()})
			return
		}
		result := suspendResult{Checkpoint: fmt.Sprintf("cp:%s:%s:%s", params.Workflow, params.Why, params.Brief.Task)}
		encoded, err := json.Marshal(result)
		writeHelperEncoded(req.ID, encoded, err)
	case methodResume:
		var params returnPayload
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeHelperReply(req.ID, nil, &jsonrpc.Error{Code: helperInvalidParams, Message: err.Error()})
			return
		}
		result := startResult{Finished: &finishedPayload{
			workflowRef: workflowRef{Workflow: helperDriverName},
			RunID:       helperRunID,
			Outcome:     adapter.OutcomeDone,
			Report:      "resumed:" + params.Checkpoint,
		}}
		if params.Result != nil {
			result.Finished.Value = params.Result.Value
		}
		encoded, err := json.Marshal(result)
		writeHelperEncoded(req.ID, encoded, err)
	case methodExecute:
		var params executeParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeHelperReply(req.ID, nil, &jsonrpc.Error{Code: helperInvalidParams, Message: err.Error()})
			return
		}
		text := fmt.Sprintf("echo:%s:%s:%s", params.Tool, params.CallID, string(params.Params))
		if pad, err := strconv.Atoi(os.Getenv(helperPadEnv)); err == nil && pad > 0 {
			text = strings.Repeat("p", pad)
		}
		result := helperExecuteWire{
			helperToolResult: helperToolResult{
				Text:    text,
				Details: map[string]string{"tool": params.Tool},
			},
		}
		if os.Getenv(helperFinishEnv) == methodExecute {
			result.Finished = helperFinished(methodExecute)
		}
		encoded, err := json.Marshal(result)
		writeHelperEncoded(req.ID, encoded, err)
	case methodRunCommand:
		if os.Getenv(helperFinishEnv) == methodRunCommand {
			encoded, err := json.Marshal(startResult{Finished: helperFinished(methodRunCommand)})
			writeHelperEncoded(req.ID, encoded, err)
			return
		}
		writeHelperReply(req.ID, helperEmptyResult, nil)
	case methodOnToolCall:
		var params onToolCallParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeHelperReply(req.ID, nil, &jsonrpc.Error{Code: helperInvalidParams, Message: err.Error()})
			return
		}
		var result helperToolCallResult
		if params.ToolName == "blocked" {
			result.Block = &adapter.Block{Block: true, Reason: "blocked by driver"}
		} else {
			result.Details = map[string]string{"tool": params.ToolName}
		}
		encoded, err := json.Marshal(result)
		writeHelperEncoded(req.ID, encoded, err)
	case methodOnInput:
		var params onInputParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeHelperReply(req.ID, nil, &jsonrpc.Error{Code: helperInvalidParams, Message: err.Error()})
			return
		}
		result := adapter.InputResult{Action: adapter.InputContinue}
		if params.Text == "transform-me" {
			result = adapter.InputResult{Action: adapter.InputTransform, Text: "transformed"}
		}
		encoded, err := json.Marshal(result)
		writeHelperEncoded(req.ID, encoded, err)
	case methodOnSessionStart, methodOnAgentSettled, methodStop:
		writeHelperReply(req.ID, helperEmptyResult, nil)
	case methodClose:
		writeHelperReply(req.ID, helperEmptyResult, nil)
	default:
		writeHelperReply(req.ID, nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "method not found"})
	}
}

func sameDir(t *testing.T, got, want string) bool {
	t.Helper()
	a, err := os.Stat(got)
	if err != nil {
		return false
	}
	b, err := os.Stat(want)
	must.OK(t, err)
	return os.SameFile(a, b)
}
