package backup_test

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/backup"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/backup/filesystem"
)

// benchFiles writes 64 MiB in files that half compress, the shape of logs and
// databases.
func benchFiles(b *testing.B) string {
	b.Helper()
	dir := b.TempDir()
	noise := make([]byte, 1<<20)
	if _, err := rand.Read(noise); err != nil {
		b.Fatal(err)
	}
	for i := range 8 {
		data := make([]byte, 0, 8<<20)
		for len(data) < 8<<20 {
			data = append(data, noise[:256<<10]...)
			data = append(data, make([]byte, 256<<10)...)
			if _, err := rand.Read(noise); err != nil {
				b.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, string(rune('a'+i))), data, 0o600); err != nil {
			b.Fatal(err)
		}
	}
	return filepath.ToSlash(dir)
}

func BenchmarkBackupNew(b *testing.B) {
	src := benchFiles(b)
	fsys := &filesystem.Local{}
	b.SetBytes(64 << 20)
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		repo, err := backup.Init(b.Context(), fsys, filepath.ToSlash(b.TempDir())+"/repo", password)
		if err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if _, err := repo.Backup(b.Context(), fsys, backup.Options{Paths: []string{src}}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRestore(b *testing.B) {
	src := benchFiles(b)
	fsys := &filesystem.Local{}
	repo, err := backup.Init(b.Context(), fsys, filepath.ToSlash(b.TempDir())+"/repo", password)
	if err != nil {
		b.Fatal(err)
	}
	result, err := repo.Backup(b.Context(), fsys, backup.Options{Paths: []string{src}})
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(64 << 20)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := repo.Restore(b.Context(), result.Snapshot, fsys, backup.RestoreOptions{Target: filepath.ToSlash(b.TempDir())}); err != nil {
			b.Fatal(err)
		}
	}
}

// manyFiles writes 4000 small files in 80 folders, the shape of /etc or a
// web root.
func manyFiles(b *testing.B) string {
	b.Helper()
	dir := b.TempDir()
	data := make([]byte, 2048)
	for d := range 80 {
		folder := filepath.Join(dir, "d"+strconv.Itoa(d))
		if err := os.MkdirAll(folder, 0o755); err != nil {
			b.Fatal(err)
		}
		for f := range 50 {
			if _, err := rand.Read(data[:64]); err != nil {
				b.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(folder, "f"+strconv.Itoa(f)+".conf"), data, 0o644); err != nil {
				b.Fatal(err)
			}
		}
	}
	return filepath.ToSlash(dir)
}

func filledRepository(b *testing.B, src string, times int) (*backup.Repository, string) {
	b.Helper()
	fsys := &filesystem.Local{}
	root := filepath.ToSlash(b.TempDir()) + "/repo"
	repo, err := backup.Init(b.Context(), fsys, root, "")
	if err != nil {
		b.Fatal(err)
	}
	for range times {
		if _, err := repo.Backup(b.Context(), fsys, backup.Options{Paths: []string{src}}); err != nil {
			b.Fatal(err)
		}
	}
	return repo, root
}

func BenchmarkBackupUnchanged(b *testing.B) {
	src := manyFiles(b)
	repo, _ := filledRepository(b, src, 1)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := repo.Backup(b.Context(), &filesystem.Local{}, backup.Options{Paths: []string{src}}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkBackupManyFiles(b *testing.B) {
	src := manyFiles(b)
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		repo, err := backup.Init(b.Context(), &filesystem.Local{}, filepath.ToSlash(b.TempDir())+"/repo", "")
		if err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if _, err := repo.Backup(b.Context(), &filesystem.Local{}, backup.Options{Paths: []string{src}}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRestoreManyFiles(b *testing.B) {
	src := manyFiles(b)
	repo, _ := filledRepository(b, src, 1)
	snap, err := repo.FindSnapshot(b.Context(), "latest", "")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := repo.Restore(b.Context(), snap, &filesystem.Local{}, backup.RestoreOptions{Target: filepath.ToSlash(b.TempDir())}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkTidy(b *testing.B) {
	src := manyFiles(b)
	repo, _ := filledRepository(b, src, 20)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := repo.Tidy(b.Context(), backup.Policy{KeepAll: time.Hour}, time.Now()); err != nil {
			b.Fatal(err)
		}
	}
}
