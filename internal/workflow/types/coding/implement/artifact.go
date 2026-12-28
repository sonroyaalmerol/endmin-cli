package implement

import (
	"errors"
	"io/fs"
	"math/rand/v2"
	"path/filepath"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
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

func randomID() string {
	const hex = "0123456789abcdef"
	var b [36]byte
	for i := range b {
		b[i] = hex[rand.IntN(16)]
	}
	b[14] = '4'
	b[19] = hex[8+rand.IntN(4)]
	for _, i := range []int{8, 13, 18, 23} {
		b[i] = '-'
	}
	return string(b[:])
}
