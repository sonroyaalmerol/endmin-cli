package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
)

// RestoreOptions say what to restore where.
type RestoreOptions struct {
	// Target is the folder that the snapshot's paths are put under.
	Target string
	// Include is a path in the snapshot; empty restores all of it.
	Include string
	// Overwrite replaces files that are there; without it, they stop the
	// restore before anything is written.
	Overwrite bool
	Progress  func(string)
}

// Restored is what a restore wrote.
type Restored struct {
	Files, Dirs, Links int
	Bytes              uint64
	// Problems are what could not be set, such as owners.
	Problems []string
}

type restorer struct {
	blobs blobReader
	repo  *Repository
	dst   FS
	opts  RestoreOptions
	done  Restored
	clash []string
}

// Restore writes a snapshot, or a part of it, onto dst.
func (r *Repository) Restore(ctx context.Context, snap Snapshot, dst FS, opts RestoreOptions) (Restored, error) {
	if snap.Tree == nil {
		return Restored{}, errors.New("the snapshot has no tree")
	}
	if strings.TrimSpace(opts.Target) == "" {
		return Restored{}, errors.New("name the folder to restore into")
	}
	opts.Target = path.Clean(strings.ReplaceAll(opts.Target, `\`, "/"))
	opts.Include = strings.TrimSuffix(path.Clean("/"+strings.ReplaceAll(strings.Replace(opts.Include, ":", "", 1), `\`, "/")), "/")
	if err := r.loadIndex(ctx); err != nil {
		return Restored{}, err
	}
	rs := &restorer{repo: r, dst: dst, opts: opts, blobs: blobReader{repo: r}}
	defer func() {
		if err := rs.blobs.close(); err != nil {
			rs.done.Problems = append(rs.done.Problems, err.Error())
		}
	}()
	if !opts.Overwrite {
		if err := rs.walk(ctx, *snap.Tree, "", true); err != nil {
			return Restored{}, err
		}
		if len(rs.clash) > 0 {
			return Restored{}, fmt.Errorf("%d files are already there, such as %s; nothing was written. Restore into an empty folder, or overwrite them", len(rs.clash), strings.Join(rs.clash[:min(3, len(rs.clash))], ", "))
		}
	}
	if err := dst.MkdirAll(opts.Target); err != nil {
		return Restored{}, err
	}
	err := rs.walk(ctx, *snap.Tree, "", false)
	return rs.done, err
}

// wanted says whether a path is, or leads to, what is to be restored.
func (rs *restorer) wanted(at string) bool {
	include := rs.opts.Include
	return include == "" || include == "/" || at == include || strings.HasPrefix(at, include+"/") || strings.HasPrefix(include, at+"/")
}

func (rs *restorer) walk(ctx context.Context, tree ID, at string, dry bool) error {
	nodes, err := rs.repo.loadTree(tree)
	if err != nil {
		return err
	}
	for _, node := range nodes {
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.ContainsAny(node.Name, "/\\") || node.Name == ".." || node.Name == "." || node.Name == "" {
			return fmt.Errorf("the snapshot holds a name that would leave the folder: %q", node.Name)
		}
		inside := at + "/" + node.Name
		if !rs.wanted(inside) {
			continue
		}
		target := path.Join(rs.opts.Target, inside)
		if dry {
			if node.Type != nodeDir {
				if _, err := rs.dst.Lstat(target); err == nil {
					rs.clash = append(rs.clash, target)
				}
			}
			if node.Type == nodeDir && node.Subtree != nil {
				if err := rs.walk(ctx, *node.Subtree, inside, true); err != nil {
					return err
				}
			}
			continue
		}
		if err := rs.restore(ctx, node, inside, target); err != nil {
			return err
		}
	}
	return nil
}

func (rs *restorer) restore(ctx context.Context, node Node, inside, target string) error {
	switch node.Type {
	case nodeDir:
		if err := rs.dst.MkdirAll(target); err != nil {
			return err
		}
		if node.Subtree != nil {
			if err := rs.walk(ctx, *node.Subtree, inside, false); err != nil {
				return err
			}
		}
		rs.done.Dirs++
	case nodeSymlink:
		if rs.opts.Overwrite {
			if err := rs.dst.Remove(target); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if err := rs.dst.Symlink(node.LinkTarget, target); err != nil {
			return err
		}
		rs.done.Links++
		return nil
	case nodeFile:
		if err := rs.file(node, target); err != nil {
			return err
		}
		rs.done.Files++
		if rs.opts.Progress != nil && rs.done.Files%200 == 0 {
			rs.opts.Progress(fmt.Sprintf("%d files, %s", rs.done.Files, Size(rs.done.Bytes)))
		}
	default:
		return nil
	}
	rs.attributes(node, target)
	return nil
}

func (rs *restorer) file(node Node, target string) error {
	if err := rs.dst.MkdirAll(path.Dir(target)); err != nil {
		return err
	}
	out, err := rs.dst.Create(target)
	if err != nil {
		return err
	}
	for _, id := range node.Content {
		data, err := rs.blobs.load(id)
		if err != nil {
			return errors.Join(fmt.Errorf("%s: %w", target, err), out.Close())
		}
		if _, err := out.Write(data); err != nil {
			return errors.Join(err, out.Close())
		}
		rs.done.Bytes += uint64(len(data))
	}
	return out.Close()
}

// attributes puts back mode, owner and times; what fails is noted, as a user
// who is not root cannot give files away.
func (rs *restorer) attributes(node Node, target string) {
	note := func(err error) {
		if err != nil && len(rs.done.Problems) < maxSkipped {
			rs.done.Problems = append(rs.done.Problems, err.Error())
		}
	}
	if err := rs.dst.Lchown(target, int(node.UID), int(node.GID)); err != nil && !errors.Is(err, fs.ErrPermission) {
		note(err)
	}
	note(rs.dst.Chmod(target, node.Mode&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)))
	note(rs.dst.Chtimes(target, node.AccessTime, node.ModTime))
}
