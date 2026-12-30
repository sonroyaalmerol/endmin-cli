package harness

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func TestHarnessRejectsBadConfig(t *testing.T) {
	for _, raw := range []string{`{"sandbx":"workspace-write"}`, `{"hooks":{"pre":[]}}`, `{"hooks":{"PreToolUse":[["./untrusted"]]}}`, `{"mcpServers":[{"command":"test"}]}`, `null`, `{}{}`} {
		path := filepath.Join(t.TempDir(), "config.json")
		must.OK(t, os.WriteFile(path, []byte(raw), 0600))
		if _, err := Read(path); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
