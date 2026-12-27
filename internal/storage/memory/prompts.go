package memory

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

const StateToolName = "mem_state_kv"

func init() {
	prompt.Tools(StateToolName)
	prompt.Value("MaxLearnedTopics", MaxLearnedTopics)
}
