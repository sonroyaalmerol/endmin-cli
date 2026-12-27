package projectcheck

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEveryRunnerRefusalIsRecognized(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{"go.mod": "module m\n", "Cargo.toml": "[package]\n", "Makefile": "test:\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cases := map[string]Request{
		"no check for the runner":  {Kind: KindTest, Runner: "npm"},
		"several runners":          {Kind: KindTest},
		"packages outside Go":      {Kind: KindTest, Runner: "cargo", Race: true},
		"filter without a mapping": {Kind: KindTest, Runner: "make", Run: "One"},
	}
	for name, request := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := request.Argv(root)
			if err == nil || !IsWrongRunner(err.Error()) {
				t.Fatalf("Argv(%+v) error = %v, want a refusal of the runner", request, err)
			}
		})
	}
}

func TestAFlagAsATestNameIsNotAWrongRunner(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "Cargo.toml"), []byte("[package]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Request{Kind: KindTest, Runner: "cargo", Run: "-x"}.Argv(root)
	if err == nil || IsWrongRunner(err.Error()) {
		t.Fatalf("error = %v, want a refusal that does not blame the runner", err)
	}
}
