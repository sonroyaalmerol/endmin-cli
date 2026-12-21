package backups

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/backup"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/backup/filesystem"
)

func TestKeepJoinsACloseErrorToTheErrorThatStoppedIt(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "app.conf")
	if err := os.WriteFile(conf, []byte("port=80\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repoDir := filepath.Join(t.TempDir(), "backups")
	repo, err := backup.Init(t.Context(), &filesystem.Local{}, filepath.ToSlash(repoDir), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "index", strings.Repeat("0", 64)), []byte("not a sealed index"), 0o600); err != nil {
		t.Fatal(err)
	}
	closeErr := errors.New("the files could not be closed")
	keeper := NewKeeper(Deps{Default: repoDir})
	keeper.openFiles = func(context.Context, remote.Target, bool) (place, error) {
		return place{fs: &filesystem.Local{}, name: "this machine", close: func() error { return closeErr }}, nil
	}
	kept, err := keeper.Keep(t.Context(), remote.Target{}, remote.Sh, "echo y > '"+filepath.ToSlash(conf)+"'", "test", nil)
	if !errors.Is(err, closeErr) {
		t.Fatalf("Keep error = %v, want the close error %v joined to the backup failure", err, closeErr)
	}
	if len(kept.Skipped) != 0 {
		t.Fatalf("kept.Skipped = %v, want the close error only in the returned error", kept.Skipped)
	}
}

func TestKeepNotesACloseErrorOnASuccessfulBackup(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "app.conf")
	if err := os.WriteFile(conf, []byte("port=80\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	closeErr := errors.New("the files could not be closed")
	keeper := NewKeeper(Deps{Default: filepath.Join(t.TempDir(), "backups")})
	keeper.openFiles = func(context.Context, remote.Target, bool) (place, error) {
		return place{fs: &filesystem.Local{}, name: "this machine", close: func() error { return closeErr }}, nil
	}
	kept, err := keeper.Keep(t.Context(), remote.Target{}, remote.Sh, "echo y > '"+filepath.ToSlash(conf)+"'", "test", nil)
	if err != nil || kept.Snapshot == "" {
		t.Fatalf("Keep = %+v, %v; want a snapshot", kept, err)
	}
	if len(kept.Skipped) != 1 || kept.Skipped[0] != closeErr.Error() {
		t.Fatalf("kept.Skipped = %v, want only %q", kept.Skipped, closeErr.Error())
	}
}

func TestKeepHoldsTheKeeperLockWhileTheBackupRuns(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "app.conf")
	if err := os.WriteFile(conf, []byte("port=80\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keeper := NewKeeper(Deps{Default: filepath.Join(t.TempDir(), "backups")})
	held := false
	_, err := keeper.Keep(t.Context(), remote.Target{}, remote.Sh, "echo y > '"+filepath.ToSlash(conf)+"'", "test", func(string) {
		if keeper.mu.TryLock() {
			keeper.mu.Unlock()
			return
		}
		held = true
	})
	if err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Fatal("the backup ran without holding the keeper lock, so another Keep could use the repository at the same time")
	}
}
