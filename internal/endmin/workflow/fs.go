package workflow

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	VFSBucket   = "files"
	valueHeader = 12
	dirPerm     = 0o755
)

var (
	ErrVFSNoStore  = errors.New("vfs: missing store")
	ErrVFSReadOnly = errors.New("vfs: overlay path is read-only")
	ErrVFSCorrupt  = errors.New("vfs: corrupt file value")
)

type VFSEntry struct {
	Path  string
	Data  []byte
	Mode  fs.FileMode
	MTime time.Time
}

type VFS struct {
	db      *base.DB
	roots   []string
	overlay *overlay
	synth   VFSSynth
}

func NewVFS(db *base.DB, prefix string, assets fs.FS, synth VFSSynth) (*VFS, error) {
	if db == nil {
		return nil, ErrVFSNoStore
	}
	root, err := canonicalRoot(prefix)
	if err != nil {
		return nil, err
	}
	lexical, err := filepath.Abs(prefix)
	if err != nil {
		return nil, err
	}
	roots := []string{root}
	if cleaned := filepath.Clean(lexical); cleaned != root {
		roots = append(roots, cleaned)
	}
	overlay, err := loadOverlay(assets)
	if err != nil {
		return nil, err
	}
	return &VFS{db: db, roots: roots, overlay: overlay, synth: synth}, nil
}

func (f *VFS) WriteFile(name string, data []byte, perm fs.FileMode) error {
	return f.put(name, data, perm, "write")
}

func (f *VFS) WriteTree(entries []VFSEntry) error {
	type prepared struct {
		key   string
		value []byte
	}
	batch := make([]prepared, 0, len(entries))
	for _, entry := range entries {
		key, err := f.key(entry.Path)
		if err != nil {
			return &fs.PathError{Op: "write", Path: entry.Path, Err: err}
		}
		if err := f.writable(key); err != nil {
			return &fs.PathError{Op: "write", Path: entry.Path, Err: err}
		}
		mtime := entry.MTime
		if mtime.IsZero() {
			mtime = time.Now()
		}
		batch = append(batch, prepared{key: key, value: encodeValue(entry.Data, entry.Mode, mtime)})
	}
	if len(batch) == 0 {
		return nil
	}
	return f.db.Update(func(tx *base.Tx) error {
		for _, item := range batch {
			if err := tx.Put(VFSBucket, item.key, item.value); err != nil {
				return err
			}
		}
		return nil
	})
}

func (f *VFS) Stored(prefix string) ([]VFSEntry, error) {
	key, err := f.key(prefix)
	if err != nil {
		return nil, &fs.PathError{Op: "scan", Path: prefix, Err: err}
	}
	if key != "" {
		key += "/"
	}
	var out []VFSEntry
	err = f.db.View(func(tx *base.Tx) error {
		return tx.Scan(VFSBucket, key, func(k string, value []byte) error {
			data, perm, mtime, err := decodeValue(value)
			if err != nil {
				return err
			}
			out = append(out, VFSEntry{Path: k, Data: data, Mode: perm, MTime: mtime})
			return nil
		})
	})
	if err != nil {
		return nil, &fs.PathError{Op: "scan", Path: prefix, Err: err}
	}
	return out, nil
}

func (f *VFS) AppendFile(name string, data []byte, perm fs.FileMode) error {
	key, err := f.key(name)
	if err != nil {
		return &fs.PathError{Op: "append", Path: name, Err: err}
	}
	if err := f.writable(key); err != nil {
		return &fs.PathError{Op: "append", Path: name, Err: err}
	}
	err = f.db.Update(func(tx *base.Tx) error {
		mode := perm
		var existing []byte
		if value, ok := tx.Get(VFSBucket, key); ok {
			current, currentPerm, _, err := decodeValue(value)
			if err != nil {
				return err
			}
			existing = current
			mode = currentPerm
		}
		combined := make([]byte, 0, len(existing)+len(data))
		combined = append(combined, existing...)
		combined = append(combined, data...)
		return tx.Put(VFSBucket, key, encodeValue(combined, mode, time.Now()))
	})
	if err != nil {
		return &fs.PathError{Op: "append", Path: name, Err: err}
	}
	return nil
}

