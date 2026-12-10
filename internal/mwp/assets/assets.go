package assets

import (
	"embed"
	"io/fs"
)

//go:embed workflows/mwp/CONTEXT.md workflows/mwp/stages workflows/mwp/workers adapters/agy/README.md adapters/agy/rules/mwp.md
var FS embed.FS

func Files() fs.FS {
	return FS
}
