package worker

import (
	"os"
	"path/filepath"
	"strings"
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

type stubSkillSource struct {
	roots     []string
	allowlist []string
}

func (s stubSkillSource) SkillRoots() []string { return s.roots }

func (s stubSkillSource) SkillAllowlist() []string { return s.allowlist }

func writeSkill(t *testing.T, root, name, body string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestScoutSkillWithUsesTheSource(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, root, "golang", "---\nname: golang\ndescription: Go style\n---\n# Go\n")
	other := t.TempDir()
	writeSkill(t, other, "react", "---\nname: react\ndescription: React\n---\n")
	t.Setenv(skillRootsEnv, other)
	t.Setenv(skillAllowlistEnv, "react")

	source := stubSkillSource{roots: []string{root}, allowlist: []string{"golang"}}
	got, err := ScoutSkillWith(source, "golang", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "golang/SKILL.md:1: ---") {
		t.Fatalf("skill = %q", got)
	}
	if _, err := ScoutSkillWith(source, "react", "", 0, 0); err == nil || err.Error() != ErrScoutSkillName {
		t.Fatalf("err = %v, want the source allowlist rejection", err)
	}
	if _, err := ScoutSkillWith(stubSkillSource{roots: []string{other}}, "golang", "", 0, 0); err == nil || err.Error() != ErrScoutSkillName {
		t.Fatalf("err = %v, want the source roots to be used", err)
	}
	if _, err := ScoutSkill("golang", "", 0, 0); err == nil || err.Error() != ErrScoutSkillName {
		t.Fatalf("env roots err = %v, want no skill", err)
	}
	if _, err := ScoutSkill("react", "", 0, 0); err != nil {
		t.Fatalf("env allowlist err = %v, want react", err)
	}
}
