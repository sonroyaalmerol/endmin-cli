package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strings"
)

// RepoIDLen is the number of hex characters in a repository identity. 16 hex
// characters (64 bits) is short enough to read in a store key and wide enough
// that accidental collisions are not a practical concern.
const RepoIDLen = 16

// gitRunner runs git for one directory and returns its trimmed stdout. It is a
// seam so the older-git fallback is testable without an old git binary.
type gitRunner func(dir string, args ...string) (string, error)

// ResolveRepoID canonicalizes cwd and derives the repository identity memory is
// stored under. Symlinks are resolved first so two paths to one checkout agree.
// Inside a git work tree the identity is the git common directory, which means
// every worktree and subdirectory of a repository shares one memory; outside git
// it falls back to the cleaned absolute directory.
func ResolveRepoID(cwd string) (RepoIdentity, error) {
	return resolveRepoID(cwd, runGit)
}

func resolveRepoID(cwd string, run gitRunner) (RepoIdentity, error) {
	abs, err := canonicalDir(cwd)
	if err != nil {
		return RepoIdentity{}, err
	}
	common, ok := gitCommonDir(abs, run)
	if !ok {
		return RepoIdentity{ID: identityID("dir:" + abs), CanonicalRoot: abs}, nil
	}
	return RepoIdentity{ID: identityID("git:" + common), CanonicalRoot: abs, IsGit: true}, nil
}

// canonicalDir makes cwd absolute, clean and symlink-free. A path that does not
// exist yet is cleaned lexically instead of failing, because memory for a
// directory must still resolve before its first build creates subdirectories.
func canonicalDir(cwd string) (string, error) {
	trimmed := strings.TrimSpace(cwd)
	if trimmed == "" {
		current, err := filepath.Abs(".")
		if err != nil {
			return "", err
		}
		trimmed = current
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("memory: resolve %q: %w", cwd, err)
	}
	abs = filepath.Clean(abs)
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("memory: resolve %q: %w", cwd, err)
		}
		return abs, nil
	}
	return filepath.Clean(resolved), nil
}

// gitCommonDir asks git for the common directory of the work tree holding dir.
// The absolute form needs git 2.31 or newer; when it is rejected the relative
// form is resolved against dir by hand.
func gitCommonDir(dir string, run gitRunner) (string, bool) {
	if run == nil {
		return "", false
	}
	if out, err := run(dir, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil {
		if cleaned := cleanCommonDir(out); cleaned != "" && filepath.IsAbs(cleaned) {
			return resolveLinks(cleaned), true
		}
	}
	out, err := run(dir, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", false
	}
	cleaned := cleanCommonDir(out)
	if cleaned == "" {
		return "", false
	}
	if !filepath.IsAbs(cleaned) {
		cleaned = filepath.Join(dir, cleaned)
	}
	return resolveLinks(cleaned), true
}

// resolveLinks resolves symlinks so a linked checkout hashes identically to its
// target. A path that does not exist is returned cleaned.
func resolveLinks(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(path)
}

// cleanCommonDir trims git's output and resolves symlinks. A relative answer
// stays relative to the caller's directory; turning it absolute here would
// anchor it to the process working directory instead.
func cleanCommonDir(out string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	line = strings.TrimSpace(line)
	if line == "" {
		return ""
	}
	// Symlinked checkouts must hash identically, so resolve the link when the
	// path exists.
	if resolved, err := filepath.EvalSymlinks(line); err == nil {
		line = resolved
	}
	return filepath.Clean(line)
}

func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(cmd.Environ(), "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// identityID hashes a stable descriptor into the short store key.
func identityID(descriptor string) string {
	sum := sha256.Sum256([]byte(descriptor))
	return hex.EncodeToString(sum[:])[:RepoIDLen]
}
