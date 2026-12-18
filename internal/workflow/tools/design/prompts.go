package design

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

// SmallestIcon is the width in pixels of the smallest icon exported, the
// one a mark has to read at.
const SmallestIcon = 16

// The tool and its facts, for prompts to name them.
func init() {
	prompt.Tools(Name)
	prompt.Value("SmallestIcon", SmallestIcon)
	prompt.Value("WantedIdeas", wantedIdeas)
}
