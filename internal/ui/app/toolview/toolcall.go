package toolview

import "encoding/json"

type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type ToolContent struct {
	Type    string        `json:"type"`
	Content *ContentBlock `json:"content"`
	Path    string        `json:"path"`
	OldText *string       `json:"oldText"`
	NewText string        `json:"newText"`
}

type ToolLocation struct {
	Path string `json:"path"`
	Line *int   `json:"line"`
}

type ToolCall struct {
	ToolCallID string        `json:"toolCallId"`
	Title      string        `json:"title"`
	Name       string        `json:"name"`
	Kind       string        `json:"kind"`
	Status     string        `json:"status"`
	Content    []ToolContent `json:"content"`
	Locations  []ToolLocation
	RawInput   json.RawMessage `json:"rawInput"`
	RawOutput  json.RawMessage `json:"rawOutput"`
}

type PlanEntry struct {
	Content  string `json:"content"`
	Priority string `json:"priority"`
	Status   string `json:"status"`
}
