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
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	corespec "github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const endStep = "end"

const outcomeKey = "outcome"

const whenShellChars = ";|&$`><(){}\\\n\r*?~#"

var allowedTools = map[string]bool{
	toolloop.ListToolName:         true,
	toolloop.ReadFileToolName:     true,
	toolloop.GlobFilesToolName:    true,
	toolloop.GrepSearchToolName:   true,
	toolloop.GitInspectToolName:   true,
	toolloop.WaitUntilToolName:    true,
	toolloop.WriteToolName:        true,
	toolloop.EditFileToolName:     true,
	toolloop.BashToolName:         true,
	toolloop.ProjectCheckToolName: true,
	toolloop.BreakCheckToolName:   true,
	toolloop.RunScriptToolName:    true,
	toolloop.BackgroundToolName:   true,
}

var mutatingTools = map[string]bool{
	toolloop.WriteToolName:        true,
	toolloop.EditFileToolName:     true,
	toolloop.EditToolName:         true,
	toolloop.BashToolName:         true,
	toolloop.ProjectCheckToolName: true,
	toolloop.BreakCheckToolName:   true,
	toolloop.RunScriptToolName:    true,
	toolloop.BackgroundToolName:   true,
}

var builtinNames = map[string]bool{
	"home":   true,
	"coding": true,
	"ops":    true,
}

