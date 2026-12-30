package memory

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func TestRoomInAGroupLeavesOutWhatTheKernelGivesBack(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"memory.max": "1000\n", "memory.current": "900\n",
		"memory.stat": "anon 300\nfile 600\ninactive_file 400\nactive_file 200\n",
	} {
		must.OK(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
	}
	if left, limit, ok := groupRoom(dir); !ok || left != 700 || limit != 1000 {
		t.Fatalf("room = %d of %d, %v", left, limit, ok)
	}
	must.OK(t, os.WriteFile(filepath.Join(dir, "memory.max"), []byte("max\n"), 0o600))
	if _, _, ok := groupRoom(dir); ok {
		t.Fatal("a group without a limit has one")
	}
}

func TestThisProcessHasASizeAndRoom(t *testing.T) {
	if size := treeMemory(os.Getpid()); size < mebibyte {
		t.Fatalf("size = %d", size)
	}
	if free, total, ok := memoryRoom(); !ok || total == 0 || free > total {
		t.Fatalf("room = %d of %d, %v", free, total, ok)
	}
}

func BenchmarkMemoryRoom(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		memoryRoom()
	}
}