func (f *VFS) CreateExclusive(name string, data []byte, perm fs.FileMode) error {
	key, err := f.key(name)
	if err != nil {
		return &fs.PathError{Op: "create", Path: name, Err: err}
	}
	if err := f.writable(key); err != nil {
		return &fs.PathError{Op: "create", Path: name, Err: err}
	}
	err = f.db.Update(func(tx *base.Tx) error {
		if _, ok := tx.Get(VFSBucket, key); ok {
			return fs.ErrExist
		}
		return tx.Put(VFSBucket, key, encodeValue(data, perm, time.Now()))
	})
	if err != nil {
		return &fs.PathError{Op: "create", Path: name, Err: err}
	}
	return nil
}

func (f *VFS) Remove(name string) error {
	key, err := f.key(name)
	if err != nil {
		return &fs.PathError{Op: "remove", Path: name, Err: err}
	}
	if key == "" {
		return &fs.PathError{Op: "remove", Path: name, Err: fs.ErrInvalid}
	}
	if err := f.writable(key); err != nil {
		return &fs.PathError{Op: "remove", Path: name, Err: err}
	}
	err = f.db.Update(func(tx *base.Tx) error {
		removed := false
		if _, ok := tx.Get(VFSBucket, key); ok {
			if err := tx.Delete(VFSBucket, key); err != nil {
				return err
			}
			removed = true
		}
		var nested []string
		err := tx.Scan(VFSBucket, key+"/", func(k string, _ []byte) error {
			nested = append(nested, k)
			return nil
		})
		if err != nil {
			return err
		}
		for _, k := range nested {
			if err := tx.Delete(VFSBucket, k); err != nil {
				return err
			}
		}
		if !removed && len(nested) == 0 {
			return fs.ErrNotExist
		}
		return nil
	})
	if err != nil {
		return &fs.PathError{Op: "remove", Path: name, Err: err}
	}
	return nil
}

func (f *VFS) MkdirAll(name string, _ fs.FileMode) error {
	if _, err := f.key(name); err != nil {
		return &fs.PathError{Op: "mkdir", Path: name, Err: err}
	}
	return nil
}

func (f *VFS) Open(name string) (fs.File, error) {
	key, err := f.key(name)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	info, err := f.statKey(key)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	if info.IsDir() {
		entries, err := f.readDirKey(key)
		if err != nil {
			return nil, &fs.PathError{Op: "open", Path: name, Err: err}
		}
		return &dirFile{info: info, entries: entries}, nil
	}
	data, err := f.readKey(key)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return &file{info: info, data: data}, nil
}

func (f *VFS) ReadFile(name string) ([]byte, error) {
	key, err := f.key(name)
	if err != nil {
		return nil, &fs.PathError{Op: "read", Path: name, Err: err}
	}
	data, err := f.readKey(key)
	if err != nil {
		return nil, &fs.PathError{Op: "read", Path: name, Err: err}
	}
	return data, nil
}

func (f *VFS) ReadDir(name string) ([]fs.DirEntry, error) {
	key, err := f.key(name)
	if err != nil {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: err}
	}
	entries, err := f.readDirKey(key)
	if err != nil {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: err}
	}
	return entries, nil
}

func (f *VFS) Stat(name string) (fs.FileInfo, error) {
	key, err := f.key(name)
	if err != nil {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: err}
	}
	info, err := f.statKey(key)
	if err != nil {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: err}
	}
	return info, nil
}

func (f *VFS) Glob(pattern string) ([]string, error) {
	return fs.Glob(globView{fsys: f, dirs: f}, pattern)
}

type globView struct {
	fsys fs.FS
	dirs fs.ReadDirFS
}

func (g globView) Open(name string) (fs.File, error) {
	return g.fsys.Open(name)
}

func (g globView) ReadDir(name string) ([]fs.DirEntry, error) {
	return g.dirs.ReadDir(name)
}

func (f *VFS) put(name string, data []byte, perm fs.FileMode, op string) error {
	key, err := f.key(name)
	if err != nil {
		return &fs.PathError{Op: op, Path: name, Err: err}
	}
	if err := f.writable(key); err != nil {
		return &fs.PathError{Op: op, Path: name, Err: err}
	}
	err = f.db.Update(func(tx *base.Tx) error {
		return tx.Put(VFSBucket, key, encodeValue(data, perm, time.Now()))
	})
	if err != nil {
		return &fs.PathError{Op: op, Path: name, Err: err}
	}
	return nil
}

