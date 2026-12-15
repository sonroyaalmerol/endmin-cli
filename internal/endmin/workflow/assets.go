package workflow

import (
	"embed"
	"io/fs"
)

//go:embed workflows/endmin/CONTEXT.md workflows/endmin/stages workflows/endmin/workers prompts/endmin.md
var AssetFS embed.FS

func AssetFiles() fs.FS {
	return AssetFS
}
