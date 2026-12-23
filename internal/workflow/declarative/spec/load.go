package spec

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	corespec "github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func LoadFile(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	baseDir := filepath.Dir(path)
	m, err := Parse(data, baseDir)
	if err != nil {
		return nil, err
	}
	if err := Validate(m, baseDir); err != nil {
		return nil, err
	}
	return m, nil
}

func absBaseDir(baseDir string) (string, error) {
	if strings.TrimSpace(baseDir) == "" {
		baseDir = "."
	}
	abs, err := filepath.Abs(baseDir)
	if err != nil {
		return "", fmt.Errorf("workflow directory %q: %w", baseDir, err)
	}
	return abs, nil
}

func Parse(data []byte, baseDir string) (*Manifest, error) {
	baseDir, err := absBaseDir(baseDir)
	if err != nil {
		return nil, err
	}
	m := &Manifest{
		Limits: Limits{
			MaxSteps:   DefaultMaxSteps,
			MaxRetries: DefaultMaxRetries,
			Timeout:    Duration(DefaultStepTimeout),
		},
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(m); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("declarative workflow is empty")
		}
		return nil, err
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err == nil {
		return nil, errors.New("declarative workflow must be a single document")
	} else if !errors.Is(err, io.EOF) {
		return nil, err
	}
	if err := applyStepDefaults(m.Do, m.Limits.Timeout); err != nil {
		return nil, err
	}
	if err := resolvePrompts(m.Do, baseDir); err != nil {
		return nil, err
	}
	if _, err := checkStepNames(m.Do); err != nil {
		return nil, err
	}
	return m, nil
}

func applyStepDefaults(steps []Step, timeout Duration) error {
	return walkSteps(steps, func(step *Step) error {
		if !step.timeoutSet && step.Timeout == 0 {
			step.Timeout = timeout
		}
		if step.Call != nil && strings.TrimSpace(step.Call.With.Role) == "" {
			step.Call.With.Role = corespec.Orchestrator.String()
		}
		return nil
	})
}

func resolvePrompts(steps []Step, baseDir string) error {
	return walkSteps(steps, func(step *Step) error {
		if step.Call == nil {
			return nil
		}
		prompt := strings.TrimSpace(step.Call.With.Prompt)
		if prompt == "" || !promptIsPath(prompt) {
			return nil
		}
		candidate := prompt
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(baseDir, candidate)
		}
		resolved, err := fspath.ResolveExisting(candidate)
		if err != nil {
			return fmt.Errorf("step %q: prompt %q: %w", step.Name, prompt, err)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return fmt.Errorf("step %q: prompt %q: %w", step.Name, prompt, err)
		}
		if info.IsDir() {
			return fmt.Errorf("step %q: prompt %q is a directory", step.Name, prompt)
		}
		step.Call.With.Prompt = resolved
		return nil
	})
}

func promptIsPath(prompt string) bool {
	trimmed := strings.TrimSpace(prompt)
	if trimmed == "" {
		return false
	}
	if filepath.IsAbs(trimmed) ||
		strings.HasPrefix(trimmed, "./") ||
		strings.HasPrefix(trimmed, "../") ||
		strings.HasPrefix(trimmed, ".\\") ||
		strings.HasPrefix(trimmed, "..\\") {
		return true
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return false
	}
	if strings.ContainsAny(trimmed, `/\`) {
		return true
	}
	switch strings.ToLower(filepath.Ext(trimmed)) {
	case ".md", ".txt":
		return true
	default:
		return false
	}
}

func walkSteps(steps []Step, fn func(*Step) error) error {
	for i := range steps {
		step := &steps[i]
		if err := fn(step); err != nil {
			return err
		}
		if step.Try == nil {
			continue
		}
		if err := walkSteps(step.Try.Do, fn); err != nil {
			return err
		}
		for j := range step.Try.Catch {
			if err := walkSteps(step.Try.Catch[j].Do, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkStepNames(steps []Step) (map[string]bool, error) {
	names := map[string]bool{}
	err := walkSteps(steps, func(step *Step) error {
		if strings.TrimSpace(step.Name) == "" {
			return errors.New("step name must not be empty")
		}
		if step.Name == endStep {
			return fmt.Errorf("step name %q is reserved", endStep)
		}
		if names[step.Name] {
			return fmt.Errorf("duplicate step name %q", step.Name)
		}
		names[step.Name] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	return names, nil
}
