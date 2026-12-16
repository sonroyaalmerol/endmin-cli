package settings

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// AgyUpdate is what came of asking for agy to be installed or updated.
type AgyUpdate struct {
	Path          string
	Before, After string
	Installed     bool
	// Package is the system package agy came in, which only the package
	// manager may replace; Command is how, empty when it takes a human.
	Package string
	Command []string
	// Restart says agy was put where this process does not look for it.
	Restart bool
}

// agyQueryTimeout bounds asking agy or a package manager a question.
const agyQueryTimeout = 10 * time.Second

// UpdateNow installs agy when it is missing and updates it otherwise, because
// the user asked: neither the automatic options nor the time since the last
// attempt matter. agy that a package manager installed is left to that.
func (m *AgyInstallManager) UpdateNow(ctx context.Context, cfg AgyInstallConfig) (AgyUpdate, error) {
	mgr := m.withDefaults()
	// What goes wrong is returned, so the log would only repeat it, on a
	// terminal the UI draws on.
	logger := slog.New(slog.DiscardHandler)
	mgr.applyInstallBaseURL(cfg.InstallBaseURL, logger)
	path := cmp.Or(strings.TrimSpace(cfg.AgyPath), mgr.resolve(logger))
	if path != "" {
		out := AgyUpdate{Path: path, Before: mgr.agyVersion(ctx, path)}
		if out.Package, out.Command = mgr.packaged(ctx, path); out.Package != "" {
			return out, nil
		}
		err := mgr.lockedUpdate(ctx, cfg.AgentDir, path, logger)
		out.After = mgr.agyVersion(ctx, path)
		return out, err
	}
	if !mgr.supported() {
		return AgyUpdate{}, fmt.Errorf("agy has no installer for %s", mgr.GOOS)
	}
	release, err := lockAgentDir(cfg.AgentDir, logger)
	if err != nil {
		return AgyUpdate{}, err
	}
	defer release()
	result, err := mgr.installLocked(ctx, cfg.AgentDir, logger)
	if err != nil {
		return AgyUpdate{}, err
	}
	_, onPath := mgr.LookPath("agy")
	return AgyUpdate{Path: result.AgyPath, After: mgr.agyVersion(ctx, result.AgyPath), Installed: true, Restart: onPath != nil}, nil
}

// lockedUpdate runs agy's own updater, unless another process does.
func (m *AgyInstallManager) lockedUpdate(ctx context.Context, agentDir, path string, logger *slog.Logger) error {
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return err
	}
	unlock, err := basepkg.TryLockFile(filepath.Join(agentDir, LockFileName))
	if errors.Is(err, basepkg.ErrLocked) {
		return errors.New("another endmin is installing or updating agy right now")
	}
	if err != nil {
		return err
	}
	res, _, locked, _, err := m.runUpdate(ctx, path)
	err = errors.Join(err, unlock())
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return err
	case locked:
		return errors.New("agy is in use; close other sessions that run it and try again")
	case res.TimedOut:
		return fmt.Errorf("agy update did not finish within %s", m.UpdateTimeout)
	case res.Code != 0:
		return fmt.Errorf("agy update failed (exit %d): %s", res.Code, strings.TrimSpace(res.Stderr+"\n"+res.Stdout))
	}
	now := m.Now()
	saveUpdateState(statePath(agentDir), updateState{LastAttemptAt: now, LastSuccessAt: now}, logger)
	return nil
}

func (m *AgyInstallManager) agyVersion(ctx context.Context, path string) string {
	line, _, _ := strings.Cut(m.output(ctx, path, "--version"), "\n")
	return strings.TrimSpace(line)
}

// output is what a command prints when it works, and empty otherwise.
func (m *AgyInstallManager) output(ctx context.Context, argv ...string) string {
	res, err := m.RunCommand(ctx, "", argv, nil, agyQueryTimeout, 1<<16)
	if err != nil || res.Code != 0 || res.TimedOut {
		return ""
	}
	return strings.TrimSpace(res.Stdout)
}

func (m *AgyInstallManager) has(program string) bool {
	_, err := m.LookPath(program)
	return err == nil
}

// packaged is the package agy at path belongs to and the command that
// updates it; empty when no package manager knows the file.
func (m *AgyInstallManager) packaged(ctx context.Context, path string) (string, []string) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		real = path
	}
	if _, rest, ok := strings.Cut(filepath.ToSlash(real), "/Cellar/"); ok {
		name, _, _ := strings.Cut(rest, "/")
		return name, []string{"brew", "upgrade", name}
	}
	if _, rest, ok := strings.Cut(filepath.ToSlash(real), "/Caskroom/"); ok {
		name, _, _ := strings.Cut(rest, "/")
		return name, []string{"brew", "upgrade", "--cask", name}
	}
	if m.GOOS != "linux" {
		return "", nil
	}
	if strings.HasPrefix(real, "/nix/store/") {
		return filepath.Base(real), nil
	}
	if m.has("pacman") {
		if name := m.output(ctx, "pacman", "-Qoq", real); name != "" {
			// One that no repository has was built from the AUR, which only
			// a helper updates.
			if m.output(ctx, "pacman", "-Qmq", name) == "" {
				return name, []string{"sudo", "pacman", "-Syu", name}
			}
			for _, helper := range []string{"paru", "yay", "pikaur"} {
				if m.has(helper) {
					return name, []string{helper, "-Syu", name}
				}
			}
			return name, nil
		}
	}
	if m.has("dpkg") {
		if owner := m.output(ctx, "dpkg", "-S", real); owner != "" {
			name, _, _ := strings.Cut(owner, ":")
			return name, []string{"sudo", "sh", "-c", "apt-get update && apt-get install --only-upgrade " + shellWord(name)}
		}
	}
	if m.has("rpm") {
		if name := m.output(ctx, "rpm", "-qf", "--queryformat", "%{NAME}", real); name != "" {
			if m.has("dnf") {
				return name, []string{"sudo", "dnf", "upgrade", "--refresh", name}
			}
			return name, []string{"sudo", "zypper", "update", name}
		}
	}
	return "", nil
}

// shellWord keeps only what a package name may hold.
func shellWord(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("+-._", r) {
			return r
		}
		return -1
	}, name)
}

// AgyUpdateNow installs or updates the agy this configuration uses.
func (s *ConfigService) AgyUpdateNow(ctx context.Context) (AgyUpdate, error) {
	path, err := s.Store.String("agy.path")
	if err != nil {
		return AgyUpdate{}, err
	}
	base, err := s.Store.String("agy.install_base_url")
	if err != nil {
		return AgyUpdate{}, err
	}
	return NewAgyInstallManager().UpdateNow(ctx, AgyInstallConfig{AgentDir: s.AgentDir, AgyPath: path, InstallBaseURL: base})
}
