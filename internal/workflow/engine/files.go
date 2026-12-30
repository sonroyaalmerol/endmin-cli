package engine

import (
	"errors"
	"io/fs"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/vfs"
)

// RunFiles are the files of the run that its stage may read, and the folder
// they are under.
func (e *Engine) RunFiles() (string, fs.FS) {
	marker, ok := e.LiveMarker()
	if !ok || e.store.FS == nil {
		return "", nil
	}
	return e.store.Workspace(), vfs.StageFiles{Store: e.store, Marker: marker}
}

// ContainsVirtual says whether a path is one of the store's.
func (e *Engine) ContainsVirtual(path string) bool { return vfs.Contains(e.store, path) }

// ReadVirtual reads a file of the store that the stage may read.
func (e *Engine) ReadVirtual(path string) ([]byte, error) {
	marker, ok := e.LiveMarker()
	if !ok {
		return nil, errors.New(ErrNoActiveStage)
	}
	return vfs.Read(e.store, e.host.Cwd(), marker, path)
}
