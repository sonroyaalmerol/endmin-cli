package memory

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

// ReadToolName is the tool a model reads a memory topic with, named in the
// block that lists the topics.
const ReadToolName = "memory_read"

func init() {
	prompt.Tools(ReadToolName)
	prompt.Value("MaxLearnedTopics", MaxLearnedTopics)
}
