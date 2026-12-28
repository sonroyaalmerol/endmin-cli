package contextbudget

import "github.com/sonroyaalmerol/endmin-cli/internal/llm"

const (
	BytesPerToken = 4
	framingBytes  = 32
)

func Tokens(bytes int) int64 {
	return int64(bytes) / BytesPerToken
}

func PromptTokens(messages []llm.Message, tools []llm.ToolSpec) int64 {
	return Tokens(MessageBytes(messages)) + Tokens(SchemaBytes(tools))
}

func MessageBytes(messages []llm.Message) int {
	total := 0
	for i := range messages {
		message := &messages[i]
		total += framingBytes + len(message.Images)*llm.ImagePromptBytes + len(message.Role) + len(message.Content) + len(message.Reasoning) + len(message.ToolCallID) + len(message.Name)
		for _, call := range message.ToolCalls {
			total += framingBytes + len(call.ID) + len(call.Name) + len(call.Arguments)
		}
	}
	return total
}

func SchemaBytes(tools []llm.ToolSpec) int {
	total := 0
	for _, tool := range tools {
		total += framingBytes + len(tool.Name) + len(tool.Description.String()) + len(tool.Parameters)
	}
	return total
}
