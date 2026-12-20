package llm_test

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(1, 1, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestImagesAreScaledDownForTheModel(t *testing.T) {
	small, err := llm.PrepareImage(pngOf(t, 40, 20))
	if err != nil || small.MediaType != "image/png" || !bytes.Equal(small.Data, pngOf(t, 40, 20)) {
		t.Fatalf("a small image changed: %v", err)
	}
	big, err := llm.PrepareImage(pngOf(t, 4000, 1000))
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(big.Data))
	if err != nil || cfg.Width != 1568 || cfg.Height != 392 {
		t.Fatalf("scaled to %dx%d, %v", cfg.Width, cfg.Height, err)
	}
	if _, err := llm.PrepareImage([]byte("not an image")); err == nil {
		t.Fatal("text was taken for an image")
	}
}

func TestImagesGoOnTheWireOfBothDialects(t *testing.T) {
	img := llm.Image{MediaType: "image/png", Data: pngOf(t, 4, 4)}
	messages := []llm.Message{
		{Role: "user", Content: "what is this?", Images: []llm.Image{img}},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "a", Name: "read_file", Arguments: "{}"}, {ID: "b", Name: "read_file", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "a", Content: "the image a.png:", Images: []llm.Image{img}},
		{Role: "tool", ToolCallID: "b", Content: "the image b.png:", Images: []llm.Image{img}},
	}
	srv, hts := newServer(t)
	client := &llm.Client{Providers: map[string]spec.Provider{"p": {BaseURL: hts.URL}}, Keys: testkit.Keys{"p": testkit.TestKey}}
	if _, err := client.Complete(t.Context(), llm.ChatRequest{Provider: "p", Model: "m", Messages: messages}); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(srv.call(0).Body["messages"])
	if err != nil {
		t.Fatal(err)
	}
	wire := string(raw)
	// The user's image goes with its text; the tool results stay text, and
	// their images follow both of them in one user message.
	if strings.Count(wire, `"type":"image_url"`) != 3 || !strings.Contains(wire, "data:image/png;base64,") || !strings.Contains(wire, "The images the tool calls above returned:") {
		t.Fatalf("openai messages = %s", wire)
	}
	var sent []map[string]any
	if err := json.Unmarshal(raw, &sent); err != nil || len(sent) != 5 || sent[2]["role"] != "tool" || sent[3]["role"] != "tool" || sent[4]["role"] != "user" {
		t.Fatalf("message order = %s", wire)
	}
}

func TestAModelThatCannotSeeGetsADescriptionWithContext(t *testing.T) {
	srv, hts := newServer(t)
	srv.statuses = []int{400, 200, 200, 200}
	srv.replies = []string{
		`{"error":{"message":"this model does not support image input"}}`,
		`{"choices":[{"message":{"role":"assistant","content":"A login form; the Submit button is disabled and red text says Password required."},"finish_reason":"stop"}]}`,
	}
	client := &llm.Client{Providers: map[string]spec.Provider{"p": {BaseURL: hts.URL}}, Keys: testkit.Keys{"p": testkit.TestKey}, Vision: []string{"p/seer"}}
	img := llm.Image{MediaType: "image/png", Data: pngOf(t, 8, 8)}
	req := llm.ChatRequest{Provider: "p", Model: "blind-" + t.Name(), Messages: []llm.Message{{Role: "user", Content: "why can't I log in?", Images: []llm.Image{img}}}}
	if _, err := client.Complete(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	describe := srv.call(1).Body
	if describe["model"] != "seer" || !strings.Contains(mustJSON(t, describe), "why can't I log in?") || !strings.Contains(mustJSON(t, describe), "image_url") {
		t.Fatalf("the vision model was asked %s", mustJSON(t, describe))
	}
	retried := mustJSON(t, srv.call(2).Body)
	if strings.Contains(retried, "image_url") || !strings.Contains(retried, "Submit button is disabled") || !strings.Contains(retried, "described by p/seer") {
		t.Fatalf("the blind model got %s", retried)
	}
	// Found blind once, described once: the next request goes straight to
	// the description.
	if _, err := client.Complete(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if srv.count() != 4 || strings.Contains(mustJSON(t, srv.call(3).Body), "image_url") {
		t.Fatalf("%d calls; the last sent %s", srv.count(), mustJSON(t, srv.call(srv.count()-1).Body))
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestReadFileShowsImages(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "shot.png"), pngOf(t, 10, 10), 0o600); err != nil {
		t.Fatal(err)
	}
	tools, err := toolloop.WorkspaceTools(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name != toolloop.ReadFileToolName {
			continue
		}
		text, images, err := tool.Call(t.Context(), json.RawMessage(`{"path":"shot.png"}`))
		if err != nil || len(images) != 1 || images[0].MediaType != "image/png" || !strings.Contains(text, "shot.png") {
			t.Fatalf("read_file = %q, %d images, %v", text, len(images), err)
		}
		if _, err := tool.Run(t.Context(), json.RawMessage(`{"path":"shot.png"}`)); err == nil {
			t.Fatal("a caller without images got an image's bytes as text")
		}
		return
	}
	t.Fatal("no read_file")
}

func TestDescriptionsRespectFocusSessionAndClient(t *testing.T) {
	srv, hts := newServer(t)
	makeClient := func() *llm.Client {
		return &llm.Client{Providers: map[string]spec.Provider{"p": {BaseURL: hts.URL}}, Keys: testkit.Keys{"p": testkit.TestKey}, Vision: []string{"p/seer"}}
	}
	c := makeClient()
	img := llm.Image{MediaType: "image/png", Data: pngOf(t, 8, 8)}
	first := metrics.WithScope(t.Context(), metrics.CallScope{SessionID: "first"})
	second := metrics.WithScope(t.Context(), metrics.CallScope{SessionID: "second"})
	c.Describe(first, img, "login")
	c.Describe(first, img, "login")
	c.Describe(first, img, "status")
	c.Describe(second, img, "login")
	makeClient().Describe(first, img, "login")
	if got := srv.count(); got != 4 {
		t.Fatalf("vision calls = %d, want one cache hit and four distinct requests", got)
	}
}
