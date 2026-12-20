package git

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v5/plumbing/object"
)

// TreeFiles lists paths in a commit below Dir, including paths deleted
// from the working tree. Names are relative to Dir on both backends.
func (g *Git) TreeFiles(ctx context.Context, rev string) ([]string, error) {
	if strings.HasPrefix(rev, "-") || strings.Contains(rev, ":") {
		return nil, fmt.Errorf("git: %q is not a revision", rev)
	}
	if g.cli {
		out, err := g.run(ctx, "ls-tree", "-r", "--name-only", "-z", rev, "--", ".")
		return split(out), err
	}
	repo, root, err := g.repo()
	if err != nil {
		return nil, err
	}
	tree, err := revisionTree(repo, rev)
	if err != nil {
		return nil, err
	}
	var paths []string
	err = tree.Files().ForEach(func(f *object.File) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := g.fromDir(root, f.Name)
		if filepath.IsLocal(name) {
			paths = append(paths, name)
		}
		return nil
	})
	return paths, err
}
