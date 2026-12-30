package external

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

func TestDriverCloseReturnsWhenOrphanHoldsStdout(t *testing.T) {
	t.Parallel()
	pidPath := filepath.Join(t.TempDir(), "orphan.pid")
	drv := newHelperDriver(t, map[string]string{helperOrphanSpawn: pidPath}, "", adapter.Deps{})
	var orphanPid int
	testkit.WaitFor(t, 5*time.Second, func() bool {
		data, err := os.ReadFile(pidPath)
		if err != nil {
			return false
		}
		pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
		if parseErr != nil {
			return false
		}
		orphanPid = pid
		return true
	}, "orphan holder pid file")
	t.Cleanup(func() { killIfAlive(t, orphanPid) })
	if desc := drv.Describe(); len(desc.Tools) != 1 {
		t.Fatalf("described tools = %+v; want the helper echo tool", desc.Tools)
	}
	closeDone := make(chan error, 1)
	go func() { closeDone <- drv.Close() }()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close error = %v; want nil", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Close did not return while an escaped descendant held stdout")
	}
}
