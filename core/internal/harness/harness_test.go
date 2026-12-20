package harness

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHarnessRejectsBadConfig(t *testing.T) {
	for _, raw := range []string{`{"sandbx":"workspace-write"}`, `{"hooks":{"pre":[]}}`, `{"hooks":{"PreToolUse":[["./untrusted"]]}}`, `{"mcpServers":[{"command":"test"}]}`, `null`, `{}{}`} {
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(path); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
