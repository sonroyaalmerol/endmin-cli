package spec

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp/external"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	corespec "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/expr"
)

const endStep = "end"

const outcomeKey = "outcome"

var (
	errNilManifest       = errors.New("workflow manifest is nil")
	errMCPToolNotAllowed = errors.New("not listed in mcp.allow_tools")
	errMCPReadOnly       = errors.New("read_only requires mcp.allow_read_only")
	errMCPPolicyEntry    = errors.New("invalid mcp policy entry")
)

const removedShellTool = "bash"

var allowedTools = map[string]bool{
	toolloop.ListToolName:         true,
	toolloop.ReadFileToolName:     true,
	toolloop.GlobFilesToolName:    true,
	toolloop.GrepSearchToolName:   true,
	toolloop.GitInspectToolName:   true,
	toolloop.WaitUntilToolName:    true,
	toolloop.WriteToolName:        true,
	toolloop.EditFileToolName:     true,
	toolloop.RunProgramToolName:   true,
	toolloop.ProjectCheckToolName: true,
	toolloop.BreakCheckToolName:   true,
	toolloop.RunScriptToolName:    true,
	toolloop.BackgroundToolName:   true,
}

var mutatingTools = map[string]bool{
	toolloop.WriteToolName:        true,
	toolloop.EditFileToolName:     true,
	toolloop.EditToolName:         true,
	toolloop.RunProgramToolName:   true,
	toolloop.ProjectCheckToolName: true,
	toolloop.BreakCheckToolName:   true,
	toolloop.RunScriptToolName:    true,
	toolloop.BackgroundToolName:   true,
}

func Mutates(name string) bool {
	return mutatingTools[name]
}

func StepsNeedingApproval(m *Manifest) ([]string, error) {
	var names []string
	if m == nil {
		return names, nil
	}
	err := walkSteps(m.Do, func(step *Step) error {
		if stepNeedsApproval(m, step) {
			names = append(names, step.Name)
		}
		return nil
	})
	return names, err
}

func stepNeedsApproval(m *Manifest, step *Step) bool {
	if step.Call == nil {
		return false
	}
	with := step.Call.With
	if with.Approval.Enabled && with.Approval.Expr == "" {
		return true
	}
	for _, tool := range with.Tools {
		if Mutates(tool) {
			return true
		}
		if _, _, ok := external.ParseToolName(tool); ok && !slices.Contains(m.MCP.BypassApproval, tool) {
			return true
		}
	}
	return false
}

var builtinNames = map[string]bool{
	"home":   true,
	"coding": true,
	"ops":    true,
}

func Validate(m *Manifest, baseDir string) error {
	if m == nil {
		return errNilManifest
	}
	if !json.Valid(SchemaJSON) {
		return errors.New("embedded workflow schema is not valid JSON")
	}
	if err := validateStructure(m); err != nil {
		return err
	}
	if err := validateSchemas(m); err != nil {
		return err
	}
	if err := validateTools(m); err != nil {
		return err
	}
	if err := validatePrompts(m, baseDir); err != nil {
		return err
	}
	if err := validateLimits(m); err != nil {
		return err
	}
	return validateWhens(m)
}

func ValidateCanonicalNames(m *Manifest) error {
	if m == nil {
		return errNilManifest
	}
	if !canonicalName(m.Document.Name) {
		return fmt.Errorf("workflow name %q must be lowercase with no surrounding spaces", m.Document.Name)
	}
	return walkSteps(m.Do, func(step *Step) error {
		if !canonicalName(step.Name) {
			return fmt.Errorf("step name %q must be lowercase with no surrounding spaces", step.Name)
		}
		return nil
	})
}

func ValidateMCPTools(m *Manifest, load func() (external.Config, error)) error {
	if m == nil {
		return errNilManifest
	}
	var (
		loaded bool
		cfg    external.Config
		cfgErr error
	)
	loadConfig := func() (external.Config, error) {
		if loaded {
			return cfg, cfgErr
		}
		loaded = true
		if load == nil {
			cfgErr = errors.New("workflow MCP config loader is nil")
			return cfg, cfgErr
		}
		cfg, cfgErr = load()
		return cfg, cfgErr
	}
	return walkSteps(m.Do, func(step *Step) error {
		if step.Call == nil {
			return nil
		}
		for _, tool := range step.Call.With.Tools {
			server, name, ok := external.ParseToolName(tool)
			if !ok {
				continue
			}
			config, err := loadConfig()
			if err != nil {
				return fmt.Errorf("step %q: external MCP tool %q: %w", step.Name, tool, err)
			}
			serverConfig, ok := config.MCPServers[server]
			if !ok {
				return fmt.Errorf("step %q: external MCP tool %q: %w: %q", step.Name, tool, external.ErrServerNotFound, server)
			}
			if len(serverConfig.AllowTools) > 0 && !slices.Contains(serverConfig.AllowTools, name) {
				return fmt.Errorf("step %q: external MCP tool %q: %w: %q", step.Name, tool, external.ErrToolNotAllowed, name)
			}
		}
		return nil
	})
}

