package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/restic/chunker"
)

// Options say what to back up.
type Options struct {
	// Paths are absolute paths on the source.
	Paths []string
	// Excludes are patterns of path.Match, for a name or a whole path.
	Excludes []string
	Tags     []string
	// MaxBytes leaves out files once this much was read; zero is no limit.
	MaxBytes uint64
	// Progress hears now and then how far the backup is.
	Progress func(string)
}

// Result is what a backup made.
type Result struct {
	Snapshot Snapshot
	// Skipped are files that could not be read, with why.
	Skipped []string
}

const maxSkipped = 50

type archiver struct {
	repo    *Repository
	src     FS
	opts    Options
	summary Summary
	skipped []string
	buf     []byte
	chunks  *chunker.Chunker
	last    time.Time
}

// Backup reads paths on src into a new snapshot. Files unchanged since the
// last snapshot of the same paths on the same host are not read again.
func (r *Repository) Backup(ctx context.Context, src FS, opts Options) (Result, error) {
	if len(opts.Paths) == 0 {
		return Result{}, errors.New("name at least one path to back up")
	}
	paths := make([]string, len(opts.Paths))
	for i, p := range opts.Paths {
		p = path.Clean(strings.ReplaceAll(p, `\`, "/"))
		if !path.IsAbs(p) && !drive(p) {
			return Result{}, fmt.Errorf("%q is not an absolute path", opts.Paths[i])
		}
		paths[i] = p
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	unlock, err := r.lock(ctx)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	if err := r.loadIndex(ctx); err != nil {
		return Result{}, err
	}
	a := &archiver{repo: r, src: src, opts: opts, buf: make([]byte, chunker.MaxSize), summary: Summary{BackupStart: time.Now()}}
	parent, parentNodes := a.parent(ctx, paths)
	top := &entry{children: map[string]*entry{}}
	for _, p := range paths {
		top.add(components(p), p, "")
	}
	treeID, err := a.saveVirtual(ctx, top, parentNodes)
	if err != nil {
		return Result{}, err
	}
	if err := r.flush(ctx); err != nil {
		return Result{}, err
	}
	a.summary.BackupEnd = time.Now()
	snap := Snapshot{Time: a.summary.BackupStart, Parent: parent, Tree: &treeID, Paths: paths, Hostname: src.Host(), Excludes: opts.Excludes, Tags: opts.Tags, ProgramVersion: "endmin-cli", Summary: &a.summary}
	id, err := r.saveJSON(ctx, snapshotsDir, snap)
	if err != nil {
		return Result{}, err
	}
	snap.ID = id
	return Result{Snapshot: snap, Skipped: a.skipped}, nil
}

func drive(p string) bool { return len(p) >= 2 && p[1] == ':' }

// components are the folders of a path from the top; a drive letter is one.
func components(p string) []string {
	return strings.FieldsFunc(strings.Replace(p, ":", "", 1), func(r rune) bool { return r == '/' })
}

// entry is a folder above the paths that are backed up.
type entry struct {
	children map[string]*entry
	at       string // where it is on the source
	path     string // set for a path that is backed up whole
}

func (e *entry) add(parts []string, full, at string) {
	if len(parts) == 0 {
		e.path = full
		return
	}
	child := e.children[parts[0]]
	if child == nil {
		child = &entry{children: map[string]*entry{}, at: at + "/" + parts[0]}
		if at == "" && drive(full) {
			child.at = parts[0] + ":"
		}
		e.children[parts[0]] = child
	}
	child.add(parts[1:], full, child.at)
}

// parent is the newest snapshot of the same paths on the same host, and the
// nodes of its top tree.
func (a *archiver) parent(ctx context.Context, paths []string) (*ID, []Node) {
	snapshots, err := a.repo.Snapshots(ctx)
	if err != nil {
		return nil, nil
	}
	for _, s := range slices.Backward(snapshots) {
		if s.Hostname != a.src.Host() || !slices.Equal(s.Paths, paths) || s.Tree == nil {
			continue
		}
		nodes, err := a.repo.loadTree(*s.Tree)
		if err != nil {
			return nil, nil
		}
		id := s.ID
		return &id, nodes
	}
	return nil, nil
}

func (a *archiver) skip(full string, err error) {
	if len(a.skipped) < maxSkipped {
		a.skipped = append(a.skipped, full+": "+err.Error())
	}
}

func (a *archiver) progress() {
	if a.opts.Progress == nil || time.Since(a.last) < 2*time.Second {
		return
	}
	a.last = time.Now()
	a.opts.Progress(fmt.Sprintf("%d files, %s read, %s new", a.summary.TotalFiles, Size(a.summary.TotalBytes), Size(a.summary.DataAdded)))
}

// Size says how much n bytes are.
func Size(n uint64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func find(nodes []Node, name string) *Node {
	i := slices.IndexFunc(nodes, func(n Node) bool { return n.Name == name })
	if i < 0 {
		return nil
	}
	return &nodes[i]
}

// below are the nodes of a folder in the parent snapshot.
func (a *archiver) below(node *Node) []Node {
	if node == nil || node.Type != nodeDir || node.Subtree == nil {
		return nil
	}
	nodes, err := a.repo.loadTree(*node.Subtree)
	if err != nil {
		return nil
	}
	return nodes
}

func (a *archiver) saveTree(ctx context.Context, nodes []Node) (ID, error) {
	data, err := encodeTree(nodes)
	if err != nil {
		return ID{}, err
	}
	id, added, err := a.repo.saveBlob(ctx, TreeBlob, data)
	if added {
		a.summary.TreeBlobs++
	}
	return id, err
}

// saveVirtual saves the folders above the paths, with what the source says of
// them.
func (a *archiver) saveVirtual(ctx context.Context, e *entry, parent []Node) (ID, error) {
	var nodes []Node
	for name, child := range e.children {
		previous := find(parent, name)
		if child.path != "" {
			node, ok, err := a.save(ctx, child.path, name, previous)
			if err != nil {
				return ID{}, err
			}
			if ok {
				nodes = append(nodes, node)
			}
			continue
		}
		node := Node{Name: name, Type: nodeDir, Mode: fs.ModeDir | 0o755}
		if info, err := a.src.Lstat(child.at); err == nil {
			node = a.nodeOf(name, info)
		}
		subtree, err := a.saveVirtual(ctx, child, a.below(previous))
		if err != nil {
			return ID{}, err
		}
		node.Subtree = &subtree
		nodes = append(nodes, node)
	}
	return a.saveTree(ctx, nodes)
}

func (a *archiver) nodeOf(name string, info fs.FileInfo) Node {
	owner := a.src.Owner(info)
	// As restic, the time of the last access is left out: it changes with
	// every backup, and would make every folder new.
	node := Node{
		Name: name, Mode: info.Mode() & mask, ModTime: info.ModTime(), AccessTime: info.ModTime(), ChangeTime: owner.ChangeTime,
		UID: owner.UID, GID: owner.GID, User: owner.User, Group: owner.Group, Inode: owner.Inode, DeviceID: owner.Device,
	}
	if node.ChangeTime.IsZero() {
		node.ChangeTime = node.ModTime
	}
	switch {
	case info.IsDir():
		node.Type = nodeDir
	case info.Mode()&fs.ModeSymlink != 0:
		node.Type, node.Links = nodeSymlink, owner.Links
	case info.Mode().IsRegular():
		node.Type, node.Links = nodeFile, owner.Links
		node.Size = uint64(info.Size())
	}
	return node
}

func (a *archiver) excluded(full, name string) bool {
	for _, pattern := range a.opts.Excludes {
		if matches(pattern, name) || matches(pattern, full) || full == pattern || strings.HasPrefix(full, strings.TrimSuffix(pattern, "/")+"/") {
			return true
		}
	}
	return false
}

// matches is path.Match, for which a malformed pattern matches nothing.
func matches(pattern, name string) bool {
	matched, err := path.Match(pattern, name)
	return err == nil && matched
}

// save backs up what is at full. False means it was left out.
func (a *archiver) save(ctx context.Context, full, name string, previous *Node) (Node, bool, error) {
	if err := ctx.Err(); err != nil {
		return Node{}, false, err
	}
	info, err := a.src.Lstat(full)
	if err != nil {
		a.skip(full, err)
		return Node{}, false, nil
	}
	node := a.nodeOf(name, info)
	switch node.Type {
	case nodeDir:
		entries, err := a.src.ReadDir(full)
		if err != nil {
			a.skip(full, err)
			return Node{}, false, nil
		}
		children := a.below(previous)
		var nodes []Node
		for _, child := range entries {
			childPath := strings.TrimSuffix(full, "/") + "/" + child.Name()
			if a.excluded(childPath, child.Name()) {
				continue
			}
			saved, ok, err := a.save(ctx, childPath, child.Name(), find(children, child.Name()))
			if err != nil {
				return Node{}, false, err
			}
			if ok {
				nodes = append(nodes, saved)
			}
		}
		subtree, err := a.saveTree(ctx, nodes)
		if err != nil {
			return Node{}, false, err
		}
		node.Subtree = &subtree
		switch {
		case previous == nil:
			a.summary.DirsNew++
		case previous.Subtree != nil && *previous.Subtree == subtree:
			a.summary.DirsUnmodified++
		default:
			a.summary.DirsChanged++
		}
	case nodeSymlink:
		if node.LinkTarget, err = a.src.Readlink(full); err != nil {
			a.skip(full, err)
			return Node{}, false, nil
		}
	case nodeFile:
		if a.opts.MaxBytes > 0 && a.summary.TotalBytes+node.Size > a.opts.MaxBytes {
			a.skip(full, fmt.Errorf("left out, as the backup would be larger than %s", Size(a.opts.MaxBytes)))
			return Node{}, false, nil
		}
		a.summary.TotalFiles++
		a.summary.TotalBytes += node.Size
		if a.unchanged(node, previous) {
			node.Content = previous.Content
			a.summary.FilesUnmodified++
			break
		}
		if node.Content, err = a.read(ctx, full); err != nil {
			if ctx.Err() != nil || errors.Is(err, errRepository) {
				return Node{}, false, err
			}
			a.skip(full, err)
			return Node{}, false, nil
		}
		if previous == nil {
			a.summary.FilesNew++
		} else {
			a.summary.FilesChanged++
		}
		a.progress()
	default:
		// Devices, sockets and pipes hold no data to keep.
		return Node{}, false, nil
	}
	return node, true, nil
}

// unchanged says whether a file is as it was in the last snapshot, by the
// things that change with it, and its data is all still there.
func (a *archiver) unchanged(node Node, previous *Node) bool {
	if previous == nil || previous.Type != nodeFile || previous.Size != node.Size || !previous.ModTime.Equal(node.ModTime) || previous.Inode != node.Inode {
		return false
	}
	return !slices.ContainsFunc(previous.Content, func(id ID) bool { return !a.repo.has(id) })
}

// errRepository marks what went wrong on the side of the repository, which
// ends the backup instead of skipping a file.
var errRepository = errors.New("the repository")

func (a *archiver) read(ctx context.Context, full string) ([]ID, error) {
	file, err := a.src.Open(full)
	if err != nil {
		return nil, err
	}
	content, err := a.chunk(ctx, file)
	return content, errors.Join(err, file.Close())
}

func (a *archiver) chunk(ctx context.Context, file io.Reader) ([]ID, error) {
	if a.chunks == nil {
		a.chunks = chunker.New(file, a.repo.cfg.Polynomial)
	} else {
		a.chunks.Reset(file, a.repo.cfg.Polynomial)
	}
	chunks := a.chunks
	content := []ID{}
	for {
		chunk, err := chunks.Next(a.buf)
		if err == io.EOF {
			return content, nil
		}
		if err != nil {
			return nil, err
		}
		id, added, err := a.repo.saveBlob(ctx, DataBlob, chunk.Data)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errRepository, err)
		}
		if added {
			a.summary.DataBlobs++
			a.summary.DataAdded += uint64(len(chunk.Data))
		}
		content = append(content, id)
	}
}
