package llm

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type lateCancelContext struct {
	context.Context
	calls int
}

func (c *lateCancelContext) Err() error {
	c.calls++
	if c.calls == 1 {
		return nil
	}
	return context.Canceled
}

func TestSearchToolsReturnWalkErrors(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := workspace{root: root}
	tests := []struct {
		name string
		args string
	}{
		{name: GlobFilesToolName, args: `{"pattern":"*.txt"}`},
		{name: GrepSearchToolName, args: `{"pattern":"alpha"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &lateCancelContext{Context: context.Background()}
			if _, err := toolFor(t, w, tt.name).Run(ctx, json.RawMessage(tt.args)); !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want context.Canceled", err)
			}
		})
	}
}
