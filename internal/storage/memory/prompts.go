package memory

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

const ReadToolName = "memory_read"

func init() {
	prompt.Tools(ReadToolName)
	prompt.Value("MaxLearnedTopics", MaxLearnedTopics)
}
