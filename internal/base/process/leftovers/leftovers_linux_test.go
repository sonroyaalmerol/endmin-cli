package leftovers_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

func TestACommandLeavesNothingRunningAfterItExits(t *testing.T) {
	dir := t.TempDir()
	script := "sleep 300 & echo $! > grouped; setsid sh -c 'echo $$ > detached; exec sleep 300' < /dev/null > /dev/null 2>&1 & sleep 0.3"
	result, err := process.RunCommand(t.Context(), dir, []string{"bash", "-c", script}, nil, time.Minute, 0)
	if err != nil || result.Code != 0 {
		t.Fatalf("run: %+v, %v", result, err)
	}
	for _, name := range []string{"grouped", "detached"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		must.OK(t, err)
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		must.OK(t, err)
		deadline := time.Now().Add(30 * time.Second)
		for process.Alive(pid) && !zombie(pid) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if process.Alive(pid) && !zombie(pid) {
			t.Errorf("the %s child %d still runs", name, pid)
		}
	}
}

func zombie(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	fields := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
	return len(fields) > 0 && fields[0] == "Z"
}
