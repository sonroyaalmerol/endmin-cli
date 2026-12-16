package backup_test

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/backup"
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
	fsys := &backup.Local{}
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
	fsys := &backup.Local{}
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
