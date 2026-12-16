package backup

import (
	"encoding/json"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Node is an entry of a tree, as restic writes it.
type Node struct {
	Name          string      `json:"name"`
	Type          string      `json:"type"`
	Mode          fs.FileMode `json:"mode,omitempty"`
	ModTime       time.Time   `json:"mtime"`
	AccessTime    time.Time   `json:"atime"`
	ChangeTime    time.Time   `json:"ctime"`
	UID           uint32      `json:"uid"`
	GID           uint32      `json:"gid"`
	User          string      `json:"user,omitempty"`
	Group         string      `json:"group,omitempty"`
	Inode         uint64      `json:"inode,omitempty"`
	DeviceID      uint64      `json:"device_id,omitempty"`
	Size          uint64      `json:"size,omitempty"`
	Links         uint64      `json:"links,omitempty"`
	LinkTarget    string      `json:"linktarget,omitempty"`
	LinkTargetRaw []byte      `json:"linktarget_raw,omitempty"`
	Content       []ID        `json:"content"`
	Subtree       *ID         `json:"subtree,omitempty"`
}

// The types of nodes that are backed up.
const (
	nodeFile    = "file"
	nodeDir     = "dir"
	nodeSymlink = "symlink"
)

// mask is what restic keeps of a mode.
const mask = fs.ModePerm | fs.ModeType | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky

func (n Node) MarshalJSON() ([]byte, error) {
	type plain Node
	out := plain(n)
	quoted := strconv.Quote(n.Name)
	out.Name = quoted[1 : len(quoted)-1]
	out.ModTime, out.AccessTime, out.ChangeTime = fixTime(n.ModTime), fixTime(n.AccessTime), fixTime(n.ChangeTime)
	if !utf8.ValidString(n.LinkTarget) {
		out.LinkTargetRaw = []byte(n.LinkTarget)
	}
	return json.Marshal(out)
}

func (n *Node) UnmarshalJSON(data []byte) error {
	type plain Node
	if err := json.Unmarshal(data, (*plain)(n)); err != nil {
		return err
	}
	name, err := strconv.Unquote(`"` + n.Name + `"`)
	if err != nil {
		return err
	}
	n.Name = name
	if n.LinkTargetRaw != nil {
		n.LinkTarget, n.LinkTargetRaw = string(n.LinkTargetRaw), nil
	}
	return nil
}

// fixTime keeps a time within what JSON can hold, as restic does.
func fixTime(t time.Time) time.Time {
	switch {
	case t.Year() < 0:
		return time.Date(0, 1, 1, 0, 0, 0, 0, t.Location())
	case t.Year() > 9999:
		return time.Date(9999, 12, 31, 23, 59, 59, 999999999, t.Location())
	}
	return t
}

// encodeTree writes nodes sorted by name, byte for byte as restic does, so
// that the same folder is the same blob.
func encodeTree(nodes []Node) ([]byte, error) {
	slices.SortFunc(nodes, func(a, b Node) int { return strings.Compare(a.Name, b.Name) })
	out := []byte(`{"nodes":[`)
	for i, node := range nodes {
		if i > 0 {
			out = append(out, ',')
		}
		data, err := json.Marshal(node)
		if err != nil {
			return nil, err
		}
		out = append(out, data...)
	}
	return append(out, "]}\n"...), nil
}

type tree struct {
	Nodes []Node `json:"nodes"`
}

func (r *Repository) loadTree(id ID) ([]Node, error) {
	data, err := r.loadBlob(id)
	if err != nil {
		return nil, err
	}
	var t tree
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, err
	}
	return t.Nodes, nil
}
