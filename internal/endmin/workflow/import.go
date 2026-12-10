package workflow

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/assets"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/vfs"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflowdb"
)

const (
	metaBucket    = "meta"
	importKey     = "import:v1"
	contractsRoot = "workflows/endmin"
)

func assetFS() fs.FS {
	return assets.Files()
}

func (s Store) seed() error {
	if err := s.seedContracts(); err != nil {
		return err
	}
	return s.importLegacy()
}

func (s Store) seedContracts() error {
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

func (s Store) importLegacy() error {
	imported, err := s.imported()
	if err != nil || imported {
		return err
	}
	root := s.Workspace()
	info, err := os.Stat(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if !info.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case name == "stages":
			continue
		case entry.IsDir() && name == "runs":
			if err := s.importRuns(filepath.Join(root, name)); err != nil {
				return err
			}
		case entry.IsDir() && name == "workers":
			if err := s.importDir(filepath.Join(root, name)); err != nil {
				return err
			}
		case entry.IsDir():
			continue
		case entry.Type().IsRegular():
			if err := s.importFile(filepath.Join(root, name)); err != nil {
				return err
			}
		}
	}
	return s.db.Update(func(tx *workflowdb.Tx) error {
		return tx.Put(metaBucket, importKey, []byte("1"))
	})
}

func (s Store) imported() (bool, error) {
	var found bool
	err := s.db.View(func(tx *workflowdb.Tx) error {
		_, found = tx.Get(metaBucket, importKey)
		return nil
	})
	return found, err
}

func (s Store) importRuns(runs string) error {
	entries, err := os.ReadDir(runs)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if err := s.importDir(filepath.Join(runs, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func (s Store) importFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return s.FS.WriteTree([]vfs.Entry{{Path: path, Data: data, Mode: info.Mode().Perm(), MTime: info.ModTime()}})
}

func (s Store) importDir(dir string) error {
	var files []vfs.Entry
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return infoErr
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		files = append(files, vfs.Entry{Path: path, Data: data, Mode: info.Mode().Perm(), MTime: info.ModTime()})
		return nil
	})
	if err != nil || len(files) == 0 {
		return err
	}
	return s.FS.WriteTree(files)
}
