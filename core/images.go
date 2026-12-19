package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

// ToolImagesData are the images a tool showed the model, for a frontend to
// show the user too.
type ToolImagesData struct {
	Tool   string      `json:"tool"`
	Images []ImageData `json:"images"`
}

// ImageData is one image in an event: its type and base64 data.
type ImageData struct {
	MediaType string `json:"mediaType"`
	Data      string `json:"data"`
}

// UserImagesData are the images of the user's last message.
type UserImagesData struct {
	Images []ImageData `json:"images"`
}

func (h *Host) emitUserImages(images []llm.Image) {
	if len(images) > 0 {
		h.emit(EventUserImages, h.SessionID(), UserImagesData{Images: toolImages("", images).Images})
	}
}

func toolImages(tool string, images []llm.Image) ToolImagesData {
	out := ToolImagesData{Tool: tool, Images: make([]ImageData, len(images))}
	for i, img := range images {
		out.Images[i] = ImageData{MediaType: img.MediaType, Data: img.Base64()}
	}
	return out
}

// promptBlocks is a message for the session's agent: its text, and its
// images as image blocks when the agent takes them, or else as descriptions
// a vision model writes with the message as context.
func (h *Host) promptBlocks(ctx context.Context, text string, images []llm.Image) []acp.ContentBlock {
	blocks := []acp.ContentBlock{acp.TextBlock(text)}
	if len(images) == 0 {
		return blocks
	}
	if h.agentSeesImages() {
		for _, img := range images {
			blocks = append(blocks, acp.ContentBlock{Type: "image", MimeType: img.MediaType, Data: img.Base64()})
		}
		return blocks
	}
	client := h.client()
	notes := make([]string, 0, len(images))
	for i, img := range images {
		notes = append(notes, fmt.Sprintf("[Image %d: %s]", i+1, client.Describe(ctx, img, "The user's message: "+text)))
	}
	blocks[0] = acp.TextBlock(strings.TrimSpace(text + "\n" + strings.Join(notes, "\n")))
	return blocks
}

// agentSeesImages says whether the session's agent takes images in prompts.
func (h *Host) agentSeesImages() bool {
	hr := h.activeRuntime()
	if hr == nil || hr.runtime() == nil {
		return false
	}
	return hr.runtime().Info().AgentCapabilities.PromptCapabilities.Image
}