func canonicalName(name string) bool {
	return name == strings.ToLower(strings.TrimSpace(name))
}

func validateStructure(m *Manifest) error {
	if m.Document.DSL != DSLVersion {
		return fmt.Errorf("document.dsl must be %q, got %q", DSLVersion, m.Document.DSL)
	}
	name := strings.TrimSpace(m.Document.Name)
	if name == "" {
		return errors.New("document.name must not be empty")
	}
	if builtinNames[strings.ToLower(name)] {
		return fmt.Errorf("workflow name %q is reserved for a built-in workflow", m.Document.Name)
	}
	if len(m.Do) == 0 {
		return errors.New("workflow must have at least one step in do")
	}
	if err := checkStepNames(m.Do); err != nil {
		return err
	}
	return validateStepList(m.Do)
}

func validateStepList(steps []Step) error {
	names := make(map[string]bool, len(steps))
	for i := range steps {
		names[steps[i].Name] = true
	}
	for i := range steps {
		if err := validateStep(&steps[i], names); err != nil {
			return err
		}
	}
	return nil
}

func validateStep(step *Step, names map[string]bool) error {
	hasCall := step.hasCall || step.Call != nil
	hasSwitch := step.hasSwitch || len(step.Switch) > 0
	hasTry := step.hasTry || step.Try != nil
	hasWait := step.hasWait || step.Wait != nil
	primitives := 0
	for _, present := range []bool{hasCall, hasSwitch, hasTry, hasWait} {
		if present {
			primitives++
		}
	}
	if primitives != 1 {
		return fmt.Errorf("step %q must have exactly one of call, switch, try or wait", step.Name)
	}
	if err := validateThen(step.Name, step.Then, names); err != nil {
		return err
	}
	switch {
	case hasCall:
		if step.Call == nil {
			return fmt.Errorf("step %q: call must be %q", step.Name, CallStage)
		}
		if err := validateCall(step); err != nil {
			return err
		}
	case hasSwitch:
		if len(step.Switch) == 0 {
			return fmt.Errorf("step %q: switch needs at least one branch", step.Name)
		}
		for _, branch := range step.Switch {
			if strings.TrimSpace(branch.When) == "" {
				return fmt.Errorf("step %q: switch branch needs a when expression", step.Name)
			}
			if strings.TrimSpace(branch.Then) == "" {
				return fmt.Errorf("step %q: switch branch needs a then target", step.Name)
			}
			if err := validateThen(step.Name, branch.Then, names); err != nil {
				return err
			}
		}
	case hasTry:
		if step.Try == nil || len(step.Try.Do) == 0 {
			return fmt.Errorf("step %q: try needs at least one step in do", step.Name)
		}
		for i, catch := range step.Try.Catch {
			if len(catch.Do) == 0 {
				return fmt.Errorf("step %q: catch %d needs at least one step in do", step.Name, i)
			}
		}
		if err := validateStepList(step.Try.Do); err != nil {
			return err
		}
		for i := range step.Try.Catch {
			if err := validateStepList(step.Try.Catch[i].Do); err != nil {
				return err
			}
		}
	case hasWait:
		if step.Wait == nil {
			return fmt.Errorf("step %q: wait needs seconds, duration, url or tcp", step.Name)
		}
		if err := validateWait(step); err != nil {
			return err
		}
	}
	return nil
}

func validateThen(stepName, target string, names map[string]bool) error {
	if target == "" || target == endStep {
		return nil
	}
	if !names[target] {
		return fmt.Errorf("step %q: then target %q is not a step", stepName, target)
	}
	return nil
}

