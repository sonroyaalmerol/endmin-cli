//go:build unix

package endpoint_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp/endpoint"
)

func TestListenFitsASocketPathIntoALongTemporaryDirectory(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), strings.Repeat("d", 80)))
	e, err := endpoint.Listen()
	must.OK(t, err)
	t.Cleanup(func() {
		if err := e.Listener.Close(); err != nil {
			t.Error(err)
		}
		if err := fileio.RemoveAll(filepath.Dir(e.Path)); err != nil {
			t.Error(err)
		}
	})
	if len(e.Path) > 103 {
		t.Fatalf("%s has %d bytes", e.Path, len(e.Path))
	}
}
