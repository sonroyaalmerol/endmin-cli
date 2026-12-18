package codecheck

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

func init() {
	prompt.Value("CrowdedDirFiles", crowded)
	prompt.Value("SharedWordFiles", kin)
	prompt.Value("RepeatedLiteral", repeated)
	prompt.Value("QuotedWords", quoted)
}
