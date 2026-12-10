package worker_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker"
)

func installSkill(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, "golang", "SKILL.md"), "---\nname: golang\ndescription: Go style and tests\n---\n# Go\nUse gofmt.\n")
	write(t, filepath.Join(root, "golang", "references", "x.md"), "line one\nline two\nline three\n")
	write(t, filepath.Join(root, "react", "SKILL.md"), "---\nname: react\ndescription: React components\n---\n")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("SNRY_MWP_SKILL_ROOTS", root)
	t.Setenv("SNRY_MWP_SKILLS", "")
	return root
}

func TestScoutSkillReadsInstalledSkills(t *testing.T) {
	installSkill(t)
	got, err := worker.ScoutSkill("golang", "", 0, 0)
	must(t, err)
	if !strings.HasPrefix(got, "golang/SKILL.md:1: ---\ngolang/SKILL.md:2: name: golang\n") {
		t.Fatalf("skill = %q", got)
	}
	if !strings.Contains(got, "golang/SKILL.md:6: Use gofmt.\n") {
		t.Fatalf("skill = %q", got)
	}

	nested, err := worker.ScoutSkill("golang", "references/x.md", 2, 1)
	must(t, err)
	if nested != "golang/references/x.md:2: line two" {
		t.Fatalf("nested = %q", nested)
	}

	explicit, err := worker.ScoutSkill("react", "SKILL.md", 1, 2)
	must(t, err)
	if explicit != "react/SKILL.md:1: ---\nreact/SKILL.md:2: name: react" {
		t.Fatalf("explicit = %q", explicit)
	}

	past, err := worker.ScoutSkill("golang", "references/x.md", 99, 1)
	must(t, err)
	if past != worker.NoLinesInRange {
		t.Fatalf("past the end = %q", past)
	}
}

func TestScoutSkillRejectsUnsafeInput(t *testing.T) {
	root := installSkill(t)
	outside := filepath.Join(t.TempDir(), "outside.md")
	write(t, outside, "secret\n")
	must(t, os.Symlink(outside, filepath.Join(root, "golang", "escape.md")))

	cases := []struct {
		name      string
		skill     string
		path      string
		allowlist string
		want      string
	}{
		{"unknown skill", "nope", "", "", worker.ErrScoutSkillName},
		{"blocked by the allowlist", "golang", "", "react", worker.ErrScoutSkillName},
		{"absolute path", "golang", "/etc/passwd", "", worker.ErrScoutSkillPath},
		{"parent path", "golang", "../react/SKILL.md", "", worker.ErrScoutSkillPath},
		{"hidden part", "golang", ".git/config.md", "", worker.ErrScoutSkillPath},
		{"empty part", "golang", "references//x.md", "", worker.ErrScoutSkillPath},
		{"source extension", "golang", "script.go", "", worker.ErrScoutSkillPath},
		{"no extension", "golang", "references/x", "", worker.ErrScoutSkillPath},
		{"secret part", "golang", "secrets/x.md", "", worker.ErrScoutSkillPath},
		{"symlink escape", "golang", "escape.md", "", worker.ErrScoutSkillPath},
		{"directory", "golang", "references", "", worker.ErrScoutSkillPath},
		{"missing reference", "golang", "references/missing.md", "", worker.ErrScoutSkillPath},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SNRY_MWP_SKILLS", tc.allowlist)
			got, err := worker.ScoutSkill(tc.skill, tc.path, 0, 0)
			if err == nil || err.Error() != tc.want || got != "" {
				t.Fatalf("ScoutSkill(%q, %q) = %q, %v; want %q", tc.skill, tc.path, got, err, tc.want)
			}
		})
	}

	t.Setenv("SNRY_MWP_SKILLS", "golang,react")
	if _, err := worker.ScoutSkill("golang", "", 0, 0); err != nil {
		t.Fatalf("an allowlisted skill must be readable: %v", err)
	}
}

func TestScoutSkillReadsLargeSkillFiles(t *testing.T) {
	root := installSkill(t)
	body := strings.Repeat("padding line\n", 200000)
	write(t, filepath.Join(root, "golang", "references", "big.md"), "---\nname: big\ndescription: big reference\n---\n"+body)
	t.Setenv("SNRY_MWP_SKILLS", "golang")
	got, err := worker.ScoutSkill("golang", "references/big.md", 1, 2)
	must(t, err)
	if got != "golang/references/big.md:1: ---\ngolang/references/big.md:2: name: big" {
		t.Fatalf("bounded read = %q", got)
	}
}

func TestScoutSkillDiscoversTheAgentDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SNRY_MWP_SKILL_ROOTS", "")
	t.Setenv("SNRY_MWP_SKILLS", "")
	agentDir := t.TempDir()
	write(t, filepath.Join(agentDir, "skills", "golang", "SKILL.md"), "---\nname: golang\ndescription: Go style\n---\nbody\n")
	t.Setenv("SNRY_AGY_DIR", agentDir)
	got, err := worker.ScoutSkill("golang", "", 1, 1)
	must(t, err)
	if got != "golang/SKILL.md:1: ---" {
		t.Fatalf("skill = %q", got)
	}
}
