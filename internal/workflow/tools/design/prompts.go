package design

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

const (
	reviewLargeIcon  = 64
	reviewMiddleIcon = 32
)

var reviewSizes = []int{reviewLargeIcon, reviewMiddleIcon, SmallestIcon}

// SmallestIcon is the width in pixels of the smallest icon exported, the
// one a mark has to read at.
const SmallestIcon = 16

// The tool and its facts, for prompts to name them.
func init() {
	prompt.Tools(Name)
	prompt.Value("SmallestIcon", SmallestIcon)
	prompt.Value("WantedIdeas", wantedIdeas)
	prompt.Value("MaxDesigns", maxDesigns)
	prompt.Value("ReviewLargeIcon", reviewLargeIcon)
	prompt.Value("ReviewMiddleIcon", reviewMiddleIcon)
	prompt.Value("DefaultGrid", defaultSize)
	prompt.Value("WordmarkHeight", defaultWordmarkHeight)
	prompt.Value("WordmarkGap", defaultWordmarkGap)
}
