package webui

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed static
var embeddedStatic embed.FS

const fontURLPrefix = "/static/fonts/"

var fontURLPattern = regexp.MustCompile(`url\((\s*)(?:"(` + regexp.QuoteMeta(fontURLPrefix) + `[^"]*)"|'(` + regexp.QuoteMeta(fontURLPrefix) + `[^']*)'|(` + regexp.QuoteMeta(fontURLPrefix) + `[^"')\s]*))(\s*)\)`)

type assetFile struct {
	data []byte
	etag string
	typ  string
}

type assets struct {
	version string
	files   map[string]*assetFile
}

func newAssets() (*assets, error) {
	sub, err := fs.Sub(embeddedStatic, "static")
	if err != nil {
		return nil, err
	}
	return buildAssets(sub)
}

func buildAssets(source fs.FS) (*assets, error) {
	names := make([]string, 0, 16)
	contents := map[string][]byte{}
	err := fs.WalkDir(source, ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		data, readErr := fs.ReadFile(source, name)
		if readErr != nil {
			return readErr
		}
		names = append(names, name)
		contents[name] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	hasher := sha256.New()
	for _, name := range names {
		if _, err := hasher.Write([]byte(name)); err != nil {
			return nil, err
		}
		if _, err := hasher.Write([]byte{0}); err != nil {
			return nil, err
		}
		if _, err := hasher.Write(contents[name]); err != nil {
			return nil, err
		}
	}
	version := hex.EncodeToString(hasher.Sum(nil))[:12]
	a := &assets{version: version, files: make(map[string]*assetFile, len(names))}
	for _, name := range names {
		data := contents[name]
		if name == "app.css" {
			data = versionFontURLs(data, version)
		}
		sum := sha256.Sum256(data)
		a.files[name] = &assetFile{
			data: data,
			etag: `"` + hex.EncodeToString(sum[:])[:16] + `"`,
			typ:  contentType(name),
		}
	}
	return a, nil
}

func versionFontURLs(data []byte, version string) []byte {
	return fontURLPattern.ReplaceAllFunc(data, func(match []byte) []byte {
		parts := fontURLPattern.FindSubmatch(match)
		if len(parts) != 6 {
			return match
		}
		target := ""
		quote := ""
		switch {
		case len(parts[2]) > 0:
			target, quote = string(parts[2]), `"`
		case len(parts[3]) > 0:
			target, quote = string(parts[3]), `'`
		default:
			target = string(parts[4])
		}
		if target == "" || strings.Contains(target, "?") {
			return match
		}
		return []byte("url(" + string(parts[1]) + quote + target + "?v=" + version + quote + string(parts[5]) + ")")
	})
}

func contentType(name string) string {
	if typ := mime.TypeByExtension(path.Ext(name)); typ != "" {
		return typ
	}
	switch path.Ext(name) {
	case ".woff2":
		return "font/woff2"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	}
	return "application/octet-stream"
}

func (a *assets) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" || strings.HasSuffix(name, "/") {
			http.NotFound(w, r)
			return
		}
		file, ok := a.files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("v") == a.version {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		w.Header().Set("ETag", file.etag)
		w.Header().Set("Content-Type", file.typ)
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(file.data))
	})
}

var defaultAssets = sync.OnceValues(newAssets)

func StaticHandler() http.Handler {
	a, err := defaultAssets()
	if err != nil {
		panic(err)
	}
	return http.StripPrefix("/static/", a.handler())
}

func AssetVersion() string {
	a, err := defaultAssets()
	if err != nil {
		panic(err)
	}
	return a.version
}