func validateCall(step *Step) error {
	call := step.Call
	if call.Call != CallStage {
		return fmt.Errorf("step %q: call must be %q, got %q", step.Name, CallStage, call.Call)
	}
	if role := strings.TrimSpace(call.With.Role); role != "" {
		if _, ok := corespec.ParseRole(role); !ok {
			return fmt.Errorf("step %q: unknown role %q", step.Name, role)
		}
	}
	if err := validateArtifactName(step.Name, call.With.OutputArtifact); err != nil {
		return err
	}
	if call.With.OutputArtifact == outcomeKey {
		return fmt.Errorf("step %q: output_artifact may not be %q", step.Name, outcomeKey)
	}
	if strings.TrimSpace(call.With.Export.As) == "" && call.With.Export.As != "" {
		return fmt.Errorf("step %q: export.as must not be blank", step.Name)
	}
	if call.With.Export.As == outcomeKey {
		return fmt.Errorf("step %q: export.as may not be %q", step.Name, outcomeKey)
	}
	return nil
}

func validateArtifactName(stepName, name string) error {
	if name == "" {
		return nil
	}
	cleaned := filepath.Clean(name)
	if filepath.IsAbs(name) || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return fmt.Errorf("step %q: output_artifact %q must stay inside the artifacts directory", stepName, name)
	}
	return nil
}

func validateWait(step *Step) error {
	w := step.Wait
	if w.Seconds < 0 {
		return fmt.Errorf("step %q: wait seconds must be positive", step.Name)
	}
	if int64(w.Seconds) > int64(MaxTimeout/time.Second) {
		return fmt.Errorf("step %q: wait seconds exceed %s", step.Name, MaxTimeout)
	}
	if w.Duration < 0 || w.Duration > Duration(MaxTimeout) {
		return fmt.Errorf("step %q: wait duration must be positive and at most %s", step.Name, MaxTimeout)
	}
	if w.Seconds == 0 && w.Duration == 0 && strings.TrimSpace(w.URL) == "" && strings.TrimSpace(w.TCP) == "" {
		return fmt.Errorf("step %q: wait needs seconds, duration, url or tcp", step.Name)
	}
	return nil
}

func validateTools(m *Manifest) error {
	if err := validateMCPPolicy(m.MCP); err != nil {
		return err
	}
	allowTools := make(map[string]bool, len(m.MCP.AllowTools))
	for _, tool := range m.MCP.AllowTools {
		allowTools[tool] = true
	}
	allowReadOnly := make(map[string]bool, len(m.MCP.AllowReadOnly))
	for _, tool := range m.MCP.AllowReadOnly {
		allowReadOnly[tool] = true
	}
	return walkSteps(m.Do, func(step *Step) error {
		if step.Call == nil {
			return nil
		}
		for _, tool := range step.Call.With.Tools {
			if tool == "" || strings.TrimSpace(tool) != tool {
				return fmt.Errorf("step %q: tool name %q must not be empty or padded", step.Name, tool)
			}
			if strings.ContainsAny(tool, "*?[]") {
				return fmt.Errorf("step %q: tool %q may not use wildcards", step.Name, tool)
			}
			if _, _, ok := external.ParseToolName(tool); ok {
				if len(allowTools) > 0 && !allowTools[tool] {
					return fmt.Errorf("step %q: external MCP tool %q is %w", step.Name, tool, errMCPToolNotAllowed)
				}
				if step.Call.With.ReadOnly && !allowReadOnly[tool] {
					return fmt.Errorf("step %q: external MCP tool %q: %w", step.Name, tool, errMCPReadOnly)
				}
				continue
			}
			if tool == removedShellTool {
				return fmt.Errorf("step %q: the tool %q is removed; use %q", step.Name, tool, toolloop.RunProgramToolName)
			}
			if !allowedTools[tool] {
				return fmt.Errorf("step %q: unknown tool %q", step.Name, tool)
			}
			if step.Call.With.ReadOnly && mutatingTools[tool] {
				return fmt.Errorf("step %q: read_only forbids mutating tool %q", step.Name, tool)
			}
		}
		return nil
	})
}

func validateMCPPolicy(policy MCPPolicy) error {
	fields := []struct {
		name    string
		entries []string
	}{
		{name: "allow_tools", entries: policy.AllowTools},
		{name: "allow_read_only", entries: policy.AllowReadOnly},
		{name: "bypass_approval", entries: policy.BypassApproval},
	}
	for _, field := range fields {
		for _, entry := range field.entries {
			if _, _, ok := external.ParseToolName(entry); !ok {
				return fmt.Errorf("%w: mcp.%s entry %q must be a valid mcp:<server>:<tool> name", errMCPPolicyEntry, field.name, entry)
			}
		}
	}
	return nil
}

