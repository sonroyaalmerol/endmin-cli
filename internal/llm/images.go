package llm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // decodes WebP images
)

// Image is a picture a model reads. Data is PNG, JPEG, GIF or WebP.
type Image struct {
	MediaType string
	Data      []byte
}

// Hash names the image by its content.
func (i Image) Hash() string {
	sum := sha256.Sum256(i.Data)
	return hex.EncodeToString(sum[:])
}

// Base64 is the image's data as base64.
func (i Image) Base64() string { return base64.StdEncoding.EncodeToString(i.Data) }

func (i Image) dataURL() string { return "data:" + i.MediaType + ";base64," + i.Base64() }

const (
	// maxImageSide is the longest side an image is sent at: larger ones
	// cost more tokens and are scaled down by the providers anyway.
	maxImageSide = 1568
	// maxImageBytes bounds an image file that is read at all.
	maxImageBytes = 32 << 20
)

var imageExtensions = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true}

// IsImageFile says whether path names an image the models can read, by its
// extension.
func IsImageFile(path string) bool { return imageExtensions[strings.ToLower(filepath.Ext(path))] }

// ReadImage reads an image file for a model; see PrepareImage.
func ReadImage(path string) (Image, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Image{}, err
	}
	if info.Size() > maxImageBytes {
		return Image{}, fmt.Errorf("%s is larger than %d MB", filepath.Base(path), maxImageBytes>>20)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Image{}, err
	}
	return PrepareImage(data)
}

// ErrNotImage says data is no image a model can read.
var ErrNotImage = errors.New("llm: not a PNG, JPEG, GIF or WebP image")

// PrepareImage makes data ready for a model: an image no larger than
// maxImageSide on its longer side, as it is when it already is, else scaled
// down and stored as PNG, or as JPEG when it was a photo.
func PrepareImage(data []byte) (Image, error) {
	kind := http.DetectContentType(data)
	switch kind {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return Image{}, ErrNotImage
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Image{}, fmt.Errorf("%w: %w", ErrNotImage, err)
	}
	if config.Width <= maxImageSide && config.Height <= maxImageSide && kind != "image/webp" && kind != "image/gif" {
		return Image{MediaType: kind, Data: data}, nil
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return Image{}, fmt.Errorf("%w: %w", ErrNotImage, err)
	}
	scale := min(1, float64(maxImageSide)/float64(max(config.Width, config.Height)))
	w, h := max(int(float64(config.Width)*scale), 1), max(int(float64(config.Height)*scale), 1)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)
	var out bytes.Buffer
	if kind == "image/jpeg" {
		if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 85}); err != nil {
			return Image{}, err
		}
		return Image{MediaType: kind, Data: out.Bytes()}, nil
	}
	if err := png.Encode(&out, dst); err != nil {
		return Image{}, err
	}
	return Image{MediaType: "image/png", Data: out.Bytes()}, nil
}

var _ = gif.Decode // GIF decoding is registered by the import

// ImagePromptBytes budgets roughly a thousand tokens per image. Compressed
// file size is a poor predictor of the provider's visual token count.
const ImagePromptBytes = 4 << 10

type descriptionKey struct {
	run, session string
	image, focus [sha256.Size]byte
}

type imageCache struct {
	blind        sync.Map
	mu           sync.Mutex
	descriptions map[descriptionKey]string
}

func (cache *imageCache) remember(key descriptionKey, text string) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.descriptions == nil {
		cache.descriptions = make(map[descriptionKey]string)
	}
	if len(cache.descriptions) >= 64 {
		for old := range cache.descriptions {
			delete(cache.descriptions, old)
			break
		}
	}
	cache.descriptions[key] = text
}

// imageRefusalRe matches what providers answer to an image a model cannot
// read.
var imageRefusalRe = regexp.MustCompile(`(?i)\b(image|images|image_url|vision|multimodal|multi-modal|modalit(y|ies))\b`)

func hasImages(messages []Message) bool {
	return slices.ContainsFunc(messages, func(m Message) bool { return len(m.Images) > 0 })
}

// blind says whether model was found not to see images: its provider
// refused them.
func (c *Client) blind(provider, model string) bool {
	_, ok := c.images.blind.Load(provider + "/" + model)
	return ok
}

// refusedImages says whether err is a provider refusing the images of a
// request, and remembers the model as blind when it is.
func (c *Client) refusedImages(req ChatRequest, err error) bool {
	if err == nil || !hasImages(req.Messages) || c.blind(req.Provider, req.Model) {
		return false
	}
	var status *HTTPError
	if !errors.As(err, &status) || status.Status < 400 || status.Status >= 500 || !imageRefusalRe.MatchString(status.Body) {
		return false
	}
	c.images.blind.Store(req.Provider+"/"+req.Model, true)
	return true
}

