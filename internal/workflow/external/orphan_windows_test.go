//go:build windows

package external

import (
	"os"
	"os/exec"
)

func spawnOrphanHolder(pidPath string) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	cmd := exec.Command(exe, "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), helperOrphanHoldEnv+"="+pidPath)
	cmd.Stdout = os.Stdout
	_ = cmd.Start()
}
