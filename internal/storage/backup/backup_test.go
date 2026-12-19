package backup_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/backup"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/backup/filesystem"
)

const password = "correct horse battery staple"

// tree makes files with content that chunks into several blobs.
func tree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	big := make([]byte, 5<<20)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"a.txt":            []byte("hello\n"),
		"sub/b.txt":        bytes.Repeat([]byte("compress me "), 10000),
		"sub/deep/big.bin": big,
		"sub/empty":        nil,
	}
	if runtime.GOOS != "windows" {
		// Windows allows no quote in a name.
		files["quote\"name.txt"] = []byte("odd name\n")
	}
	for name, data := range files {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("a.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// under is where a restore into target puts path: below a folder for its
// drive on Windows, as restic does.
func under(target, path string) string {
	return filepath.Join(filepath.FromSlash(target), strings.Replace(filepath.FromSlash(path), ":", "", 1))
}

// files is how many files tree makes.
func files() uint {
	if runtime.GOOS == "windows" {
		return 4
	}
	return 5
}

// opened closes a repository when the test ends: Windows removes no folder
// with a file that is open.
func opened(t *testing.T, repo *backup.Repository, err error) *backup.Repository {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := repo.Close(); err != nil {
			t.Error(err)
		}
	})
	return repo
}

func same(t *testing.T, want, got string) { sameTo(t, want, got, time.Nanosecond) }