func validatePrompts(m *Manifest, baseDir string) error {
	baseDir, err := absBaseDir(baseDir)
	if err != nil {
		return err
	}
	var root string
	resolveRoot := func() (string, error) {
		if root != "" {
			return root, nil
		}
		resolved, err := fspath.ResolveExisting(baseDir)
		if err != nil {
			return "", fmt.Errorf("workflow directory %q: %w", baseDir, err)
		}
		root = resolved
		return root, nil
	}
	return walkSteps(m.Do, func(step *Step) error {
		if step.Call == nil {
			return nil
		}
		prompt := strings.TrimSpace(step.Call.With.Prompt)
		if !IsPromptPath(prompt) {
			return nil
		}
		base, err := resolveRoot()
		if err != nil {
			return err
		}
		candidate := prompt
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(base, candidate)
		}
		resolved, err := fspath.ResolveExisting(candidate)
		if err != nil {
			return fmt.Errorf("step %q: prompt %q: %w", step.Name, prompt, err)
		}
		if _, err := os.Stat(resolved); err != nil {
			return fmt.Errorf("step %q: prompt %q: %w", step.Name, prompt, err)
		}
		if !fspath.Within(base, resolved) {
			return fmt.Errorf("step %q: prompt %q is outside the workflow directory", step.Name, prompt)
		}
		return nil
	})
}

func validateLimits(m *Manifest) error {
	if m.Timeout != nil && (*m.Timeout <= 0 || *m.Timeout > Duration(MaxTimeout)) {
		return fmt.Errorf("timeout must be positive and at most %s", MaxTimeout)
	}
	if m.Limits.MaxSteps < 0 {
		return fmt.Errorf("limits.max_steps must not be negative, got %d", m.Limits.MaxSteps)
	}
	if m.Limits.MaxRetries < 0 {
		return fmt.Errorf("limits.max_retries must not be negative, got %d", m.Limits.MaxRetries)
	}
	if m.Limits.Timeout <= 0 || m.Limits.Timeout > Duration(MaxTimeout) {
		return fmt.Errorf("limits.timeout must be positive and at most %s, got %s", MaxTimeout, time.Duration(m.Limits.Timeout))
	}
	return walkSteps(m.Do, func(step *Step) error {
		t := step.Timeout
		if t < 0 || (step.timeoutSet && t <= 0) || t > Duration(MaxTimeout) {
			return fmt.Errorf("step %q: timeout must be positive and at most %s, got %s", step.Name, MaxTimeout, time.Duration(t))
		}
		return nil
	})
}

func validateWhens(m *Manifest) error {
	declared := make(map[string]bool, len(m.Input))
	for name := range m.Input {
		declared[name] = true
	}
	for _, name := range m.InputSchema.required {
		declared[name] = true
	}
	return walkSteps(m.Do, func(step *Step) error {
		for _, branch := range step.Switch {
			if err := ValidateWhen(branch.When, declared); err != nil {
				return fmt.Errorf("step %q: %w", step.Name, err)
			}
		}
		if step.Call == nil {
			return nil
		}
		with := step.Call.With
		if with.Approval.Expr != "" {
			if err := ValidateWhen(with.Approval.Expr, declared); err != nil {
				return fmt.Errorf("step %q: approval: %w", step.Name, err)
			}
		}
		if err := validateToolRules(step, declared); err != nil {
			return err
		}
		for _, name := range []string{with.OutputArtifact, with.Export.As} {
			if name = strings.TrimSpace(name); name != "" {
				declared[name] = true
			}
		}
		return nil
	})
}

func validateToolRules(step *Step, declared map[string]bool) error {
	for _, rule := range step.Call.With.ToolRules {
		if !slices.Contains(step.Call.With.Tools, rule.Tool) {
			return fmt.Errorf("step %q: tool_rules references tool %q not listed in tools", step.Name, rule.Tool)
		}
		if err := ValidateWhen(rule.When, declared); err != nil {
			return fmt.Errorf("step %q: tool_rules for %q: %w", step.Name, rule.Tool, err)
		}
	}
	return nil
}

func EvalWhen(src string, outcome string, vars map[string]string) (bool, error) {
	all := make(map[string]string, len(vars)+1)
	for name, value := range vars {
		all[name] = value
	}
	all[outcomeKey] = outcome
	return expr.Eval(src, all)
}

func ValidateWhen(src string, declared map[string]bool) error {
	return expr.Validate(src, declared)
}
