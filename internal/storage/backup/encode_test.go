package backup

import (
	"encoding/json"
	"io/fs"
	"testing"
	"time"
	"unicode/utf8"
)

// reference is how encoding/json writes a node, as restic writes it.
func reference(n Node) ([]byte, error) {
	type plain Node
	out := plain(n)
	out.Name = quotedName(n.Name)
	out.ModTime, out.AccessTime, out.ChangeTime = fixTime(n.ModTime), fixTime(n.AccessTime), fixTime(n.ChangeTime)
	if !utf8.ValidString(n.LinkTarget) {
		out.LinkTargetRaw = []byte(n.LinkTarget)
	}
	return json.Marshal(out)
}

func FuzzNodesAreWrittenAsEncodingJSONWritesThem(f *testing.F) {
	for _, seed := range []string{"a.txt", "quote\"name", "tab\tname", "<html>&", " x", "\xff\xfe", "ünïcödé", "back\\slash", "\x00"} {
		f.Add(seed, seed, uint64(3), int64(1700000000123456789))
	}
	f.Fuzz(func(t *testing.T, name, link string, size uint64, nanos int64) {
		subtree := hash([]byte(name))
		n := Node{
			Name: name, Type: nodeFile, Mode: fs.FileMode(size) & mask, ModTime: time.Unix(0, nanos).In(time.FixedZone("x", int(size%50000))),
			AccessTime: time.Unix(0, nanos/2), ChangeTime: time.Unix(0, nanos/3).UTC(), UID: uint32(size), User: link, Group: name,
			Inode: size, Size: size / 2, LinkTarget: link, Content: []ID{subtree, hash([]byte(link))},
		}
		if size%3 == 0 {
			n.Content, n.Subtree = nil, &subtree
		}
		want, err := reference(n)
		if err != nil {
			t.Skip(err)
		}
		if got := appendNode(nil, &n); string(got) != string(want) {
			t.Fatalf("appendNode wrote\n%s\nencoding/json writes\n%s", got, want)
		}
	})
}
