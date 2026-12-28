package workflow

import (
	"bytes"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const (
	dirPerm        = 0o755
	runsDir        = "runs"
	cwdFile        = "cwd.txt"
	stageOutputDir = "output"
	handoffScope   = "workflow"
	handoffExt     = ".md"
	lastRune       = "\U0010ffff"
	scanOp         = "scan"

	selectFile  = `SELECT content, mode, mod_time FROM vfs_files WHERE path = ?`
	countFile   = `SELECT COUNT(*) FROM vfs_files WHERE path = ?`
	selectUnder = `SELECT path, mode, mod_time, size FROM vfs_files WHERE path >= ? AND path < ? ORDER BY path`
	selectFirst = `SELECT COALESCE(group_concat(name, '/'), '') FROM
		(SELECT DISTINCT substr(rest, 1, instr(rest || '/', '/') - 1) AS name FROM
		(SELECT substr(path, ?) AS rest FROM vfs_files WHERE path >= ? AND path < ?))`
	upsertFile = `INSERT OR REPLACE INTO vfs_files (path, content, mode, mod_time, size) VALUES (?, ?, ?, ?, ?)`
	deleteFile = `DELETE FROM vfs_files WHERE path = ?`
)

var (
	ErrVFSNoStore  = errors.New("vfs: missing store")
	ErrVFSReadOnly = errors.New("vfs: overlay path is read-only")
)

type VFSEntry struct {
	Path  string
	Data  []byte
	Mode  fs.FileMode
	MTime time.Time
}

type VFS struct {
	db        *tier1.DB
	artifacts *artifact.Store
	readOnly  bool
	roots     []string
	overlay   *overlay
	synth     VFSSynth
}

type vfsFile struct {
	data  []byte
	perm  fs.FileMode
	mtime time.Time
}

type vfsRow struct {
	path  string
	perm  fs.FileMode
	mtime time.Time
	size  int64
}

func NewVFS(engine *storage.Engine, prefix string, assets fs.FS, synth VFSSynth) (*VFS, error) {
	if engine == nil {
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
	return &VFS{db: engine.DB, artifacts: engine.Artifacts, roots: roots, overlay: overlay, synth: synth}, nil
}

func (f *VFS) WriteFile(name string, data []byte, perm fs.FileMode) error {
	return f.put(name, data, perm, "write")
}

func (f *VFS) WriteTree(entries []VFSEntry) error {
	type prepared struct {
		key  string
		file vfsFile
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
		batch = append(batch, prepared{key: key, file: vfsFile{data: entry.Data, perm: entry.Mode, mtime: mtime}})
	}
	if len(batch) == 0 {
		return nil
	}
	writer := f.artifacts.Writer()
	return f.db.Update(tier1.RootContext{}, func(tx *sql.Tx) error {
		for _, item := range batch {
			if err := putFile(tx, writer, item.key, item.file); err != nil {
				return err
			}
		}
		return nil
	})
}

func (f *VFS) Stored(prefix string) ([]VFSEntry, error) {
	key, err := f.key(prefix)
	if err != nil {
		return nil, &fs.PathError{Op: scanOp, Path: prefix, Err: err}
	}
	rows, err := f.under(key)
	if err != nil {
		return nil, &fs.PathError{Op: scanOp, Path: prefix, Err: err}
	}
	var out []VFSEntry
	for _, row := range rows {
		stored, err := f.load(row.path)
		if err != nil {
			return nil, &fs.PathError{Op: scanOp, Path: prefix, Err: err}
		}
		out = append(out, VFSEntry{Path: row.path, Data: stored.data, Mode: stored.perm, MTime: stored.mtime})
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
	writer := f.artifacts.Writer()
	err = f.db.Update(tier1.RootContext{}, func(tx *sql.Tx) error {
		current, err := f.loadIn(tx, key)
		if errors.Is(err, fs.ErrNotExist) {
			current = vfsFile{perm: perm}
		} else if err != nil {
			return err
		}
		combined := append(slices.Clip(current.data), data...)
		return putFile(tx, writer, key, vfsFile{data: combined, perm: current.perm, mtime: time.Now()})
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
	writer := f.artifacts.Writer()
	err = f.db.Update(tier1.RootContext{}, func(tx *sql.Tx) error {
		var existing int
		if err := tx.QueryRowContext(tier1.RootContext{}, countFile, key).Scan(&existing); err != nil {
			return err
		}
		if existing > 0 {
			return fs.ErrExist
		}
		return putFile(tx, writer, key, vfsFile{data: data, perm: perm, mtime: time.Now()})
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
	err = f.db.Update(tier1.RootContext{}, func(tx *sql.Tx) error {
		nested, err := rowsUnder(tx, key)
		if err != nil {
			return err
		}
		paths := []string{key}
		for _, row := range nested {
			paths = append(paths, row.path)
		}
		var removed int64
		for _, at := range paths {
			result, err := tx.ExecContext(tier1.RootContext{}, deleteFile, at)
			if err != nil {
				return err
			}
			count, err := result.RowsAffected()
			if err != nil {
				return err
			}
			removed += count
			if uri, ok := handoffURI(at); ok && count > 0 {
				if err := f.artifacts.RemoveIn(tier1.RootContext{}, tx, uri); err != nil {
					return err
				}
			}
		}
		if removed == 0 {
			return fs.ErrNotExist
		}
		return nil
	})
	if err != nil {
		return &fs.PathError{Op: "remove", Path: name, Err: err}
	}
	return nil
}

func HandoffURI(runID string, stage StageSpec) artifact.URI {
	return artifact.URI{Scope: handoffScope, RunID: runID, Stage: stage.Name, Name: strings.TrimSuffix(stage.Artifact, handoffExt)}
}

func IsHandoffURI(uri artifact.URI) bool { return uri.Scope == handoffScope }

func handoffURI(key string) (artifact.URI, bool) {
	rest, ok := strings.CutPrefix(key, runsDir+"/")
	if !ok {
		return artifact.URI{}, false
	}
	id, tail, _ := strings.Cut(rest, "/")
	if !ValidRunID(id) {
		return artifact.URI{}, false
	}
	for _, stage := range Stages {
		if tail == path.Join(stage.Folder, stageOutputDir, stage.Artifact) {
			return HandoffURI(id, stage), true
		}
	}
	return artifact.URI{}, false
}

func putFile(tx *sql.Tx, writer *artifact.Writer, key string, file vfsFile) error {
	content := file.data
	if uri, ok := handoffURI(key); ok {
		if err := bindGlossary(tx, writer, uri.RunID); err != nil {
			return err
		}
		if err := writer.PutIn(tier1.RootContext{}, tx, uri, file.data); err != nil {
			return err
		}
		content = nil
	}
	if len(content) == 0 {
		content = []byte{}
	}
	_, err := tx.ExecContext(tier1.RootContext{}, upsertFile, key, content, uint32(file.perm), file.mtime.UnixNano(), len(file.data))
	return err
}

func bindGlossary(tx *sql.Tx, writer *artifact.Writer, runID string) error {
	cwd, err := scanFile(tx.QueryRowContext(tier1.RootContext{}, selectFile, path.Join(runsDir, runID, cwdFile)))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	root := strings.TrimSpace(string(cwd.data))
	if root != "" {
		root = glossary.Root(root)
	}
	if err := writer.Bind(root); err != nil {
		slog.Warn("workflow: the handoff is not bound to a glossary", "run", runID, "error", err)
	}
	return nil
}

func scanFile(row *sql.Row) (vfsFile, error) {
	var file vfsFile
	var mode uint32
	var modTime int64
	err := row.Scan(&file.data, &mode, &modTime)
	if errors.Is(err, sql.ErrNoRows) {
		return vfsFile{}, fs.ErrNotExist
	}
	if err != nil {
		return vfsFile{}, err
	}
	file.perm, file.mtime = fs.FileMode(mode), time.Unix(0, modTime)
	return file, nil
}

func withHandoff(key string, file vfsFile, latest func(artifact.URI) (artifact.Document, error)) (vfsFile, error) {
	uri, ok := handoffURI(key)
	if !ok {
		return file, nil
	}
	document, err := latest(uri)
	if err != nil {
		return vfsFile{}, err
	}
	file.data = document.Content
	return file, nil
}

func (f *VFS) loadIn(tx *sql.Tx, key string) (vfsFile, error) {
	file, err := scanFile(tx.QueryRowContext(tier1.RootContext{}, selectFile, key))
	if err != nil {
		return vfsFile{}, err
	}
	return withHandoff(key, file, func(uri artifact.URI) (artifact.Document, error) {
		return f.artifacts.ReadIn(tier1.RootContext{}, tx, uri)
	})
}

func (f *VFS) load(key string) (vfsFile, error) {
	var file vfsFile
	err := f.db.View(tier1.RootContext{}, func(tx *sql.Tx) (err error) {
		file, err = scanFile(tx.QueryRowContext(tier1.RootContext{}, selectFile, key))
		return err
	})
	if err != nil {
		return vfsFile{}, err
	}
	return withHandoff(key, file, func(uri artifact.URI) (artifact.Document, error) {
		return f.artifacts.Read(tier1.RootContext{}, uri, 0)
	})
}

func boundsUnder(dir string) (from, to string) {
	if dir == "" {
		return "", lastRune
	}
	return dir + "/", dir + string('/'+1)
}

func (f *VFS) namesUnder(dir string) ([]string, error) {
	from, to := boundsUnder(dir)
	var joined string
	err := f.db.View(tier1.RootContext{}, func(tx *sql.Tx) error {
		return tx.QueryRowContext(tier1.RootContext{}, selectFirst, len(from)+1, from, to).Scan(&joined)
	})
	if err != nil || joined == "" {
		return nil, err
	}
	names := strings.Split(joined, "/")
	slices.Sort(names)
	return names, nil
}

func rowsUnder(tx *sql.Tx, dir string) (out []vfsRow, err error) {
	from, to := boundsUnder(dir)
	rows, err := tx.QueryContext(tier1.RootContext{}, selectUnder, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var row vfsRow
		var mode uint32
		var modTime int64
		if err := rows.Scan(&row.path, &mode, &modTime, &row.size); err != nil {
			return nil, err
		}
		row.perm, row.mtime = fs.FileMode(mode), time.Unix(0, modTime)
		out = append(out, row)
	}
	return out, rows.Err()
}

func (f *VFS) under(dir string) (out []vfsRow, err error) {
	err = f.db.View(tier1.RootContext{}, func(tx *sql.Tx) (err error) {
		out, err = rowsUnder(tx, dir)
		return err
	})
	return out, err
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
	node, err := f.lookup(key)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	if node.info.IsDir() {
		entries, err := f.directory(key, node)
		if err != nil {
			return nil, &fs.PathError{Op: "open", Path: name, Err: err}
		}
		return &dirFile{info: node.info, entries: entries}, nil
	}
	return &file{info: node.info, data: node.data}, nil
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
	node, err := f.lookup(key)
	if err != nil {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: err}
	}
	entries, err := f.directory(key, node)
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
	node, err := f.lookup(key)
	if err != nil {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: err}
	}
	return node.info, nil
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
	writer := f.artifacts.Writer()
	err = f.db.Update(tier1.RootContext{}, func(tx *sql.Tx) error {
		return putFile(tx, writer, key, vfsFile{data: data, perm: perm, mtime: time.Now()})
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
	if f.readOnly {
		return ErrVFSReadOnly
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
	stored, err := f.load(key)
	if err != nil {
		return nil, err
	}
	return stored.data, nil
}

// Keep the lookup result together so Open and ReadDir use one snapshot.
type vfsNode struct {
	info     fs.FileInfo
	data     []byte
	children map[string]fs.FileInfo
}

func (f *VFS) lookup(key string) (vfsNode, error) {
	if key == "" {
		return vfsNode{info: newDirInfo(".")}, nil
	}
	name := path.Base(key)
	if file, ok := f.overlay.files[key]; ok {
		return vfsNode{info: file.info(name), data: file.data}, nil
	}
	if _, ok := f.overlay.dirs[key]; ok {
		return vfsNode{info: newDirInfo(name)}, nil
	}
	if data, ok := f.synthesize(key); ok {
		return vfsNode{info: newFileInfo(name, int64(len(data)), 0600, time.Time{}), data: data}, nil
	}
	stored, err := f.load(key)
	if err == nil {
		return vfsNode{info: newFileInfo(name, int64(len(stored.data)), stored.perm, stored.mtime), data: stored.data}, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return vfsNode{}, err
	}
	children, err := f.children(key)
	if err != nil {
		return vfsNode{}, err
	}
	if len(children) == 0 {
		return vfsNode{}, fs.ErrNotExist
	}
	return vfsNode{info: newDirInfo(name), children: children}, nil
}

func (f *VFS) directory(key string, node vfsNode) ([]fs.DirEntry, error) {
	if !node.info.IsDir() {
		return nil, fs.ErrInvalid
	}
	children := node.children
	if children == nil {
		var err error
		children, err = f.children(key)
		if err != nil {
			return nil, err
		}
	}
	names := slices.Sorted(maps.Keys(children))
	entries := make([]fs.DirEntry, 0, len(names))
	for _, name := range names {
		entries = append(entries, dirEntry{children[name]})
	}
	return entries, nil
}

func (f *VFS) children(key string) (map[string]fs.FileInfo, error) {
	rows, err := f.under(key)
	if err != nil {
		return nil, err
	}
	prefix := ""
	if key != "" {
		prefix = key + "/"
	}
	out := make(map[string]fs.FileInfo)
	for _, row := range rows {
		name, _, nested := strings.Cut(row.path[len(prefix):], "/")
		if existing, ok := out[name]; name == "" || ok && existing.IsDir() {
			continue
		}
		if nested {
			out[name] = newDirInfo(name)
			continue
		}
		out[name] = newFileInfo(name, row.size, row.perm, row.mtime)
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

var ErrVFSOutside = errors.New("vfs: path outside the virtual root")

func canonicalRoot(prefix string) (string, error) {
	abs, err := filepath.Abs(prefix)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	current := abs
	var rest []string
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			if len(rest) == 0 {
				return resolved, nil
			}
			slices.Reverse(rest)
			return filepath.Join(append([]string{resolved}, rest...)...), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return abs, nil
		}
		rest = append(rest, filepath.Base(current))
		current = parent
	}
}

func (f *VFS) Contains(abs string) bool {
	_, ok := f.Rel(abs)
	return ok
}

func (f *VFS) Rel(abs string) (string, bool) {
	if !filepath.IsAbs(abs) {
		return "", false
	}
	cleaned := filepath.Clean(abs)
	for _, root := range f.roots {
		if rel, ok := relativeTo(root, cleaned); ok {
			return rel, true
		}
	}
	if runtime.GOOS != "windows" {
		return "", false
	}
	resolved := fspath.ResolveLenient(cleaned)
	for _, root := range f.roots {
		resolvedRoot := filepath.Clean(fspath.ResolveLenient(root))
		if !fspath.Within(resolvedRoot, resolved) {
			continue
		}
		if rel, ok := relFromPrefix(resolvedRoot, resolved); ok {
			return rel, true
		}
	}
	return "", false
}

func relFromPrefix(root, path string) (string, bool) {
	rootParts := strings.Split(strings.TrimRight(filepath.Clean(root), `/\`), string(filepath.Separator))
	pathParts := strings.Split(strings.TrimRight(filepath.Clean(path), `/\`), string(filepath.Separator))
	if len(pathParts) < len(rootParts) {
		return "", false
	}
	for i := range rootParts {
		if !strings.EqualFold(pathParts[i], rootParts[i]) {
			return "", false
		}
	}
	return strings.Join(pathParts[len(rootParts):], "/"), true
}

func relativeTo(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	switch {
	case rel == ".":
		return "", true
	case rel == "..", strings.HasPrefix(rel, "../"):
		return "", false
	}
	return rel, true
}

func (f *VFS) key(name string) (string, error) {
	if filepath.IsAbs(name) {
		rel, ok := f.Rel(name)
		if !ok {
			return "", ErrVFSOutside
		}
		return rel, nil
	}
	if !fs.ValidPath(name) {
		return "", fs.ErrInvalid
	}
	if name == "." {
		return "", nil
	}
	return name, nil
}

func joinKey(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}
