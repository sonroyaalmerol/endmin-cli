// Package changes tells which files of a project changed between two looks
// at it, committed or not, such as while a called workflow ran.
package changes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/git"
)

// Snapshot is a look at a project: its commit, and what each of its
// uncommitted files held.
type Snapshot struct {
	Head   string            `json:"head"`
	Prints map[string]string `json:"prints"`
}

// Take looks at the project in dir.
func Take(ctx context.Context, dir string) (Snapshot, error) {
	repo := git.Open(dir)
	head, err := repo.Head(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	prints, err := Uncommitted(ctx, dir)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Head: head, Prints: prints}, nil
}

// Uncommitted is what each uncommitted file of the project in dir holds. The
// bytecode that running Python leaves in untracked files is no change.
func Uncommitted(ctx context.Context, dir string) (map[string]string, error) {
	entries, err := git.Open(dir).Status(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(entries))
	for _, entry := range entries {
		if entry.X == '?' && bytecode(entry.Path) {
			continue
		}
		for _, path := range entry.Paths() {
			out[path] = Print(dir, path)
		}
	}
	return out, nil
}

func bytecode(file string) bool {
	return slices.Contains(strings.Split(file, "/"), "__pycache__")
}

// Print is what a file of the project holds, or "-" for none.
func Print(dir, file string) string {
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(file)))
	if err != nil {
		return "-"
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Since is the files that changed in dir after before was taken, whether
// they were committed since or not.
func Since(ctx context.Context, dir string, before Snapshot) ([]string, error) {
	now, err := Uncommitted(ctx, dir)
	if err != nil {
		return nil, err
	}
	candidates := map[string]bool{}
	for file := range now {
		candidates[file] = true
	}
	for file := range before.Prints {
		candidates[file] = true
	}
	if before.Head != "" {
		stats, err := git.Open(dir).DiffStat(ctx, git.DiffOptions{From: before.Head})
		if err != nil {
			return nil, err
		}
		for _, stat := range stats {
			candidates[stat.Path] = true
		}
	}
	var changed []string
	for file := range candidates {
		was, dirty := before.Prints[file]
		if !dirty || Print(dir, file) != was {
			changed = append(changed, file)
		}
	}
	slices.Sort(changed)
	return changed, nil
}
