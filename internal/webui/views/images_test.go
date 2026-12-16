package views

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestImagesRenderAsPictures(t *testing.T) {
	var buf bytes.Buffer
	src := "data:image/png;base64,iVBORw0KGgo="
	if err := StreamBody(StreamItem{Kind: "images", Meta: "from browser", Images: []string{src}}, "run", true).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	if !strings.Contains(html, `src="`+src+`"`) || !strings.Contains(html, "from browser") {
		t.Fatalf("rendered %s", html)
	}
}
