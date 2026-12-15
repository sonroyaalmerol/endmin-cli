package spec

import (
	"io/fs"
	"os"
	"path/filepath"
)

type StageFiles interface {
	ReadFile(string) ([]byte, error)
	WriteFile(string, []byte, fs.FileMode) error
	Stat(string) (fs.FileInfo, error)
}

type OSStageFiles struct{}

func (OSStageFiles) ReadFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func (OSStageFiles) WriteFile(path string, data []byte, perm fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), runDirPerm); err != nil {
		return err
	}
	return writeAtomic(path, data, perm)
}

func (OSStageFiles) Stat(path string) (fs.FileInfo, error) {
	return os.Stat(path)
}
