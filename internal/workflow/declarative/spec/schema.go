package spec

import (
	"encoding/json"
	"fmt"
	"slices"

	"go.yaml.in/yaml/v3"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/contract"
)

const (
	inputSchemaKey  = "input_schema"
	outputSchemaKey = "output_schema"
	stringType      = "string"
)

type DataSchema struct {
	Contract  contract.Schema
	takesJSON map[string]bool
	required  []string
}

func (s *DataSchema) UnmarshalYAML(value *yaml.Node) error {
	var document any
	if err := value.Decode(&document); err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	raw, err := json.Marshal(document)
	if err != nil {
		return fmt.Errorf("schema is not JSON: %w", err)
	}
	schema, err := contract.Parse(raw)
	if err != nil {
		return err
	}
	var declared struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if err := json.Unmarshal(raw, &declared); err != nil {
		return fmt.Errorf("schema must be a mapping with mapping properties and a required list of names: %w", err)
	}
	s.Contract = schema
	s.takesJSON = make(map[string]bool, len(declared.Properties))
	for name, property := range declared.Properties {
		s.takesJSON[name] = takesJSON(property)
	}
	s.required = declared.Required
	return nil
}

func takesJSON(property json.RawMessage) bool {
	var declared struct {
		Type json.RawMessage `json:"type"`
	}
	if err := json.Unmarshal(property, &declared); err != nil || len(declared.Type) == 0 {
		return false
	}
	var kinds []string
	if err := json.Unmarshal(declared.Type, &kinds); err != nil {
		var kind string
		return json.Unmarshal(declared.Type, &kind) == nil && kind != stringType
	}
	return !slices.Contains(kinds, stringType)
}

func (s DataSchema) IsZero() bool {
	return s.Contract.IsZero()
}

func (s DataSchema) MissingRequired(vars map[string]string) (string, bool) {
	for _, name := range s.required {
		if _, ok := vars[name]; !ok {
			return name, true
		}
	}
	return "", false
}

func (s DataSchema) OutputValue(vars map[string]string) (json.RawMessage, error) {
	object := make(map[string]json.RawMessage, len(s.takesJSON))
	for name, parse := range s.takesJSON {
		text, ok := vars[name]
		if !ok {
			continue
		}
		if parse && json.Valid([]byte(text)) {
			object[name] = json.RawMessage(text)
			continue
		}
		quoted, err := json.Marshal(text)
		if err != nil {
			return nil, fmt.Errorf("%s: %q: %w", outputSchemaKey, name, err)
		}
		object[name] = quoted
	}
	value, err := json.Marshal(object)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", outputSchemaKey, err)
	}
	if err := s.Contract.Validate(value); err != nil {
		return nil, fmt.Errorf("%s: %w", outputSchemaKey, err)
	}
	return value, nil
}

func validateSchemas(m *Manifest) error {
	if err := m.InputSchema.compile(); err != nil {
		return fmt.Errorf("%s: %w", inputSchemaKey, err)
	}
	if err := m.OutputSchema.compile(); err != nil {
		return fmt.Errorf("%s: %w", outputSchemaKey, err)
	}
	return nil
}

func (s DataSchema) compile() error {
	if s.IsZero() {
		return nil
	}
	return s.Contract.Compile()
}
