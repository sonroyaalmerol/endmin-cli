package process

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestACommandLeavesNothingRunningAfterItExits(t *testing.T) {
	dir := t.TempDir()
	script := "sleep 300 & echo $! > grouped; setsid sh -c 'echo $$ > detached; exec sleep 300' < /dev/null > /dev/null 2>&1 & sleep 0.3"
	result, err := RunCommand(t.Context(), dir, []string{"bash", "-c", script}, nil, time.Minute, 0)
	if err != nil || result.Code != 0 {
		t.Fatalf("run: %+v, %v", result, err)
	}
	for _, name := range []string{"grouped", "detached"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(30 * time.Second)
		for Alive(pid) && !zombie(pid) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if Alive(pid) && !zombie(pid) {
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
