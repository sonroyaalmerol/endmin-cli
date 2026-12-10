package workflow

import (
	"io/fs"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/assets"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/vfs"
)

const contractsRoot = "workflows/endmin"

func assetFS() fs.FS {
	return assets.Files()
}

func (s Store) seed() error {
	var entries []vfs.Entry
	err := fs.WalkDir(assetFS(), contractsRoot+"/workers", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(path, contractsRoot+"/")
		if _, statErr := s.FS.Stat(rel); statErr == nil {
			return nil
		}
		data, readErr := fs.ReadFile(assetFS(), path)
		if readErr != nil {
			return readErr
		}
		entries = append(entries, vfs.Entry{Path: rel, Data: data, Mode: 0o644})
		return nil
	})
	if err != nil || len(entries) == 0 {
		return err
	}
	return s.FS.WriteTree(entries)
}