func (f *VFS) writable(key string) error {
	if key == "" {
		return fs.ErrInvalid
	}
	if _, ok := f.overlay.files[key]; ok {
		return ErrVFSReadOnly
	}
	if _, ok := f.overlay.dirs[key]; ok {
		return ErrVFSReadOnly
	}
	if _, ok := f.synthesize(key); ok {
		return ErrVFSReadOnly
	}
	return nil
}

func (f *VFS) synthesize(key string) ([]byte, bool) {
	if f.synth == nil {
		return nil, false
	}
	data, ok := f.synth.Synthesize(key)
	if !ok {
		return nil, false
	}
	return bytes.Clone(data), true
}

func (f *VFS) readKey(key string) ([]byte, error) {
	if file, ok := f.overlay.files[key]; ok {
		return bytes.Clone(file.data), nil
	}
	if data, ok := f.synthesize(key); ok {
		return data, nil
	}
	var out []byte
	var found bool
	err := f.db.View(func(tx *base.Tx) error {
		value, ok := tx.Get(VFSBucket, key)
		if !ok {
			return nil
		}
		data, _, _, err := decodeValue(value)
		if err != nil {
			return err
		}
		out = data
		found = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fs.ErrNotExist
	}
	return out, nil
}

func (f *VFS) statKey(key string) (fs.FileInfo, error) {
	if key == "" {
		return newDirInfo("."), nil
	}
	name := path.Base(key)
	if file, ok := f.overlay.files[key]; ok {
		return file.info(name), nil
	}
	if _, ok := f.overlay.dirs[key]; ok {
		return newDirInfo(name), nil
	}
	if data, ok := f.synthesize(key); ok {
		return newFileInfo(name, int64(len(data)), 0o600, time.Time{}), nil
	}
	var value []byte
	var found bool
	err := f.db.View(func(tx *base.Tx) error {
		value, found = tx.Get(VFSBucket, key)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if found {
		data, perm, mtime, err := decodeValue(value)
		if err != nil {
			return nil, err
		}
		return newFileInfo(name, int64(len(data)), perm, mtime), nil
	}
	children, err := f.children(key)
	if err != nil {
		return nil, err
	}
	if len(children) > 0 {
		return newDirInfo(name), nil
	}
	return nil, fs.ErrNotExist
}

func (f *VFS) readDirKey(key string) ([]fs.DirEntry, error) {
	info, err := f.statKey(key)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fs.ErrInvalid
	}
	children, err := f.children(key)
	if err != nil {
		return nil, err
	}
	names := slices.Sorted(maps.Keys(children))
	entries := make([]fs.DirEntry, 0, len(names))
	for _, name := range names {
		entries = append(entries, dirEntry{children[name]})
	}
	return entries, nil
}

func (f *VFS) children(key string) (map[string]fs.FileInfo, error) {
	prefix := ""
	if key != "" {
		prefix = key + "/"
	}
	out := make(map[string]fs.FileInfo)
	err := f.db.View(func(tx *base.Tx) error {
		return tx.Scan(VFSBucket, prefix, func(k string, value []byte) error {
			rest := strings.TrimPrefix(k, prefix)
			if rest == "" {
				return nil
			}
			name, _, nested := strings.Cut(rest, "/")
			if nested {
				out[name] = newDirInfo(name)
				return nil
			}
			if existing, ok := out[name]; ok && existing.IsDir() {
				return nil
			}
			data, perm, mtime, err := decodeValue(value)
			if err != nil {
				return err
			}
			out[name] = newFileInfo(name, int64(len(data)), perm, mtime)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	maps.Copy(out, f.overlay.list(key))
	if f.synth != nil {
		for _, entry := range f.synth.List(key) {
			if entry == nil {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				continue
			}
			out[entry.Name()] = info
		}
	}
	return out, nil
}

func encodeValue(data []byte, perm fs.FileMode, mtime time.Time) []byte {
	out := make([]byte, valueHeader+len(data))
	binary.BigEndian.PutUint32(out[:4], uint32(perm))
	binary.BigEndian.PutUint64(out[4:valueHeader], uint64(mtime.UnixNano()))
	copy(out[valueHeader:], data)
	return out
}

func decodeValue(value []byte) ([]byte, fs.FileMode, time.Time, error) {
	if len(value) < valueHeader {
		return nil, 0, time.Time{}, ErrVFSCorrupt
	}
	perm := fs.FileMode(binary.BigEndian.Uint32(value[:4]))
	mtime := time.Unix(0, int64(binary.BigEndian.Uint64(value[4:valueHeader])))
	return bytes.Clone(value[valueHeader:]), perm, mtime, nil
}

type fileInfo struct {
	name  string
	size  int64
	mode  fs.FileMode
	mtime time.Time
}

func (i fileInfo) Name() string       { return i.name }
func (i fileInfo) Size() int64        { return i.size }
func (i fileInfo) Mode() fs.FileMode  { return i.mode }
func (i fileInfo) ModTime() time.Time { return i.mtime }
func (i fileInfo) IsDir() bool        { return i.mode.IsDir() }
func (i fileInfo) Sys() any           { return nil }

func newFileInfo(name string, size int64, perm fs.FileMode, mtime time.Time) fs.FileInfo {
	return fileInfo{name: name, size: size, mode: perm.Perm(), mtime: mtime}
}

func newDirInfo(name string) fs.FileInfo {
	return fileInfo{name: name, mode: fs.ModeDir | dirPerm}
}

type dirEntry struct {
	fs.FileInfo
}

func (d dirEntry) Type() fs.FileMode          { return d.Mode().Type() }
func (d dirEntry) Info() (fs.FileInfo, error) { return d.FileInfo, nil }

type file struct {
	info fs.FileInfo
	data []byte
	off  int64
}

func (f *file) Stat() (fs.FileInfo, error) { return f.info, nil }

func (f *file) Read(p []byte) (int, error) {
	if f.off >= int64(len(f.data)) {
		return 0, io.EOF
	}
	n := copy(p, f.data[f.off:])
	f.off += int64(n)
	return n, nil
}

func (f *file) Close() error { return nil }

func (f *file) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = f.off + offset
	case io.SeekEnd:
		next = int64(len(f.data)) + offset
	default:
		return 0, fs.ErrInvalid
	}
	if next < 0 {
		return 0, fs.ErrInvalid
	}
	f.off = next
	return next, nil
}

type dirFile struct {
	info    fs.FileInfo
	entries []fs.DirEntry
	off     int
}

func (d *dirFile) Stat() (fs.FileInfo, error) { return d.info, nil }

func (d *dirFile) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.info.Name(), Err: fs.ErrInvalid}
}

func (d *dirFile) Close() error { return nil }

func (d *dirFile) ReadDir(n int) ([]fs.DirEntry, error) {
	if n <= 0 {
		rest := d.entries[d.off:]
		d.off = len(d.entries)
		return rest, nil
	}
	if d.off >= len(d.entries) {
		return nil, io.EOF
	}
	end := min(d.off+n, len(d.entries))
	entries := d.entries[d.off:end]
	d.off = end
	return entries, nil
}

// Walk returns every file under root (or root itself when it is a file) with
// its contents and metadata.
func (fsys *VFS) Walk(root string) ([]VFSEntry, error) {
	info, err := fsys.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		data, err := fsys.ReadFile(root)
		if err != nil {
			return nil, err
		}
		return []VFSEntry{{Path: root, Data: data, Mode: info.Mode().Perm(), MTime: info.ModTime()}}, nil
	}
	var out []VFSEntry
	var walk func(string) error
	walk = func(dir string) error {
		entries, err := fsys.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			child := path.Join(dir, entry.Name())
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.IsDir() {
				if err := walk(child); err != nil {
					return err
				}
				continue
			}
			data, err := fsys.ReadFile(child)
			if err != nil {
				return err
			}
			out = append(out, VFSEntry{Path: child, Data: data, Mode: info.Mode().Perm(), MTime: info.ModTime()})
		}
		return nil
	}
	if err := walk(root); err != nil {
		return nil, err
	}
	return out, nil
}

