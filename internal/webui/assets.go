package webui

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"sort"
	"strings"
)

//go:embed static
var embeddedStatic embed.FS

type assets struct {
	fs      fs.FS
	version string
}

func newAssets() (*assets, error) {
	sub, err := fs.Sub(embeddedStatic, "static")
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(sub, ".")
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	digest := sha256.New()
	for _, name := range names {
		data, readErr := fs.ReadFile(sub, name)
		if readErr != nil {
			return nil, readErr
		}
		digest.Write([]byte(name))
		digest.Write([]byte{0})
		digest.Write(data)
	}
	return &assets{fs: sub, version: hex.EncodeToString(digest.Sum(nil))[:12]}, nil
}

func (a *assets) handler() http.Handler {
	files := http.FileServerFS(a.fs)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		files.ServeHTTP(w, r)
	})
}
