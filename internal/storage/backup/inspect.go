package backup

import (
	"context"
	"fmt"
	"path"
	"strings"
)

// Entry is a file in a snapshot.
type Entry struct {
	Path string
	Node Node
}

// List returns what a snapshot holds below a path, up to limit entries; more
// says that there was more.
func (r *Repository) List(ctx context.Context, snap Snapshot, below string, limit int) (entries []Entry, more bool, err error) {
	if err := r.loadIndex(ctx); err != nil {
		return nil, false, err
	}
	below = strings.TrimSuffix(path.Clean("/"+strings.ReplaceAll(strings.Replace(below, ":", "", 1), `\`, "/")), "/")
	var walk func(tree ID, at string) error
	walk = func(tree ID, at string) error {
		nodes, err := r.loadTree(tree)
		if err != nil {
			return err
		}
		for _, node := range nodes {
			if err := ctx.Err(); err != nil {
				return err
			}
			inside := at + "/" + node.Name
			if below != "" && !strings.HasPrefix(inside+"/", below+"/") && !strings.HasPrefix(below, inside+"/") {
				continue
			}
			if strings.HasPrefix(inside+"/", below+"/") || below == "" {
				if len(entries) == limit {
					more = true
					return nil
				}
				entries = append(entries, Entry{Path: inside, Node: node})
			}
			if node.Type == nodeDir && node.Subtree != nil {
				if err := walk(*node.Subtree, inside); err != nil || more {
					return err
				}
			}
		}
		return nil
	}
	if snap.Tree == nil {
		return nil, false, fmt.Errorf("snapshot %s has no tree", snap.ID.Short())
	}
	return entries, more, walk(*snap.Tree, "")
}

// Check looks for what a restore would miss: snapshots whose trees or data
// are not in the index, and packs that the index names but that are gone.
// With readData every pack is read and every blob in it checked.
func (r *Repository) Check(ctx context.Context, readData bool) ([]string, error) {
	if err := r.loadIndex(ctx); err != nil {
		return nil, err
	}
	var problems []string
	report := func(format string, args ...any) {
		if len(problems) < maxSkipped {
			problems = append(problems, fmt.Sprintf(format, args...))
		}
	}
	packs, err := r.list(dataDir)
	if err != nil {
		return nil, err
	}
	present := map[ID]bool{}
	for _, id := range packs {
		present[id] = true
	}
	inPack := map[ID][]ID{}
	for blob, at := range r.index {
		if !present[at.pack] {
			report("pack %s, which holds blob %s, is missing", at.pack.Short(), blob.Short())
		}
		inPack[at.pack] = append(inPack[at.pack], blob)
	}
	snapshots, err := r.Snapshots(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[ID]bool{}
	var walk func(tree ID, at string)
	walk = func(tree ID, at string) {
		if seen[tree] {
			return
		}
		seen[tree] = true
		nodes, err := r.loadTree(tree)
		if err != nil {
			report("%s: %v", at, err)
			return
		}
		for _, node := range nodes {
			for _, id := range node.Content {
				if _, ok := r.index[id]; !ok {
					report("%s/%s: data %s is missing", at, node.Name, id.Short())
				}
			}
			if node.Subtree != nil {
				walk(*node.Subtree, at+"/"+node.Name)
			}
		}
	}
	for _, s := range snapshots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if s.Tree == nil {
			report("snapshot %s has no tree", s.ID.Short())
			continue
		}
		walk(*s.Tree, "snapshot "+s.ID.Short()+":")
	}
	if !readData {
		return problems, nil
	}
	for pack, blobs := range inPack {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !present[pack] {
			continue
		}
		data, err := r.read(r.fileName(dataDir, pack))
		if err != nil {
			report("pack %s: %v", pack.Short(), err)
			continue
		}
		if hash(data) != pack {
			report("pack %s is damaged: its content does not match its name", pack.Short())
			continue
		}
		for _, blob := range blobs {
			at := r.index[blob]
			if int(at.offset)+int(at.length) > len(data) {
				report("blob %s lies beyond the end of pack %s", blob.Short(), pack.Short())
				continue
			}
			if _, err := r.openBlob(blob, at, data[at.offset:at.offset+at.length]); err != nil {
				report("%v", err)
			}
		}
	}
	return problems, nil
}