const assetsRoot = "workflows/endmin"

type VFSSynth interface {
	Synthesize(rel string) ([]byte, bool)
	List(dir string) []fs.DirEntry
}

type overlayFile struct {
	data  []byte
	perm  fs.FileMode
	mtime time.Time
}

func (o overlayFile) info(name string) fs.FileInfo {
	return newFileInfo(name, int64(len(o.data)), o.perm, o.mtime)
}

type overlay struct {
	files    map[string]overlayFile
	dirs     map[string]struct{}
	children map[string]map[string]fs.FileInfo
}

func loadOverlay(assets fs.FS) (*overlay, error) {
	o := &overlay{
		files:    make(map[string]overlayFile),
		dirs:     make(map[string]struct{}),
		children: make(map[string]map[string]fs.FileInfo),
	}
	if assets == nil {
		return o, nil
	}
	root := assets
	if sub, err := fs.Sub(assets, assetsRoot); err == nil {
		root = sub
	}
	paths, err := fs.Glob(root, "stages/*/CONTEXT.md")
	if err != nil {
		return nil, err
	}
	for _, rel := range paths {
		info, err := fs.Stat(root, rel)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, err := fs.ReadFile(root, rel)
		if err != nil {
			return nil, err
		}
		o.add(rel, overlayFile{data: data, perm: info.Mode().Perm(), mtime: info.ModTime()})
	}
	return o, nil
}