func Validate(m *Manifest, baseDir string) error {
	if m == nil {
		return errors.New("workflow manifest is nil")
	}
	if !json.Valid(SchemaJSON) {
		return errors.New("embedded workflow schema is not valid JSON")
	}
	if err := validateStructure(m); err != nil {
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
	if m.Limits.MaxSteps <= 0 || m.Limits.MaxSteps > MaxStepsLimit {
		return fmt.Errorf("limits.max_steps must be between 1 and %d, got %d", MaxStepsLimit, m.Limits.MaxSteps)
	}
	if m.Limits.MaxRetries <= 0 || m.Limits.MaxRetries > MaxRetriesLimit {
		return fmt.Errorf("limits.max_retries must be between 1 and %d, got %d", MaxRetriesLimit, m.Limits.MaxRetries)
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
	declared := map[string]bool{}
	err := walkSteps(m.Do, func(step *Step) error {
		if step.Call == nil {
			return nil
		}
		if name := step.Call.With.Export.As; strings.TrimSpace(name) != "" {
			declared[name] = true
		}
		if name := step.Call.With.OutputArtifact; strings.TrimSpace(name) != "" {
			declared[name] = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	return walkSteps(m.Do, func(step *Step) error {
		for _, branch := range step.Switch {
			if err := ValidateWhen(branch.When, declared); err != nil {
				return fmt.Errorf("step %q: %w", step.Name, err)
			}
		}
		return nil
	})
}

type whenExpr struct {
	key   string
	op    string
	value string
	list  []string
}

func EvalWhen(expr string, outcome string, vars map[string]string) (bool, error) {
	parsed, err := parseWhen(expr)
	if err != nil {
		return false, err
	}
	value := outcome
	if parsed.key != outcomeKey {
		var ok bool
		value, ok = vars[parsed.key]
		if !ok {
			return false, fmt.Errorf("when expression refers to unknown key %q", parsed.key)
		}
	}
	switch parsed.op {
	case "==":
		return value == parsed.value, nil
	case "!=":
		return value != parsed.value, nil
	case "in":
		return slices.Contains(parsed.list, value), nil
	default:
		return false, fmt.Errorf("unsupported operator %q", parsed.op)
	}
}

func ValidateWhen(expr string, declared map[string]bool) error {
	parsed, err := parseWhen(expr)
	if err != nil {
		return err
	}
	if parsed.key == outcomeKey {
		return nil
	}
	if !declared[parsed.key] {
		return fmt.Errorf("when expression refers to undeclared key %q", parsed.key)
	}
	return nil
}

func parseWhen(expr string) (whenExpr, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return whenExpr{}, errors.New("when expression is empty")
	}
	if strings.ContainsAny(trimmed, whenShellChars) {
		return whenExpr{}, fmt.Errorf("when expression %q contains disallowed characters", expr)
	}
	key, rest, err := parseWhenKey(trimmed)
	if err != nil {
		return whenExpr{}, fmt.Errorf("when expression %q: %w", expr, err)
	}
	rest = strings.TrimSpace(rest)
	var op string
	switch {
	case strings.HasPrefix(rest, "=="):
		op = "=="
		rest = rest[2:]
	case strings.HasPrefix(rest, "!="):
		op = "!="
		rest = rest[2:]
	case hasWhenWordPrefix(rest, "in"):
		op = "in"
		rest = rest[2:]
	default:
		return whenExpr{}, fmt.Errorf("when expression %q must use ==, != or in", expr)
	}
	rest = strings.TrimSpace(rest)
	if op == "in" {
		list, tail, err := parseWhenList(rest)
		if err != nil {
			return whenExpr{}, fmt.Errorf("when expression %q: %w", expr, err)
		}
		if strings.TrimSpace(tail) != "" {
			return whenExpr{}, fmt.Errorf("when expression %q has unexpected trailing text", expr)
		}
		return whenExpr{key: key, op: op, list: list}, nil
	}
	value, tail, err := parseWhenValue(rest)
	if err != nil {
		return whenExpr{}, fmt.Errorf("when expression %q: %w", expr, err)
	}
	if strings.TrimSpace(tail) != "" {
		return whenExpr{}, fmt.Errorf("when expression %q has unexpected trailing text", expr)
	}
	return whenExpr{key: key, op: op, value: value}, nil
}

func parseWhenKey(s string) (string, string, error) {
	i := 0
	for i < len(s) && isWhenKeyByte(s[i]) {
		i++
	}
	if i == 0 || !isWhenKeyStart(s[0]) {
		return "", "", errors.New("missing key before operator")
	}
	return s[:i], s[i:], nil
}

func isWhenKeyStart(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func isWhenKeyByte(b byte) bool {
	return isWhenKeyStart(b) || b >= '0' && b <= '9' || b == '.' || b == '-'
}

func hasWhenWordPrefix(s, word string) bool {
	if !strings.HasPrefix(s, word) {
		return false
	}
	if len(s) == len(word) {
		return true
	}
	return !isWhenKeyByte(s[len(word)])
}

func parseWhenList(s string) ([]string, string, error) {
	s = strings.TrimSpace(s)
	if s == "" || s[0] != '[' {
		return nil, "", errors.New("in requires a list [a, b]")
	}
	s = s[1:]
	var values []string
	for {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, "", errors.New("unterminated list")
		}
		if s[0] == ']' {
			return values, s[1:], nil
		}
		value, tail, err := parseWhenValue(s)
		if err != nil {
			return nil, "", err
		}
		values = append(values, value)
		s = strings.TrimSpace(tail)
		if s == "" {
			return nil, "", errors.New("unterminated list")
		}
		switch s[0] {
		case ',':
			s = s[1:]
		case ']':
			return values, s[1:], nil
		default:
			return nil, "", errors.New("list values must be separated by commas")
		}
	}
}

func parseWhenValue(s string) (string, string, error) {
	if s == "" {
		return "", "", errors.New("missing value")
	}
	quote := s[0]
	if quote == '"' || quote == '\'' {
		end := strings.IndexByte(s[1:], quote)
		if end < 0 {
			return "", "", errors.New("unterminated quoted string")
		}
		return s[1 : 1+end], s[2+end:], nil
	}
	i := 0
	for i < len(s) && !strings.ContainsRune(" \t,[]\"'", rune(s[i])) {
		i++
	}
	if i == 0 {
		return "", "", errors.New("missing value")
	}
	return s[:i], s[i:], nil
}
