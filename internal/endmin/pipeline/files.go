package pipeline

import (
	"io/fs"
	"os"
	"path/filepath"
)

type Files interface {
	ReadFile(string) ([]byte, error)
	WriteFile(string, []byte, fs.FileMode) error
	Stat(string) (fs.FileInfo, error)
}

type OSFiles struct{}

func (OSFiles) ReadFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func (OSFiles) WriteFile(path string, data []byte, perm fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), runDirPerm); err != nil {
		return err
	}
	return writeAtomic(path, data, perm)
}

func (OSFiles) Stat(path string) (fs.FileInfo, error) {
	return os.Stat(path)
}
