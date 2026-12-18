package prosecheck

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

func init() {
	prompt.Value("SentenceWords", longSentence)
	prompt.Value("InstructionWords", instructionWords)
}
