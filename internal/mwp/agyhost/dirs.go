package agyhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker"
)

const (
	StateDirEnv   = "SNRY_MWP_AGY_DIR"
	ModelEnv      = "SNRY_MWP_AGY_MODEL"
	WorkspaceEnv  = "SNRY_MWP_AGY_WORKSPACE"
	xdgConfigEnv  = "XDG_CONFIG_HOME"
	piAgentDirEnv = "PI_CODING_AGENT_DIR"

	sessionsDirName = "sessions"
	sessionFileExt  = ".json"
	locksDirName    = "locks"
	lockFileExt     = ".lock"

	dirMode  os.FileMode = 0o700
	fileMode os.FileMode = 0o600

	gitProbeTimeout = 5 * time.Second
	gitProbeBuffer  = 4096

	RepoRootUnfinishedErr  = "git rev-parse --show-toplevel did not finish"
	RepoRootUnavailableFmt = "%v; using %s as the repo root"
)

var ErrNoStateDir = errors.New("cannot determine the agy state directory; set SNRY_MWP_AGY_DIR")

func StateDir(getenv func(string) string, home string) string {
	if getenv != nil {
		if dir := strings.TrimSpace(getenv(StateDirEnv)); dir != "" {
			return dir
		}
		if xdg := strings.TrimSpace(getenv(xdgConfigEnv)); xdg != "" {
			return filepath.Join(xdg, "snry-mwp", "agy")
		}
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "snry-mwp", "agy")
}

func PiAgentDir(getenv func(string) string, home string) string {
	if getenv != nil {
		if dir := strings.TrimSpace(getenv(piAgentDirEnv)); dir != "" {
			return dir
		}
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".pi", "agent")
}

func SessionsDir(stateDir string) string {
	return filepath.Join(stateDir, sessionsDirName)
}

func SessionPath(ctx context.Context, stateDir, cwd string, runner worker.Runner) string {
	root, err := RepoRoot(ctx, cwd, runner)
	if err != nil || root == "" {
		root = filepath.Clean(cwd)
	}
	return sessionPath(stateDir, root)
}

func sessionPath(stateDir, root string) string {
	return filepath.Join(SessionsDir(stateDir), SessionKey(root)+sessionFileExt)
}

func RepoRoot(ctx context.Context, cwd string, runner worker.Runner) (string, error) {
	if ctx == nil {
		return "", ErrNilContext
	}
	if cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		}
	}
	if runner == nil {
		runner = worker.ExecRunner{}
	}
	result, err := runner.Run(ctx, "git", []string{"rev-parse", "--show-toplevel"}, worker.RunOpts{Cwd: cwd, Timeout: gitProbeTimeout, MaxBuffer: gitProbeBuffer}, nil)
	if err != nil {
		return filepath.Clean(cwd), fmt.Errorf("%s: %w", RepoRootUnfinishedErr, err)
	}
	if result.Killed {
		return filepath.Clean(cwd), errors.New(RepoRootUnfinishedErr)
	}
	if top := strings.TrimSpace(result.Stdout); result.Code == 0 && top != "" {
		return top, nil
	}
	return filepath.Clean(cwd), nil
}

func SessionKey(root string) string {
	sum := sha256.Sum256([]byte(root))
	return hex.EncodeToString(sum[:16])
}
