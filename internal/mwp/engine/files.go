package engine

import (
	"io/fs"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/workflow"
)

type storeFiles struct {
	store workflow.Store
}

func (f storeFiles) ReadFile(path string) ([]byte, error) {
	return f.store.ReadFile(path)
}

func (f storeFiles) WriteFile(path string, data []byte, perm fs.FileMode) error {
	return f.store.WriteFile(path, data, perm)
}

func (f storeFiles) Stat(path string) (fs.FileInfo, error) {
	return f.store.Stat(path)
}

func (e *Engine) files() storeFiles {
	return storeFiles{store: e.store}
}

func (e *Engine) Close() error {
	return e.store.Close()
}