// sameTo compares times to a precision: SFTP keeps whole seconds.
func sameTo(t *testing.T, want, got string, precision time.Duration) {
	t.Helper()
	err := filepath.Walk(want, func(full string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(want, full)
		other := filepath.Join(got, rel)
		otherInfo, err := os.Lstat(other)
		if err != nil {
			t.Errorf("%s was not restored: %v", rel, err)
			return nil
		}
		if info.Mode() != otherInfo.Mode() {
			t.Errorf("%s has mode %v, want %v", rel, otherInfo.Mode(), info.Mode())
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			a, _ := os.Readlink(full)
			b, _ := os.Readlink(other)
			if a != b {
				t.Errorf("link %s points to %q, want %q", rel, b, a)
			}
		case info.Mode().IsRegular():
			a, _ := os.ReadFile(full)
			b, _ := os.ReadFile(other)
			if !bytes.Equal(a, b) {
				t.Errorf("%s differs after the restore", rel)
			}
			if !info.ModTime().Truncate(precision).Equal(otherInfo.ModTime()) {
				t.Errorf("%s has time %v, want %v", rel, otherInfo.ModTime(), info.ModTime())
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestABackupComesBackAsItWas(t *testing.T) {
	ctx := t.Context()
	src, repoDir := tree(t), filepath.ToSlash(t.TempDir())+"/repo"
	fsys := &filesystem.Local{}
	repo, err := backup.Init(ctx, fsys, repoDir, password)
	repo = opened(t, repo, err)
	first, err := repo.Backup(ctx, fsys, backup.Options{Paths: []string{filepath.ToSlash(src)}, Tags: []string{"test"}})
	if err != nil || len(first.Skipped) > 0 {
		t.Fatalf("backup: %v %v", err, first.Skipped)
	}
	again, err := repo.Backup(ctx, fsys, backup.Options{Paths: []string{filepath.ToSlash(src)}})
	if err != nil {
		t.Fatal(err)
	}
	if s := again.Snapshot.Summary; s.FilesUnmodified != files() || s.DataBlobs != 0 || again.Snapshot.Parent == nil || *again.Snapshot.Parent != first.Snapshot.ID {
		t.Fatalf("the second backup read again what had not changed: %+v", s)
	}
	if _, err := backup.Open(ctx, fsys, repoDir, "wrong"); err != backup.ErrPassword {
		t.Fatalf("a wrong password opened the repository: %v", err)
	}
	reopened, err := backup.Open(ctx, fsys, repoDir, password)
	reopened = opened(t, reopened, err)
	snap, err := reopened.FindSnapshot(ctx, "latest", "")
	if err != nil || snap.ID != again.Snapshot.ID {
		t.Fatalf("latest = %v, %v", snap.ID, err)
	}
	target := filepath.ToSlash(t.TempDir())
	if _, err := reopened.Restore(ctx, snap, fsys, backup.RestoreOptions{Target: target}); err != nil {
		t.Fatal(err)
	}
	same(t, src, under(target, src))
	if _, err := reopened.Restore(ctx, snap, fsys, backup.RestoreOptions{Target: target}); err == nil || !strings.Contains(err.Error(), "already there") {
		t.Fatalf("a restore over existing files went ahead: %v", err)
	}
	if problems, err := reopened.Check(ctx, true); err != nil || len(problems) > 0 {
		t.Fatalf("check: %v %v", problems, err)
	}
	entries, _, err := reopened.List(ctx, snap, src+"/sub", 100)
	if err != nil || len(entries) != 5 {
		t.Fatalf("list = %v, %v", entries, err)
	}
}

// restic is the real program, when it is there, to show that both read what
// the other writes.
func restic(t *testing.T) func(args ...string) string {
	run := resticOrSkip(t)
	if run == nil {
		t.Skip("restic is not installed; set RESTIC to its path")
	}
	return run
}

// resticOrSkip is nil without restic.
func resticOrSkip(t *testing.T) func(args ...string) string {
	binary := os.Getenv("RESTIC")
	if binary == "" {
		var err error
		if binary, err = exec.LookPath("restic"); err != nil {
			return nil
		}
	}
	return func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binary, append([]string{"--no-cache", "--quiet"}, args...)...)
		cmd.Env = os.Environ()
		if !slices.Contains(args, "--insecure-no-password") {
			cmd.Env = append(cmd.Env, "RESTIC_PASSWORD="+password)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("restic %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
}

func TestResticReadsWhatThisWrites(t *testing.T) {
	run := restic(t)
	ctx := t.Context()
	src, repoDir := tree(t), filepath.ToSlash(t.TempDir())+"/repo"
	fsys := &filesystem.Local{}
	repo, err := backup.Init(ctx, fsys, repoDir, password)
	repo = opened(t, repo, err)
	result, err := repo.Backup(ctx, fsys, backup.Options{Paths: []string{filepath.ToSlash(src)}})
	if err != nil {
		t.Fatal(err)
	}
	run("-r", repoDir, "check", "--read-data")
	target := t.TempDir()
	run("-r", repoDir, "restore", result.Snapshot.ID.String(), "--target", target)
	same(t, src, under(target, src))
	// restic finds nothing new in what was backed up here.
	var summary struct {
		FilesUnmodified int `json:"files_unmodified"`
		DataAdded       int `json:"data_added"`
	}
	out := run("-r", repoDir, "backup", "--json", src)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &summary); err != nil {
		t.Fatalf("restic said %s: %v", out, err)
	}
	if summary.DataAdded > 4096 {
		t.Errorf("restic added %d bytes to files that were backed up already; the chunks or trees differ", summary.DataAdded)
	}
}

func TestThisReadsWhatResticWrites(t *testing.T) {
	run := restic(t)
	ctx := t.Context()
	src, repoDir := tree(t), filepath.ToSlash(t.TempDir())+"/repo"
	run("-r", repoDir, "init")
	run("-r", repoDir, "backup", src)
	fsys := &filesystem.Local{}
	repo, err := backup.Open(ctx, fsys, repoDir, password)
	repo = opened(t, repo, err)
	snap, err := repo.FindSnapshot(ctx, "latest", "")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.ToSlash(t.TempDir())
	if _, err := repo.Restore(ctx, snap, fsys, backup.RestoreOptions{Target: target}); err != nil {
		t.Fatal(err)
	}
	same(t, src, under(target, src))
	if problems, err := repo.Check(ctx, true); err != nil || len(problems) > 0 {
		t.Fatalf("check: %v %v", problems, err)
	}
	result, err := repo.Backup(ctx, fsys, backup.Options{Paths: []string{filepath.ToSlash(src)}})
	if err != nil || result.Snapshot.Summary.DataBlobs != 0 {
		t.Fatalf("a backup after restic's added data: %v %+v", err, result.Snapshot.Summary)
	}
	run("-r", repoDir, "check", "--read-data")
}
