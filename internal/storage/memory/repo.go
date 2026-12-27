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

	"github.com/sonroyaalmerol/endmin-cli/internal/git"
)

const RepoIDLen = 16

func ResolveRepoID(ctx context.Context, cwd string) (RepoIdentity, error) {
	abs, err := canonicalDir(cwd)
	if err != nil {
		return RepoIdentity{}, err
	}
	common, err := git.Open(abs).CommonDir(ctx)
	if err != nil {
		return RepoIdentity{ID: identityID("dir:" + abs), CanonicalRoot: abs}, nil
	}
	return RepoIdentity{ID: identityID("git:" + resolveLinks(common)), CanonicalRoot: abs, IsGit: true}, nil
}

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

func resolveLinks(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(path)
}

func identityID(descriptor string) string {
	sum := sha256.Sum256([]byte(descriptor))
	return hex.EncodeToString(sum[:])[:RepoIDLen]
}
