package backup_test

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/backup"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/backup/filesystem"
)

func TestTidyingFreesWhatNothingNeeds(t *testing.T) {
	ctx := t.Context()
	src, repoDir := t.TempDir(), filepath.ToSlash(t.TempDir())+"/repo"
	fsys := &filesystem.Local{}
	repo, err := backup.Init(ctx, fsys, repoDir, "")
	repo = opened(t, repo, err)
	var ids []backup.ID
	for range 4 {
		data := make([]byte, 3<<20)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "db.bin"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		result, err := repo.Backup(ctx, fsys, backup.Options{Paths: []string{filepath.ToSlash(src)}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, result.Snapshot.ID)
	}
	orphan := filepath.Join(repoDir, "data", "00", "0000112233445566778899aabbccddeeff00112233445566778899aabbccddee")
	if err := os.WriteFile(orphan, []byte("cut short"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := size(t, repoDir)
	done, err := repo.Tidy(ctx, backup.Policy{}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	snapshots, err := repo.Snapshots(ctx)
	if err != nil || len(snapshots) != 2 || snapshots[0].ID != ids[0] || snapshots[1].ID != ids[3] {
		t.Fatalf("left %v, %v; want the first and the newest", snapshots, err)
	}
	after := size(t, repoDir)
	if done.Forgotten != 2 || after > before/2+1<<20 {
		t.Fatalf("%s; the repository went from %d to %d bytes", done, before, after)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("a pack that no index names is still there: %v", err)
	}
	if problems, err := repo.Check(ctx, true); err != nil || len(problems) > 0 {
		t.Fatalf("check after tidying: %v %v", problems, err)
	}
	target := filepath.ToSlash(t.TempDir())
	if _, err := repo.Restore(ctx, snapshots[0], fsys, backup.RestoreOptions{Target: target}); err != nil {
		t.Fatal(err)
	}
	if run := resticOrSkip(t); run != nil {
		run("--insecure-no-password", "-r", repoDir, "check", "--read-data")
	}

	capped, err := repo.Tidy(ctx, backup.Policy{MaxBytes: 4 << 20}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if snapshots, _ := repo.Snapshots(ctx); len(snapshots) != 1 || snapshots[0].ID != ids[3] || capped.Kept > 4<<20 {
		t.Fatalf("over the size bound %s left %v; want only the newest", capped, snapshots)
	}
	if again, err := repo.Tidy(ctx, backup.Policy{}, time.Now()); err != nil || again.Forgotten+again.Packs+again.Repacked != 0 {
		t.Fatalf("a tidy repository was changed: %s, %v", again, err)
	}
}

func size(t *testing.T, dir string) (n int64) {
	t.Helper()
	err := filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			n += info.Size()
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}
