package endmin

import (
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func TestDepsMountIsScopedToTheRun(t *testing.T) {
	agentDir := t.TempDir()
	store, err := workflow.Open(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	deps := Deps{Store: store}
	if deps.mount("") != nil {
		t.Fatal("a mount without a run id must be absent")
	}
	id := "run-abc123"
	other := "run-other1"
	for path, body := range map[string]string{
		filepath.Join(store.RunDir(id), "task.md"):         "alpha\n",
		filepath.Join(store.RunDir(other), "task.md"):      "omega\n",
		filepath.Join(store.RunDir(other), "cwd.txt"):      t.TempDir(),
		filepath.Join(store.Workspace(), "stages", "x.md"): "contract\n",
	} {
		if err := store.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mount := deps.mount(id)
	if mount == nil || mount.Prefix != store.RunDir(id) {
		t.Fatalf("mount = %+v, want the run directory %q", mount, store.RunDir(id))
	}
	data, err := fs.ReadFile(mount.FS, "task.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "alpha\n" {
		t.Fatalf("mounted task = %q", data)
	}
	for _, name := range []string{"../" + other + "/task.md", "../stages/x.md", "../../workflow-store.db"} {
		if _, err := fs.ReadFile(mount.FS, name); err == nil {
			t.Fatalf("the run mount served %q", name)
		}
	}
}
