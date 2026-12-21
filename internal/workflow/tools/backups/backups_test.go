package backups_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/backup"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/backup/filesystem"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/backups"
)

type vault struct {
	typed  string
	values map[string]string
	asked  []string
}

func (v *vault) Ask(_ context.Context, name, purpose string) error {
	v.asked = append(v.asked, purpose)
	if _, ok := v.values[name]; !ok {
		v.values[name] = v.typed
	}
	return nil
}
func (v *vault) Value(name string) (string, bool) { value, ok := v.values[name]; return value, ok }
func (v *vault) Forget(name string)               { delete(v.values, name) }
func (v *vault) Redact(text string) string        { return text }

type approver struct {
	answer string
	levels []risk.Level
}

func (a *approver) HasUI() bool { return true }
func (a *approver) Select(ctx context.Context, _ string, options []string) (string, bool) {
	a.levels = append(a.levels, risk.Of(ctx))
	if a.answer == "" {
		return options[0], true
	}
	return a.answer, true
}

func call(t *testing.T, keeper *backups.Keeper, args map[string]any) (string, bool) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := backups.Tool(keeper).Run(t.Context(), raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return result.Text, result.IsError
}

func TestTheHarnessKeepsFilesWithoutAPasswordAndPutsThemBack(t *testing.T) {
	src := t.TempDir()
	conf := filepath.Join(src, "app.conf")
	if err := os.WriteFile(conf, []byte("port=80\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keys := &vault{values: map[string]string{}}
	asker := &approver{}
	repoDir := filepath.Join(t.TempDir(), "backups")
	keeper := backups.NewKeeper(backups.Deps{Vault: keys, Approver: asker, Default: repoDir})

	// Paths go into sh as forward slashes, which every system reads.
	command := "sed -i s/80/81/ '" + filepath.ToSlash(conf) + "' && echo x > '" + filepath.ToSlash(filepath.Join(src, "new.txt")) + "'"
	kept, err := keeper.Keep(t.Context(), remote.Target{}, remote.Sh, command, "test", nil)
	if err != nil || kept.Snapshot == "" || len(kept.Paths) != 1 || len(kept.Absent) != 1 {
		t.Fatalf("kept %+v, %v", kept, err)
	}
	if len(keys.asked) > 0 || len(asker.levels) > 0 {
		t.Fatalf("keeping files asked the user: %v %v", keys.asked, asker.levels)
	}
	if err := os.WriteFile(conf, []byte("port=81\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "new.txt"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := keeper.Restore(t.Context(), kept); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(conf); err != nil || string(got) != "port=80\n" {
		t.Fatalf("app.conf after the restore = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(src, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("the file the command made is still there: %v", err)
	}
	if nothing, err := keeper.Keep(t.Context(), remote.Target{}, remote.Sh, "systemctl restart nginx", "test", nil); err != nil || nothing.HasRollbackFiles() {
		t.Fatalf("a command that changes no file kept %+v, %v", nothing, err)
	}
	if text, failed := call(t, keeper, map[string]any{"action": "snapshots"}); failed || !strings.Contains(text, kept.Snapshot[:8]) {
		t.Fatalf("snapshots = %q", text)
	}
	out, err := exec.LookPath("restic")
	if binary := os.Getenv("RESTIC"); binary != "" {
		out, err = binary, nil
	}
	if err == nil {
		cmd := exec.Command(out, "--no-cache", "--insecure-no-password", "-r", repoDir, "check")
		if text, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("restic --insecure-no-password cannot read the repository: %v\n%s", err, text)
		}
	}
}

func TestAModeChangeOfAFolderKeepsOnlyItsModeNotWhatItHolds(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "big.db"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(folder)
	if err != nil {
		t.Fatal(err)
	}
	keeper := backups.NewKeeper(backups.Deps{Vault: &vault{values: map[string]string{}}, Approver: &approver{}, Default: filepath.Join(t.TempDir(), "backups")})
	at := filepath.ToSlash(folder)
	kept, err := keeper.Keep(t.Context(), remote.Target{}, remote.Sh, "mkdir -p '"+at+"' && chmod go= '"+at+"'", "test", nil)
	if err != nil || kept.Snapshot != "" || len(kept.Folders) != 1 || !kept.HasRollbackFiles() {
		t.Fatalf("kept %+v, %v", kept, err)
	}
	if err := os.Chmod(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := keeper.Restore(t.Context(), kept); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(folder); err != nil || info.Mode().Perm() != before.Mode().Perm() {
		t.Fatalf("mode after the restore = %v, %v", info.Mode(), err)
	}
	if deep, err := keeper.Keep(t.Context(), remote.Target{}, remote.Sh, "chmod -R go= '"+at+"'", "test", nil); err != nil || deep.Snapshot == "" {
		t.Fatalf("a recursive change did not keep what the folder holds: %+v, %v", deep, err)
	}
}

func TestTheToolRestoresWithTheUsersConsent(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "app.conf"), []byte("port=80\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	asker := &approver{}
	keeper := backups.NewKeeper(backups.Deps{Approver: asker, Default: filepath.Join(t.TempDir(), "backups")})
	if text, failed := call(t, keeper, map[string]any{"action": "backup", "paths": []string{src}}); failed || !strings.Contains(text, "1 files") {
		t.Fatalf("backup = %q", text)
	}
	if text, _ := call(t, keeper, map[string]any{"action": "ls", "path": src}); !strings.Contains(text, "app.conf") {
		t.Fatalf("ls = %q", text)
	}
	into := t.TempDir()
	if text, failed := call(t, keeper, map[string]any{"action": "restore", "into": into}); failed {
		t.Fatal(text)
	}
	if got, err := os.ReadFile(filepath.Join(into, strings.Replace(src, ":", "", 1), "app.conf")); err != nil || string(got) != "port=80\n" {
		t.Fatalf("restored %q, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(src, "app.conf"), []byte("broken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, failed := call(t, keeper, map[string]any{"action": "restore"}); failed {
		t.Fatal(text)
	}
	if got, err := os.ReadFile(filepath.Join(src, "app.conf")); err != nil || string(got) != "port=80\n" {
		t.Fatalf("put back %q, %v", got, err)
	}
	if len(asker.levels) != 2 || asker.levels[0] != risk.High || asker.levels[1] != risk.High {
		t.Fatalf("asked at %v, want high twice, and only for restores", asker.levels)
	}
	asker.answer = "No"
	if text, failed := call(t, keeper, map[string]any{"action": "restore"}); !failed || !strings.Contains(text, "did not approve") {
		t.Fatalf("a refused restore = %q", text)
	}
}

func TestARepositoryWithAPasswordIsOpenedWithTheOneTheUserTypes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "theirs")
	repo, err := backup.Init(t.Context(), &filesystem.Local{}, filepath.ToSlash(dir), "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Close(); err != nil {
		t.Fatal(err)
	}
	keys := &vault{typed: "wrong", values: map[string]string{}}
	keeper := backups.NewKeeper(backups.Deps{Vault: keys, Approver: &approver{}, Default: filepath.Join(t.TempDir(), "x"), Repository: func() string { return dir }})
	if text, failed := call(t, keeper, map[string]any{"action": "snapshots"}); !failed || !strings.Contains(text, "wrong 3 times") {
		t.Fatalf("a wrong password = %q", text)
	}
	keys.typed = "s3cret"
	if text, failed := call(t, keeper, map[string]any{"action": "snapshots"}); failed || text != "No snapshots." {
		t.Fatalf("the right password = %q", text)
	}
	if text, failed := call(t, keeper, map[string]any{"action": "snapshots", "repository": "relative/folder"}); !failed || !strings.Contains(text, "absolute") {
		t.Fatalf("a relative repository = %q", text)
	}
}

func TestKeepingFilesNeverLetsTheBackupsGrowWithoutEnd(t *testing.T) {
	src := t.TempDir()
	conf := filepath.Join(src, "app.conf")
	settings := map[string]string{backups.SettingKeepAll: "0s", backups.SettingKeepDaily: "0s"}
	keeper := backups.NewKeeper(backups.Deps{Default: filepath.Join(t.TempDir(), "backups"), Setting: func(key string) string { return settings[key] }})
	for i := range 5 {
		if err := os.WriteFile(conf, []byte(strings.Repeat("x", i+1)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := keeper.Keep(t.Context(), remote.Target{}, remote.Sh, "echo y > '"+filepath.ToSlash(conf)+"'", "test", nil); err != nil {
			t.Fatal(err)
		}
	}
	text, failed := call(t, keeper, map[string]any{"action": "snapshots"})
	if failed || strings.Count(text, "\n")+1 != 2 {
		t.Fatalf("snapshots after five changes = %q; want the first and the newest", text)
	}
}
