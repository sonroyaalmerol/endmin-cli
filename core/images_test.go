package core

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

// An image the user sends reaches an agent that takes images as an image
// block of the prompt.
func TestImagesReachTheAgentsPrompt(t *testing.T) {
	withOpsType(t)
	f := newFixture(t, func(opts *Options) { opts.WorkflowType, opts.TypeChosen = "ops", true })
	img := llm.Image{MediaType: "image/png", Data: []byte("\x89PNG\r\n\x1a\nfake")}
	must.OK(t, f.host.StartWith("what is on screen?", Attached{Images: []llm.Image{img}}))
	testkit.WaitFor(t, 5*time.Second, func() bool { return len(f.fake.Prompts()) == 1 }, "the first turn")
	blocks := f.fake.Prompts()[0].Prompt
	if len(blocks) != 2 || blocks[0].Text != "what is on screen?" || blocks[1].Type != "image" || blocks[1].MimeType != "image/png" || blocks[1].Data != img.Base64() {
		t.Fatalf("prompt blocks = %+v", blocks)
	}
}