func (o *overlay) add(rel string, file overlayFile) {
	o.files[rel] = file
	parts := strings.Split(rel, "/")
	parent := ""
	for i, part := range parts {
		if o.children[parent] == nil {
			o.children[parent] = make(map[string]fs.FileInfo)
		}
		if i == len(parts)-1 {
			o.children[parent][part] = file.info(part)
			return
		}
		dir := joinKey(parent, part)
		o.dirs[dir] = struct{}{}
		o.children[parent][part] = newDirInfo(part)
		parent = dir
	}
}

func (o *overlay) list(dir string) map[string]fs.FileInfo {
	return o.children[dir]
}

const (
	worktreeTimeout  = 120 * time.Second
	worktreeCap      = 8 << 20
	worktreeDirName  = "workflow-worktrees"
	cleanupTimeout   = 60 * time.Second
	worktreeBaseName = "HEAD"
)

var ErrNoGit = errors.New("checks: the baseline needs a Git repository with a HEAD commit")

func WithBaseline(ctx context.Context, root, agentDir string, env []string, fn func(dir string) error) (err error) {
	dir, err := addWorktree(ctx, root, agentDir, env)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, removeWorktree(context.WithoutCancel(ctx), root, dir, env))
	}()
	return fn(dir)
}

func addWorktree(ctx context.Context, root, agentDir string, env []string) (string, error) {
	if _, err := git(ctx, root, env, "rev-parse", "--verify", worktreeBaseName); err != nil {
		return "", fmt.Errorf("%w: %s", ErrNoGit, root)
	}
	base := filepath.Join(agentDir, worktreeDirName)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	dir := filepath.Join(base, randomName())
	if _, err := git(ctx, root, env, "worktree", "prune"); err != nil {
		return "", err
	}
	if _, err := git(ctx, root, env, "worktree", "add", "--detach", dir, worktreeBaseName); err != nil {
		return "", err
	}
	return dir, nil
}

func removeWorktree(parent context.Context, root, dir string, env []string) error {
	if dir == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, cleanupTimeout)
	defer cancel()
	var err error
	if _, runErr := git(ctx, root, env, "worktree", "remove", "--force", dir); runErr != nil {
		err = runErr
	}
	err = errors.Join(err, os.RemoveAll(dir))
	if _, pruneErr := git(ctx, root, env, "worktree", "prune"); pruneErr != nil {
		err = errors.Join(err, pruneErr)
	}
	return err
}

func git(ctx context.Context, dir string, env []string, args ...string) (basepkg.RunResult, error) {
	argv := append([]string{"git"}, args...)
	result, err := basepkg.RunCommand(ctx, dir, argv, env, worktreeTimeout, worktreeCap)
	if err != nil {
		return result, err
	}
	if result.Code != 0 {
		return result, fmt.Errorf("%w: git %s exited with code %d", ErrNoGit, strings.Join(args, " "), result.Code)
	}
	return result, nil
}

func randomName() string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("wt-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(raw[:])
}
