package worker

import (
	"errors"
	"io/fs"
	"path/filepath"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func WriteWorkerArtifact(store workflow.Store, output, name, content string) (string, error) {
	path := filepath.Join(output, name+".md")
	err := store.CreateExclusive(path, []byte(content), 0o600)
	if err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		path = filepath.Join(output, name+"-"+randomID()+".md")
		if err := store.CreateExclusive(path, []byte(content), 0o600); err != nil {
			return "", err
		}
	}
	return path, nil
}
