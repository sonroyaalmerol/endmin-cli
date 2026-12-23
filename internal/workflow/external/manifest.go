// Package external discovers and runs out-of-process workflow drivers over stdio JSON-RPC.
package external

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

const (
	defaultTimeout = 30 * time.Second
	maxTimeout     = 5 * time.Minute
)

var (
	builtinNames = map[string]bool{
		"home":   true,
		"coding": true,
		"ops":    true,
	}
	errManifestNil        = errors.New("driver manifest is nil")
	errNameEmpty          = errors.New("driver name must not be empty")
	errNameNotCanonical   = errors.New("driver name must be lowercase with no surrounding spaces")
	errNameReserved       = errors.New("driver name is reserved for a built-in workflow")
	errCommandMissing     = errors.New("driver command must not be empty")
	errTimeoutInvalid     = errors.New("driver timeout is invalid")
	errTimeoutNotPositive = errors.New("driver timeout must be positive")
	errTimeoutTooLong     = errors.New("driver timeout exceeds maximum")
)

type Manifest struct {
	Name        string             `json:"name" yaml:"name"`
	Title       string             `json:"title,omitempty" yaml:"title,omitempty"`
	Description string             `json:"description,omitempty" yaml:"description,omitempty"`
	Command     string             `json:"command" yaml:"command"`
	Args        []string           `json:"args,omitempty" yaml:"args,omitempty"`
	Env         map[string]string  `json:"env,omitempty" yaml:"env,omitempty"`
	Entries     []adapter.Entry    `json:"entries,omitempty" yaml:"entries,omitempty"`
	Timeout     string             `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	Tools       []adapter.ToolSpec `json:"tools,omitempty" yaml:"tools,omitempty"`
}

func LoadFile(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m, err := decodeManifest(path, data)
	if err != nil {
		return nil, err
	}
	if err := Validate(m); err != nil {
		return nil, err
	}
	return m, nil
}

func decodeManifest(path string, data []byte) (*Manifest, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("driver manifest is empty")
	}
	if strings.EqualFold(filepath.Ext(path), ".json") {
		return decodeJSON(data)
	}
	return decodeYAML(data)
}

func decodeJSON(data []byte) (*Manifest, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var m Manifest
	if err := decoder.Decode(&m); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("driver manifest must be a single document")
		}
		return nil, err
	}
	return &m, nil
}

func decodeYAML(data []byte) (*Manifest, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var raw any
	if err := decoder.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("driver manifest is empty")
		}
		return nil, err
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err == nil {
		return nil, errors.New("driver manifest must be a single document")
	} else if !errors.Is(err, io.EOF) {
		return nil, err
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	return decodeJSON(encoded)
}

func Validate(m *Manifest) error {
	if m == nil {
		return errManifestNil
	}
	if strings.TrimSpace(m.Name) == "" {
		return errNameEmpty
	}
	if m.Name != strings.ToLower(strings.TrimSpace(m.Name)) {
		return fmt.Errorf("%w: %q", errNameNotCanonical, m.Name)
	}
	if builtinNames[m.Name] {
		return fmt.Errorf("%w: %q", errNameReserved, m.Name)
	}
	if strings.TrimSpace(m.Command) == "" {
		return errCommandMissing
	}
	if _, err := m.rpcTimeout(); err != nil {
		return err
	}
	entries := make(map[string]bool, len(m.Entries))
	for _, entry := range m.Entries {
		if strings.TrimSpace(entry.Name) == "" {
			return errors.New("entry name must not be empty")
		}
		if entries[entry.Name] {
			return fmt.Errorf("duplicate entry %q", entry.Name)
		}
		entries[entry.Name] = true
	}
	tools := make(map[string]bool, len(m.Tools))
	for _, tool := range m.Tools {
		if strings.TrimSpace(tool.Name) == "" {
			return errors.New("tool name must not be empty")
		}
		if tools[tool.Name] {
			return fmt.Errorf("duplicate tool %q", tool.Name)
		}
		tools[tool.Name] = true
		if len(tool.Parameters) > 0 && !json.Valid(tool.Parameters) {
			return fmt.Errorf("tool %q parameters are not valid JSON", tool.Name)
		}
	}
	return nil
}

func (m *Manifest) rpcTimeout() (time.Duration, error) {
	raw := strings.TrimSpace(m.Timeout)
	if raw == "" {
		return defaultTimeout, nil
	}
	timeout, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%w: %q: %v", errTimeoutInvalid, m.Timeout, err)
	}
	if timeout <= 0 {
		return 0, fmt.Errorf("%w: %q", errTimeoutNotPositive, m.Timeout)
	}
	if timeout > maxTimeout {
		return 0, fmt.Errorf("%w %s: %q", errTimeoutTooLong, maxTimeout, m.Timeout)
	}
	return timeout, nil
}
