package memory

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func testGuard(free *uint64, sizes map[int]uint64) *memoryGuard {
	// running keeps the ticker away: the test checks by hand.
	return &memoryGuard{
		room:    func() (uint64, uint64, bool) { return *free, 1000 * mebibyte, true },
		size:    func(pid int) uint64 { return sizes[pid] },
		running: true,
	}
}

func TestTheLargestCommandIsStoppedBeforeTheMemoryRunsOut(t *testing.T) {
	free := uint64(500 * mebibyte)
	g := testGuard(&free, map[int]uint64{1: 150 * mebibyte, 2: 700 * mebibyte})
	var stopped []int
	kill := func(pid int) func() error { return func() error { stopped = append(stopped, pid); return nil } }
	small, large := g.watch(1, kill(1)), g.watch(2, kill(2))
	g.check()
	if len(stopped) != 0 {
		t.Fatalf("stopped %v with half the memory free", stopped)
	}
	free = 50 * mebibyte
	g.check()
	g.check()
	if !slices.Equal(stopped, []int{2}) || small.Note() != "" || !strings.Contains(large.Note(), "used 700 MB and only 50 of 1000 MB") {
		t.Fatalf("stopped %v, notes %q and %q", stopped, small.Note(), large.Note())
	}
	large.Close()
	g.check()
	if !slices.Equal(stopped, []int{2, 1}) {
		t.Fatalf("stopped %v, want the next one once the first is gone", stopped)
	}
	small.Close()
	if g.check() {
		t.Fatal("the guard goes on without commands")
	}
}

func TestASmallCommandIsNotBlamedForFullMemory(t *testing.T) {
	free := uint64(0)
	g := testGuard(&free, map[int]uint64{1: 90 * mebibyte})
	w := g.watch(1, func() error { t.Fatal("stopped"); return nil })
	g.check()
	if w.Note() != "" {
		t.Fatal(w.Note())
	}
}

func TestBuildJobsKeepWhatIsSet(t *testing.T) {
	saved := filepath.Join(t.TempDir(), "env")
	must.OK(t, os.WriteFile(saved, []byte("GOFLAGS=-mod=mod\n"), 0o600))
	for _, c := range []struct{ env, want string }{
		{"GOENV=" + saved, "-mod=mod -p=1"},
		{"GOFLAGS=-race", "-race -p=1"},
		{"GOFLAGS=-p=3", "-p=3"},
		{"GOFLAGS=--p 3", "--p 3"},
	} {
		got := withJobs([]string{c.env, "CARGO_BUILD_JOBS=8"}, "1")
		flags, _ := LookupEnv(got, "GOFLAGS")
		cargo, _ := LookupEnv(got, "CARGO_BUILD_JOBS")
		if flags != c.want || cargo != "8" {
			t.Errorf("%s gives GOFLAGS %q and %s cargo jobs, want %q and 8", c.env, flags, cargo, c.want)
		}
	}
}
