package workflow

import (
	"io/fs"
	"strings"
	"time"
)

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
