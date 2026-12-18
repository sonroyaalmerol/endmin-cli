package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestGitInitMakesAFolderARepositoryWithoutItsSecrets(t *testing.T) {
	testkit.RequireGit(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	root := t.TempDir()
	for name, text := range map[string]string{".env": "DB_PASSWORD=tr0ub4dor-3x\n", ".env.example": "DB_PASSWORD=\n", "a.txt": "one\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := newUndoFixtureIn(t, root)
	f.turn("say hello", func(call func(tool, args string)) {
		call(toolloop.WriteToolName, `{"path":"a.txt","content":"hello\n"}`)
	})
	f.command(CmdGitInit)
	question := f.desk.last(t, &f.desk.shown, "a Git repository?")
	if !strings.Contains(question, "say hello (1 file)") || !strings.Contains(question, "Initial files (3 files)") || !strings.Contains(question, "  .env — by its name") || strings.Contains(question, ".env.example —") {
		t.Fatalf("question = %s", question)
	}
	f.desk.last(t, &f.desk.notices, "git config --global user.name")
	f.idle()
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\tname = Ada\n\temail = ada@example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.command(CmdGitInit)
	if done := f.desk.last(t, &f.desk.notices, "is a Git repository now"); !strings.Contains(done, "3 commits") || !strings.Contains(done, "1 file that may hold secrets stayed out") {
		t.Fatalf("notice = %s", done)
	}
	f.idle()
	cmd := exec.Command("git", "log", "--all", "--name-only", "--format=%an %s")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if log := string(out); err != nil || strings.Contains(log+"\n", "\n.env\n") || !strings.Contains(log, "Ada say hello") || !strings.Contains(log, ".env.example") {
		t.Fatalf("log = %s, %v", out, err)
	}
	if f.read(".env") == "(none)" {
		t.Fatal(".env is gone")
	}
	if prompt := f.turn("and now", nil); !strings.Contains(prompt, "The user made the project a Git repository") {
		t.Fatalf("prompt = %q", prompt)
	}
	f.command(CmdGitInit)
	f.desk.last(t, &f.desk.notices, gitInitAlready)
}
