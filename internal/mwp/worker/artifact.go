package worker

import (
	"errors"
	"os"
	"path/filepath"
)

func WriteWorkerArtifact(output, name, content string) (string, error) {
	if err := os.MkdirAll(output, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(output, name+".md")
	if err := writeExclusive(path, content); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		path = filepath.Join(output, name+"-"+randomID()+".md")
		if err := writeExclusive(path, content); err != nil {
			return "", err
		}
	}
	return path, nil
}

func writeExclusive(path, content string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	chmodErr := file.Chmod(0o600)
	_, writeErr := file.WriteString(content)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if chmodErr != nil {
		return chmodErr
	}
	return closeErr
}
