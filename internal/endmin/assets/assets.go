package assets

import (
	"embed"
	"io/fs"
)

//go:embed workflows/endmin/CONTEXT.md workflows/endmin/stages workflows/endmin/workers adapters/agy/README.md adapters/agy/rules/endmin.md
var FS embed.FS

func Files() fs.FS {
	return FS
}
