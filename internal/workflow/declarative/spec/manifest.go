// Package spec defines declarative workflow manifests, their JSON Schema,
// strict loader and validation rules.
package spec

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	DSLVersion = "1.0.0"
	CallStage  = "endmin:stage"

	DefaultStepTimeout = 5 * time.Minute
	MaxTimeout         = 24 * time.Hour
)

//go:embed workflow.schema.json
var SchemaJSON []byte

type Duration time.Duration

func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.ScalarNode {
		return errors.New("duration must be a string")
	}
	parsed, err := time.ParseDuration(strings.TrimSpace(value.Value))
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", value.Value, err)
	}
	*d = Duration(parsed)
	return nil
}

type Manifest struct {
	Document     Document          `yaml:"document"`
	Input        map[string]string `yaml:"input,omitempty"`
	InputSchema  DataSchema        `yaml:"input_schema,omitempty"`
	OutputSchema DataSchema        `yaml:"output_schema,omitempty"`
	MCP          MCPPolicy         `yaml:"mcp,omitempty"`
	Timeout      *Duration         `yaml:"timeout,omitempty"`
	Limits       Limits            `yaml:"limits,omitempty"`
	Do           []Step            `yaml:"do"`
}

type MCPPolicy struct {
	AllowTools     []string `yaml:"allow_tools,omitempty"`
	AllowReadOnly  []string `yaml:"allow_read_only,omitempty"`
	BypassApproval []string `yaml:"bypass_approval,omitempty"`
}

type Document struct {
	DSL       string `yaml:"dsl"`
	Namespace string `yaml:"namespace,omitempty"`
	Name      string `yaml:"name"`
	Version   string `yaml:"version,omitempty"`
	Title     string `yaml:"title,omitempty"`
	Summary   string `yaml:"summary,omitempty"`
}

type Limits struct {
	MaxSteps   int      `yaml:"max_steps,omitempty"`
	MaxRetries int      `yaml:"max_retries,omitempty"`
	Timeout    Duration `yaml:"timeout,omitempty"`
}

type Step struct {
	Name       string
	Call       *CallStep      `yaml:"call,omitempty"`
	Switch     []SwitchBranch `yaml:"switch,omitempty"`
	Try        *TryStep       `yaml:"try,omitempty"`
	Wait       *WaitStep      `yaml:"wait,omitempty"`
	Timeout    Duration
	Then       string `yaml:"then,omitempty"`
	timeoutSet bool
	hasCall    bool
	hasSwitch  bool
	hasTry     bool
	hasWait    bool
}

type stepFields struct {
	Call    *string        `yaml:"call"`
	With    *CallWith      `yaml:"with"`
	Switch  []SwitchBranch `yaml:"switch"`
	Try     *TryStep       `yaml:"try"`
	Wait    *WaitStep      `yaml:"wait"`
	Timeout *Duration      `yaml:"timeout"`
	Then    string         `yaml:"then"`
}

func (s *Step) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.MappingNode || len(value.Content) != 2 {
		return errors.New("step must be a mapping with exactly one step name")
	}
	name := strings.TrimSpace(value.Content[0].Value)
	if name == "" {
		return errors.New("step name must not be empty")
	}
	var fields stepFields
	data, err := yaml.Marshal(value.Content[1])
	if err != nil {
		return fmt.Errorf("step %q: %w", name, err)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fields); err != nil {
		return fmt.Errorf("step %q: %w", name, err)
	}
	if fields.With != nil && fields.Call == nil {
		return fmt.Errorf("step %q: with requires call", name)
	}
	present := map[string]bool{}
	if body := value.Content[1]; body.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(body.Content); i += 2 {
			present[body.Content[i].Value] = true
		}
	}
	s.Name = name
	s.hasCall = present["call"]
	s.hasSwitch = present["switch"]
	s.hasTry = present["try"]
	s.hasWait = present["wait"]
	if fields.Call != nil {
		s.Call = &CallStep{Call: *fields.Call, With: CallWith{}}
		if fields.With != nil {
			s.Call.With = *fields.With
		}
	}
	s.Switch = fields.Switch
	s.Try = fields.Try
	s.Wait = fields.Wait
	s.Then = fields.Then
	if fields.Timeout != nil {
		s.Timeout = *fields.Timeout
		s.timeoutSet = true
	}
	return nil
}

type CallStep struct {
	Call string   `yaml:"call"`
	With CallWith `yaml:"with,omitempty"`
}

type CallWith struct {
	Role           string       `yaml:"role,omitempty"`
	Prompt         string       `yaml:"prompt,omitempty"`
	Tools          []string     `yaml:"tools,omitempty"`
	ToolRules      []ToolRule   `yaml:"tool_rules,omitempty"`
	ReadOnly       bool         `yaml:"read_only,omitempty"`
	Approval       ApprovalGate `yaml:"approval,omitempty"`
	OutputArtifact string       `yaml:"output_artifact,omitempty"`
	Export         ExportSpec   `yaml:"export,omitempty"`
}

type ApprovalGate struct {
	Enabled bool
	Expr    string
}

func (a *ApprovalGate) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.ScalarNode {
		return errors.New("approval must be a boolean or expression")
	}
	switch value.Tag {
	case "!!bool":
		var enabled bool
		if err := value.Decode(&enabled); err != nil {
			return err
		}
		*a = ApprovalGate{Enabled: enabled}
		return nil
	case "!!str":
		trimmed := strings.TrimSpace(value.Value)
		if trimmed == "" {
			return errors.New("approval expression must not be empty")
		}
		*a = ApprovalGate{Enabled: true, Expr: trimmed}
		return nil
	default:
		return fmt.Errorf("approval must be a boolean or expression, got %q", value.Value)
	}
}

type ToolRule struct {
	Tool string `yaml:"tool"`
	When string `yaml:"when"`
}

type ExportSpec struct {
	As string `yaml:"as,omitempty"`
}

type SwitchBranch struct {
	When string `yaml:"when"`
	Then string `yaml:"then"`
}

type TryStep struct {
	Do    []Step
	Catch []CatchSpec `yaml:"catch,omitempty"`
}

type CatchSpec struct {
	On string `yaml:"on,omitempty"`
	Do []Step
}

type WaitStep struct {
	Seconds  int      `yaml:"seconds,omitempty"`
	Duration Duration `yaml:"duration,omitempty"`
	URL      string   `yaml:"url,omitempty"`
	TCP      string   `yaml:"tcp,omitempty"`
}
