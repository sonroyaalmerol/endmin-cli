package codegraph

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestRevisionOfASubdirectoryChangesWhenADirtyFileIsEditedAgain(t *testing.T) {
	root := filepath.Join(testkit.GitRepo(t), "sub")
	must.OK(t, os.Mkdir(root, 0o700))
	write := func(content string) string {
		must.OK(t, os.WriteFile(filepath.Join(root, "notes.txt"), []byte(content), 0o600))
		return Revision(t.Context(), root, nil, func(string) bool { return true })
	}
	before := write("first")
	if after := write("first and more"); after == before {
		t.Fatalf("revision stayed %q, want another one for the edited file", after)
	}
}
