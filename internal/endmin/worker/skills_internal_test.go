package worker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadSkillFileIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "SKILL.md")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(4 * skillFileLimit); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte("---\nname: big\ndescription: big skill\n---\n"), 0); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := readSkillFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != skillFileLimit {
		t.Fatalf("read %d bytes, want the %d byte cap", len(data), skillFileLimit)
	}
}
