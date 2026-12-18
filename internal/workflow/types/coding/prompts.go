package coding

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/base/prompt"
)

// What the coding prompts ask of a model and that nothing else enforces.
const (
	// fastFiles is about how many files a change may touch for Research to
	// take the fast way to Execute.
	fastFiles = 3
	// discoverWordsPerQuestion and discoverWords bound a discovery report.
	discoverWordsPerQuestion = 150
	discoverWords            = 600
	// reviewWords bounds a review worker's report.
	reviewWords = 250
)

// The tools and facts of the coding workflow, for its prompts to name.
func init() {
	prompt.Tools(NativeTools...)
	prompt.Tools(stageAccess.Tools()...)
	prompt.Tools(exposedToolNames...)
	prompt.Tools(ResearchWebTools...)
	prompt.Tools(EveryStage...)
	prompt.Tools(TaskName, scoutFilesTool, scoutSearchTool, scoutReadTool)
	prompt.Value("HandoffRepairs", HandoffRepairCap)
	prompt.Value("FastFiles", fastFiles)
	prompt.Value("DiscoverWordsPerQuestion", discoverWordsPerQuestion)
	prompt.Value("DiscoverWords", discoverWords)
	prompt.Value("ReviewWords", reviewWords)
}
