package codegraph

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestRevisionOfASubdirectoryChangesWhenADirtyFileIsEditedAgain(t *testing.T) {
	root := filepath.Join(testkit.GitRepo(t), "sub")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(content string) string {
		if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return Revision(t.Context(), root, nil, func(string) bool { return true })
	}
	before := write("first")
	if after := write("first and more"); after == before {
		t.Fatalf("revision stayed %q, want another one for the edited file", after)
	}
}
