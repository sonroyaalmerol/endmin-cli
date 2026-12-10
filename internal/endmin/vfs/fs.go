package vfs

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflowdb"
)

const (
	Bucket      = "files"
	valueHeader = 12
	dirPerm     = 0o755
)

var (
	ErrNoStore  = errors.New("vfs: missing store")
	ErrReadOnly = errors.New("vfs: overlay path is read-only")
	ErrCorrupt  = errors.New("vfs: corrupt file value")
)

type Entry struct {
	Path  string
	Data  []byte
	Mode  fs.FileMode
	MTime time.Time
}

type FS struct {
	db      *workflowdb.DB
	roots   []string
	overlay *overlay
	synth   Synth
}

func New(db *workflowdb.DB, prefix string, assets fs.FS, synth Synth) (*FS, error) {
	if db == nil {
		return nil, ErrNoStore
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
	return &FS{db: db, roots: roots, overlay: overlay, synth: synth}, nil
}

func (f *FS) WriteFile(name string, data []byte, perm fs.FileMode) error {
	return f.put(name, data, perm, "write")
}

func (f *FS) WriteTree(entries []Entry) error {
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
	return f.db.Update(func(tx *workflowdb.Tx) error {
		for _, item := range batch {
			if err := tx.Put(Bucket, item.key, item.value); err != nil {
				return err
			}
		}
		return nil
	})
}

func (f *FS) Stored(prefix string) ([]Entry, error) {
	key, err := f.key(prefix)
	if err != nil {
		return nil, &fs.PathError{Op: "scan", Path: prefix, Err: err}
	}
	if key != "" {
		key += "/"
	}
	var out []Entry
	err = f.db.View(func(tx *workflowdb.Tx) error {
		return tx.Scan(Bucket, key, func(k string, value []byte) error {
			data, perm, mtime, err := decodeValue(value)
			if err != nil {
				return err
			}
			out = append(out, Entry{Path: k, Data: data, Mode: perm, MTime: mtime})
			return nil
		})
	})
	if err != nil {
		return nil, &fs.PathError{Op: "scan", Path: prefix, Err: err}
	}
	return out, nil
}

func (f *FS) AppendFile(name string, data []byte, perm fs.FileMode) error {
	key, err := f.key(name)
	if err != nil {
		return &fs.PathError{Op: "append", Path: name, Err: err}
	}
	if err := f.writable(key); err != nil {
		return &fs.PathError{Op: "append", Path: name, Err: err}
	}
	err = f.db.Update(func(tx *workflowdb.Tx) error {
		mode := perm
		var existing []byte
		if value, ok := tx.Get(Bucket, key); ok {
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
		return tx.Put(Bucket, key, encodeValue(combined, mode, time.Now()))
	})
	if err != nil {
		return &fs.PathError{Op: "append", Path: name, Err: err}
	}
	return nil
}

func (f *FS) CreateExclusive(name string, data []byte, perm fs.FileMode) error {
	key, err := f.key(name)
	if err != nil {
		return &fs.PathError{Op: "create", Path: name, Err: err}
	}
	if err := f.writable(key); err != nil {
		return &fs.PathError{Op: "create", Path: name, Err: err}
	}
	err = f.db.Update(func(tx *workflowdb.Tx) error {
		if _, ok := tx.Get(Bucket, key); ok {
			return fs.ErrExist
		}
		return tx.Put(Bucket, key, encodeValue(data, perm, time.Now()))
	})
	if err != nil {
		return &fs.PathError{Op: "create", Path: name, Err: err}
	}
	return nil
}

func (f *FS) Remove(name string) error {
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
	err = f.db.Update(func(tx *workflowdb.Tx) error {
		removed := false
		if _, ok := tx.Get(Bucket, key); ok {
			if err := tx.Delete(Bucket, key); err != nil {
				return err
			}
			removed = true
		}
		var nested []string
		err := tx.Scan(Bucket, key+"/", func(k string, _ []byte) error {
			nested = append(nested, k)
			return nil
		})
		if err != nil {
			return err
		}
		for _, k := range nested {
			if err := tx.Delete(Bucket, k); err != nil {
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

func (f *FS) MkdirAll(name string, _ fs.FileMode) error {
	if _, err := f.key(name); err != nil {
		return &fs.PathError{Op: "mkdir", Path: name, Err: err}
	}
	return nil
}

func (f *FS) Open(name string) (fs.File, error) {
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

func (f *FS) ReadFile(name string) ([]byte, error) {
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

func (f *FS) ReadDir(name string) ([]fs.DirEntry, error) {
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

func (f *FS) Stat(name string) (fs.FileInfo, error) {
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

func (f *FS) Glob(pattern string) ([]string, error) {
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

func (f *FS) put(name string, data []byte, perm fs.FileMode, op string) error {
	key, err := f.key(name)
	if err != nil {
		return &fs.PathError{Op: op, Path: name, Err: err}
	}
	if err := f.writable(key); err != nil {
		return &fs.PathError{Op: op, Path: name, Err: err}
	}
	err = f.db.Update(func(tx *workflowdb.Tx) error {
		return tx.Put(Bucket, key, encodeValue(data, perm, time.Now()))
	})
	if err != nil {
		return &fs.PathError{Op: op, Path: name, Err: err}
	}
	return nil
}

func (f *FS) writable(key string) error {
	if key == "" {
		return fs.ErrInvalid
	}
	if _, ok := f.overlay.files[key]; ok {
		return ErrReadOnly
	}
	if _, ok := f.overlay.dirs[key]; ok {
		return ErrReadOnly
	}
	if _, ok := f.synthesize(key); ok {
		return ErrReadOnly
	}
	return nil
}

func (f *FS) synthesize(key string) ([]byte, bool) {
	if f.synth == nil {
		return nil, false
	}
	data, ok := f.synth.Synthesize(key)
	if !ok {
		return nil, false
	}
	return bytes.Clone(data), true
}

func (f *FS) readKey(key string) ([]byte, error) {
	if file, ok := f.overlay.files[key]; ok {
		return bytes.Clone(file.data), nil
	}
	if data, ok := f.synthesize(key); ok {
		return data, nil
	}
	var out []byte
	var found bool
	err := f.db.View(func(tx *workflowdb.Tx) error {
		value, ok := tx.Get(Bucket, key)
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

func (f *FS) statKey(key string) (fs.FileInfo, error) {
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
	err := f.db.View(func(tx *workflowdb.Tx) error {
		value, found = tx.Get(Bucket, key)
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

func (f *FS) readDirKey(key string) ([]fs.DirEntry, error) {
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

func (f *FS) children(key string) (map[string]fs.FileInfo, error) {
	prefix := ""
	if key != "" {
		prefix = key + "/"
	}
	out := make(map[string]fs.FileInfo)
	err := f.db.View(func(tx *workflowdb.Tx) error {
		return tx.Scan(Bucket, prefix, func(k string, value []byte) error {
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
	for name, info := range f.overlay.list(key) {
		out[name] = info
	}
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
		return nil, 0, time.Time{}, ErrCorrupt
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
