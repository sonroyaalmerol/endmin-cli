package fspath_test

import (
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
)

func TestRel(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	tests := []struct {
		name string
		path string
		want string
		ok   bool
	}{
		{name: "root itself", path: root, want: "", ok: true},
		{name: "descendant", path: filepath.Join(root, "a", "b.go"), want: "a/b.go", ok: true},
		{name: "sibling", path: filepath.Join(root, "..", "sibling"), want: "", ok: false},
		{name: "parent", path: filepath.Join(root, ".."), want: "", ok: false},
		{name: "dot dot", path: "..", want: "", ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := fspath.Rel(root, tt.path)
			if got != tt.want || ok != tt.ok {
				t.Fatalf("Rel(%q, %q) = %q, %v, want %q, %v", root, tt.path, got, ok, tt.want, tt.ok)
			}
		})
	}
}