const describeSystem = "You describe images for another model that cannot see them and must work from your words alone. " +
	"Say what matters for its work, which the context below explains: transcribe every visible text, number, error message and code exactly; " +
	"for a screenshot of an app, name its screen, the state of each control, what is highlighted, selected, broken or misaligned; " +
	"for a chart or diagram, its data and connections. Report what you see, not what you guess. Be complete but do not pad."

// seeImages gives a model that cannot see images a description of each in
// their place, written by a vision model with the context of the
// conversation.
func (c *Client) seeImages(ctx context.Context, req ChatRequest) []Message {
	if !hasImages(req.Messages) || !c.blind(req.Provider, req.Model) {
		return req.Messages
	}
	out := slices.Clone(req.Messages)
	for i := range out {
		if len(out[i].Images) == 0 {
			continue
		}
		focus := imageContext(out, i)
		var notes []string
		for n, img := range out[i].Images {
			notes = append(notes, fmt.Sprintf("[Image %d: %s]", n+1, c.describe(ctx, img, focus)))
		}
		out[i].Content = strings.TrimSpace(out[i].Content + "\n" + strings.Join(notes, "\n"))
		out[i].Images = nil
	}
	return out
}

const (
	contextRequestBytes = 1500
	contextToolBytes    = 500
	contextFailureBytes = 400
)

// imageContext tells the vision model what the image is for: what the user
// last asked, the text it came with, and the tool call that produced it.
func imageContext(messages []Message, at int) string {
	var parts []string
	for i := at - 1; i >= 0; i-- {
		if messages[i].Role == "user" && strings.TrimSpace(messages[i].Content) != "" {
			parts = append(parts, "The user's request: "+base.ClipBytes(messages[i].Content, contextRequestBytes))
			break
		}
	}
	m := messages[at]
	if m.Role == "tool" {
		for i := at - 1; i >= 0; i-- {
			for _, call := range messages[i].ToolCalls {
				if call.ID == m.ToolCallID {
					parts = append(parts, fmt.Sprintf("The image is the result of the tool call %s %s.", call.Name, base.ClipBytes(call.Arguments, contextToolBytes)))
				}
			}
		}
	}
	if text := strings.TrimSpace(m.Content); text != "" {
		parts = append(parts, "It came with this text: "+base.ClipBytes(text, contextRequestBytes))
	}
	return strings.Join(parts, "\n")
}

// describe is what img shows, from the first vision model that can say.
func (c *Client) describe(ctx context.Context, img Image, focus string) string {
	if len(c.Vision) == 0 {
		return "an image is here, but this model cannot see images and no vision model is configured to describe it; set the vision role"
	}
	scope := metrics.ScopeFromContext(ctx)
	cacheKey := descriptionKey{run: scope.RunID, session: scope.SessionID, image: sha256.Sum256(img.Data), focus: sha256.Sum256([]byte(focus))}
	c.images.mu.Lock()
	cached, ok := c.images.descriptions[cacheKey]
	c.images.mu.Unlock()
	if ok {
		return cached
	}
	var failures []string
	for _, key := range c.Vision {
		provider, id, ok := strings.Cut(key, "/")
		if !ok || c.blind(provider, id) {
			continue
		}
		resp, err := c.complete(ctx, ChatRequest{
			Provider:  provider,
			Model:     id,
			MaxTokens: 1500,
			Messages: []Message{
				{Role: "system", Content: describeSystem},
				{Role: "user", Content: "Context: " + focus + "\n\nDescribe the image.", Images: []Image{img}},
			},
		})
		if err != nil {
			c.refusedImages(ChatRequest{Provider: provider, Model: id, Messages: []Message{{Images: []Image{img}}}}, err)
			failures = append(failures, key+": "+err.Error())
			continue
		}
		text := "described by " + key + ": " + strings.TrimSpace(resp.Content)
		c.images.remember(cacheKey, text)
		return text
	}
	return "an image is here, but no vision model could describe it (" + base.ClipBytes(strings.Join(failures, "; "), contextFailureBytes) + ")"
}

// withSight replaces the images of a request with descriptions when its
// model cannot see them.
func (c *Client) withSight(ctx context.Context, req ChatRequest) ChatRequest {
	req.Messages = c.seeImages(ctx, req)
	return req
}

// DecodeImage is an image sent as base64, such as in an MCP or ACP content
// block, made ready for a model.
func DecodeImage(mediaType, data string) (Image, error) {
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return Image{}, fmt.Errorf("%w: %w", ErrNotImage, err)
	}
	img, err := PrepareImage(raw)
	if err != nil {
		return Image{}, err
	}
	if img.MediaType == "" {
		img.MediaType = mediaType
	}
	return img, nil
}

// Describe is what img shows, for a model that cannot see it, written by a
// vision model that is told focus: what the image is for.
func (c *Client) Describe(ctx context.Context, img Image, focus string) string {
	return c.describe(ctx, img, focus)
}
