// Package memory keeps commands and their build jobs within the memory that is left.
package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	memoryCheck = 50 * time.Millisecond
	// spareShare of the memory is kept free: a linker takes hundreds of
	// megabytes between two checks.
	spareShare = 10
	// jobMemory is what one build job may need: a large program's linker.
	jobMemory = 4 << 30
	// roomyMemory is where build tools do well with the jobs they choose.
	roomyMemory = 16 << 30
	mebibyte    = 1 << 20
)

// memoryGuard stops the largest command when the machine, or the container
// this runs in, is about to run out of memory. The kernel would otherwise end
// what it likes, which in a container can be everything, Endmin included.
type memoryGuard struct {
	room func() (free, total uint64, ok bool)
	size func(pid int) uint64

	mu      sync.Mutex
	watched map[*Watch]struct{}
	running bool
	wg      sync.WaitGroup
}

var guard = memoryGuard{room: memoryRoom, size: treeMemory}

// Watch is a command that is stopped before it uses up the memory.
type Watch struct {
	guard *memoryGuard
	pid   int
	kill  func() error
	note  atomic.Pointer[string]
}

// WatchMemory watches the started command pid, which kill ends, until Close.
func WatchMemory(pid int, kill func() error) *Watch { return guard.watch(pid, kill) }

// Note is what to tell about a command that was stopped, and "" for others.
func (w *Watch) Note() string {
	if note := w.note.Load(); note != nil {
		return *note
	}
	return ""
}

func (w *Watch) Close() {
	w.guard.mu.Lock()
	defer w.guard.mu.Unlock()
	delete(w.guard.watched, w)
}

func (g *memoryGuard) watch(pid int, kill func() error) *Watch {
	w := &Watch{guard: g, pid: pid, kill: kill}
	if _, _, ok := g.room(); !ok {
		return w
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.watched == nil {
		g.watched = map[*Watch]struct{}{}
	}
	g.watched[w] = struct{}{}
	if !g.running {
		g.running = true
		g.wg.Go(g.run)
	}
	return w
}

// run ends with the last command.
func (g *memoryGuard) run() {
	tick := time.NewTicker(memoryCheck)
	defer tick.Stop()
	for range tick.C {
		if !g.check() {
			return
		}
	}
}

func (g *memoryGuard) check() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.watched) == 0 {
		g.running = false
		return false
	}
	free, total, ok := g.room()
	spare := total / spareShare
	if !ok || free >= spare {
		return true
	}
	var largest *Watch
	most := spare // stopping a small command would not help
	for w := range g.watched {
		if w.note.Load() != nil {
			return true // its memory is still being freed
		}
		if size := g.size(w.pid); size > most {
			largest, most = w, size
		}
	}
	if largest == nil {
		return true
	}
	note := fmt.Sprintf("Endmin stopped this command: it used %d MB and only %d of %d MB were left, so it would have taken the whole session down. It did not finish; nothing it checks has passed. Do less at once: one package, or one test.", most/mebibyte, free/mebibyte, total/mebibyte)
	largest.note.Store(&note)
	if err := largest.kill(); err != nil {
		largest.note.Store(nil)
	}
	return true
}

// BuildJobs is env with build tools told to run no more jobs at once than the
// memory allows. What env already says about it stays.
func BuildJobs(env []string) []string {
	jobs := JobLimit()
	if jobs == 0 || jobs >= runtime.NumCPU() {
		return env
	}
	return withJobs(env, strconv.Itoa(jobs))
}

func JobLimit() int {
	_, total, ok := memoryRoom()
	if !ok || total >= roomyMemory {
		return 0
	}
	return max(1, int(total/jobMemory))
}

func withJobs(env []string, jobs string) []string {
	env = env[:len(env):len(env)]
	for _, name := range []string{"CARGO_BUILD_JOBS", "CMAKE_BUILD_PARALLEL_LEVEL"} {
		if _, set := LookupEnv(env, name); !set {
			env = append(env, name+"="+jobs)
		}
	}
	if HasGoParallel(env) {
		return env
	}
	return append(env, "GOFLAGS="+strings.TrimSpace(goFlags(env)+" -p="+jobs))
}

func HasGoParallel(env []string) bool {
	for _, flag := range strings.Fields(goFlags(env)) {
		if name := strings.TrimLeft(flag, "-"); name == "p" || strings.HasPrefix(name, "p=") {
			return true
		}
	}
	return false
}

func goFlags(env []string) string {
	if flags, set := LookupEnv(env, "GOFLAGS"); set {
		return flags
	}
	return savedGoFlags(env)
}

func LookupEnv(env []string, name string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return value, true
		}
	}
	return "", false
}

// savedGoFlags are those of go env -w, which a variable would hide.
func savedGoFlags(env []string) string {
	path, set := LookupEnv(env, "GOENV")
	if !set {
		dir, err := os.UserConfigDir()
		if err != nil {
			return ""
		}
		path = filepath.Join(dir, "go", "env")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	flags, _ := LookupEnv(strings.Split(strings.ReplaceAll(string(data), "\r", ""), "\n"), "GOFLAGS")
	return flags
}
