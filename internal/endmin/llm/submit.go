package llm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
)

const (
	SubmitToolName = "submit_output"
	submitRepairs  = 2
)

type Submission struct {
	Markdown string `json:"markdown"`
	Outcome  string `json:"outcome"`
}

type ViolationError struct {
	Violations []pipeline.Violation
}

func (e *ViolationError) Error() string {
	lines := make([]string, 0, len(e.Violations))
	for _, violation := range e.Violations {
		lines = append(lines, "- "+violation.Detail)
	}
	return "submit_output was rejected:\n" + strings.Join(lines, "\n")
}

func submitTool(schema pipeline.Schema) Tool {
	return Tool{
		ToolSpec: ToolSpec{
			Name:        SubmitToolName,
			Description: submitDescription(schema),
			Parameters:  submitParameters(schema),
		},
	}
}

func submitDescription(schema pipeline.Schema) string {
	headings := "no headings are required"
	if len(schema.Headings) > 0 {
		headings = "the markdown must hold a non-empty `## " + strings.Join(schema.Headings, "`, `## ") + "` section"
	}
	return fmt.Sprintf(
		"Finish the stage by submitting its output. The output is saved only when the %s schema accepts it; %s and the outcome must be one of: %s.",
		schema.Name, headings, strings.Join(schema.OutcomeEnum(), ", "),
	)
}

func submitParameters(schema pipeline.Schema) json.RawMessage {
	enum, err := json.Marshal(schema.OutcomeEnum())
	if err != nil {
		enum = []byte("[]")
	}
	return json.RawMessage(fmt.Sprintf(
		`{"type":"object","additionalProperties":false,"required":["markdown","outcome"],"properties":{"markdown":{"type":"string"},"outcome":{"type":"string","enum":%s}}}`,
		enum,
	))
}

func submitRepairHint(schema pipeline.Schema) string {
	if len(schema.Headings) == 0 {
		return fmt.Sprintf("Submit again with an allowed outcome (%s).", strings.Join(schema.OutcomeEnum(), ", "))
	}
	return fmt.Sprintf(
		"Submit again with the headings %s and an allowed outcome (%s).",
		strings.Join(schema.Headings, ", "),
		strings.Join(schema.OutcomeEnum(), ", "),
	)
}

func decodeSubmission(args json.RawMessage) (Submission, error) {
	var submission Submission
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&submission); err != nil {
		return Submission{}, fmt.Errorf("the submit_output arguments are not valid: %w", err)
	}
	return submission, nil
}
