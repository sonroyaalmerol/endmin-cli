// Package wire holds a conversation and its form in the OpenAI-compatible
// dialect: how a provider is asked and how its answer is read.
package wire

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

type ToolCall struct {
	ID        string
	Name      string
	Arguments string
}

type ToolSpec struct {
	Name        string
	Description prompt.Text
	Parameters  json.RawMessage
}

type ToolChoice struct {
	Type string
	Name string
}

type ResponseFormat struct {
	Type   string
	Name   string
	Schema json.RawMessage
	Strict bool
}

type Message struct {
	Role    string
	Content string
	// Images are pictures that go with Content; a tool message's are the
	// tool's result.
	Images     []Image
	ToolCalls  []ToolCall
	ToolCallID string
	Failed     bool
	Name       string
	// Reasoning is what the model thought before an assistant message, which
	// some providers want back with it.
	Reasoning string
}

type ChatResponse struct {
	Content      string
	Reasoning    string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        json.RawMessage
}

// Image is a picture a model reads. Data is PNG, JPEG, GIF or WebP.
type Image struct {
	MediaType string
	Data      []byte
}

// Hash names the image by its content.
func (i Image) Hash() string {
	sum := sha256.Sum256(i.Data)
	return hex.EncodeToString(sum[:])
}

// Base64 is the image's data as base64.
func (i Image) Base64() string { return base64.StdEncoding.EncodeToString(i.Data) }

func (i Image) DataURL() string { return "data:" + i.MediaType + ";base64," + i.Base64() }
