package engine

import (
	"errors"
	"io/fs"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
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

func (e *Engine) ContainsVirtual(path string) bool {
	if e.store.FS == nil {
		return false
	}
	return e.store.FS.Contains(path)
}

func (e *Engine) ReadVirtual(path string) ([]byte, error) {
	marker, ok := e.liveMarker()
	if !ok {
		return nil, errors.New(ErrNoActiveStage)
	}
	cwd := e.host.Cwd()
	if problem := e.store.VirtualReadProblem(cwd, marker, path); problem != "" {
		return nil, errors.New(e.runRefusal(marker, problem))
	}
	target := workflow.ResolveInput(cwd, strings.TrimPrefix(strings.TrimSpace(path), "@"))
	return e.store.ReadFile(target)
}

func (e *Engine) Close() error {
	return e.store.Close()
}
