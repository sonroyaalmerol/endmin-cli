package core

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/requests"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestGitInitMakesAFolderARepositoryWithoutItsSecrets(t *testing.T) {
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
	subjects, files := everyCommit(t, root)
	if files[".env"] || !files[".env.example"] || !slices.Contains(subjects, "Ada say hello") {
		t.Fatalf("commits = %q with files %v, want Ada say hello and .env.example without .env", subjects, files)
	}
	if f.read(".env") == "(none)" {
		t.Fatal(".env is gone")
	}
	if prompt := f.turn("and now", nil); !strings.Contains(prompt, "The user made the project a Git repository") {
		t.Fatalf("prompt = %q", prompt)
	}
	f.command(CmdGitInit)
	f.desk.last(t, &f.desk.notices, requests.GitInitAlready)
}

func everyCommit(t *testing.T, root string) (subjects []string, files map[string]bool) {
	t.Helper()
	log, err := testkit.GitOpen(t, root).Log(&gogit.LogOptions{All: true})
	if err != nil {
		t.Fatal(err)
	}
	files = map[string]bool{}
	err = log.ForEach(func(c *object.Commit) error {
		subject, _, _ := strings.Cut(c.Message, "\n")
		subjects = append(subjects, c.Author.Name+" "+subject)
		committed, err := c.Files()
		if err != nil {
			return err
		}
		return committed.ForEach(func(f *object.File) error {
			files[f.Name] = true
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return subjects, files
}
