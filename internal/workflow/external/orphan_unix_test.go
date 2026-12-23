//go:build unix

package external

import (
	"os"
	"os/exec"
	"syscall"
)

func spawnOrphanHolder(pidPath string) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	cmd := exec.Command(exe, "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), helperOrphanHoldEnv+"="+pidPath)
	cmd.Stdout = os.Stdout
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	_ = cmd.Start()
}
