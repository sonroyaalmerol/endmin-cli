package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

var (
	ErrNoChoices     = errors.New("llm: the response holds no choices")
	ErrProviderError = errors.New("llm: the provider reported an error")
)

type responseMessage struct {
	Role             string            `json:"role"`
	Content          string            `json:"content"`
	Reasoning        string            `json:"reasoning"`
	ReasoningContent string            `json:"reasoning_content"`
	ToolCalls        []requestToolCall `json:"tool_calls"`
}

type response struct {
	Choices []struct {
		Message      responseMessage `json:"message"`
		FinishReason string          `json:"finish_reason"`
	} `json:"choices"`
	Usage json.RawMessage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

func DecodeResponse(data []byte) (ChatResponse, error) {
	var payload response
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&payload); err != nil {
		return ChatResponse{}, fmt.Errorf("llm: decode the response: %w", err)
	}
	if payload.Error != nil && payload.Error.Message != "" {
		return ChatResponse{}, fmt.Errorf("%w: %s", ErrProviderError, payload.Error.Message)
	}
	if len(payload.Choices) == 0 {
		return ChatResponse{}, ErrNoChoices
	}
	choice := payload.Choices[0]
	reasoning := choice.Message.Reasoning
	if reasoning == "" {
		reasoning = choice.Message.ReasoningContent
	}
	out := ChatResponse{
		Content:      choice.Message.Content,
		Reasoning:    reasoning,
		FinishReason: choice.FinishReason,
		Usage:        payload.Usage,
	}
	for _, call := range choice.Message.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, ToolCall{
			ID:        call.ID,
			Name:      call.Function.Name,
			Arguments: call.Function.Arguments,
		})
	}
	return out, nil
}
