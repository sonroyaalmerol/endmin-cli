package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/gitx"
)

// RepoIDLen is the number of hex characters in a repository identity. 16 hex
// characters (64 bits) is short enough to read in a store key and wide enough
// that accidental collisions are not a practical concern.
const RepoIDLen = 16

// ResolveRepoID canonicalizes cwd and derives the repository identity memory is
// stored under. Symlinks are resolved first so two paths to one checkout agree.
// Inside a git work tree the identity is the git common directory, which means
// every worktree and subdirectory of a repository shares one memory; outside git
// it falls back to the cleaned absolute directory.
func ResolveRepoID(ctx context.Context, cwd string) (RepoIdentity, error) {
	abs, err := canonicalDir(cwd)
	if err != nil {
		return RepoIdentity{}, err
	}
	common, err := gitx.Open(abs).CommonDir(ctx)
	if err != nil {
		return RepoIdentity{ID: identityID("dir:" + abs), CanonicalRoot: abs}, nil
	}
	return RepoIdentity{ID: identityID("git:" + resolveLinks(common)), CanonicalRoot: abs, IsGit: true}, nil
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

// resolveLinks resolves symlinks so a linked checkout hashes identically to its
// target. A path that does not exist is returned cleaned.
func resolveLinks(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(path)
}

// identityID hashes a stable descriptor into the short store key.
func identityID(descriptor string) string {
	sum := sha256.Sum256([]byte(descriptor))
	return hex.EncodeToString(sum[:])[:RepoIDLen]
}
