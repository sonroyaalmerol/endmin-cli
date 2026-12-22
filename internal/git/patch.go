package git

import (
	"bytes"
	"slices"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	fdiff "github.com/go-git/go-git/v5/plumbing/format/diff"
	"github.com/go-git/go-git/v5/utils/diff"
	"github.com/sergi/go-diff/diffmatchpatch"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// binarySniff is how much of a file is looked at for a NUL, as git does; it
// stays 8000 bytes so patches match git, unlike fileio.IsBinary's 8 KiB.
const binarySniff = 8000

type patchFile struct {
	name string
	v    Blob
}

func (f patchFile) Hash() plumbing.Hash     { return f.v.Hash }
func (f patchFile) Mode() filemode.FileMode { return f.v.Mode }
func (f patchFile) Path() string            { return f.name }

type chunk struct {
	text string
	op   fdiff.Operation
}

func (c chunk) Content() string       { return c.text }
func (c chunk) Type() fdiff.Operation { return c.op }

type filePatch struct {
	from, to *patchFile
	binary   bool
	chunks   []fdiff.Chunk
}

func (p filePatch) IsBinary() bool { return p.binary }
func (p filePatch) Files() (fdiff.File, fdiff.File) {
	var from, to fdiff.File
	if p.from != nil {
		from = p.from
	}
	if p.to != nil {
		to = p.to
	}
	return from, to
}
func (p filePatch) Chunks() []fdiff.Chunk { return p.chunks }

type patch []filePatch

func (p patch) FilePatches() []fdiff.FilePatch {
	out := make([]fdiff.FilePatch, len(p))
	for i, fp := range p {
		out[i] = fp
	}
	return out
}
func (patch) Message() string { return "" }

func isBinary(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), binarySniff)], 0) >= 0
}

// diffSides is what turns from into to, for the files within paths.
func diffSides(from, to side, paths []string) ([]filePatch, error) {
	var names []string
	for name := range from.files {
		names = append(names, name)
	}
	for name := range to.files {
		names = append(names, name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	var patches []filePatch
	for _, name := range names {
		if !within(name, paths) {
			continue
		}
		a, inFrom := from.files[name]
		b, inTo := to.files[name]
		if inFrom && inTo && a == b {
			continue
		}
		var fp filePatch
		var before, after []byte
		var err error
		if inFrom {
			fp.from = &patchFile{name, a}
			if before, err = from.read(name, a); err != nil {
				return nil, err
			}
		}
		if inTo {
			fp.to = &patchFile{name, b}
			if after, err = to.read(name, b); err != nil {
				return nil, err
			}
		}
		if isBinary(before) || isBinary(after) {
			fp.binary = true
		} else if !bytes.Equal(before, after) {
			for _, d := range diff.Do(string(before), string(after)) {
				op := fdiff.Equal
				switch d.Type {
				case diffmatchpatch.DiffDelete:
					op = fdiff.Delete
				case diffmatchpatch.DiffInsert:
					op = fdiff.Add
				}
				fp.chunks = append(fp.chunks, chunk{d.Text, op})
			}
		}
		patches = append(patches, fp)
	}
	return patches, nil
}

func encode(patches []filePatch) (string, error) {
	return encodeWith(patches, "a/", "b/")
}

func encodeWith(patches []filePatch, src, dst string) (string, error) {
	if len(patches) == 0 {
		return "", nil
	}
	var b bytes.Buffer
	err := fdiff.NewUnifiedEncoder(&b, fdiff.DefaultContextLines).SetSrcPrefix(src).SetDstPrefix(dst).Encode(patch(patches))
	return b.String(), err
}

// Patch is the unified diff, with the prefixes given, and the line counts of
// what turns the files from into the files to; read gives a blob's content.
func Patch(from, to map[string]Blob, read func(Blob) ([]byte, error), src, dst string) (string, []FileStat, error) {
	reader := func(_ string, b Blob) ([]byte, error) { return read(b) }
	patches, err := diffSides(side{files: from, read: reader}, side{files: to, read: reader}, nil)
	if err != nil {
		return "", nil, err
	}
	text, err := encodeWith(patches, src, dst)
	return text, stats(patches), err
}

func lines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

func stats(patches []filePatch) []FileStat {
	if len(patches) == 0 {
		return nil
	}
	out := make([]FileStat, 0, len(patches))
	for _, fp := range patches {
		name := ""
		if fp.to != nil {
			name = fp.to.name
		} else if fp.from != nil {
			name = fp.from.name
		}
		st := FileStat{Path: name, Binary: fp.binary}
		for _, c := range fp.chunks {
			switch c.Type() {
			case fdiff.Add:
				st.Added += lines(c.Content())
			case fdiff.Delete:
				st.Deleted += lines(c.Content())
			}
		}
		out = append(out, st)
	}
	return out
}

// StatText writes stats as git diff --stat does, in short.
func StatText(stats []FileStat) string {
	if len(stats) == 0 {
		return ""
	}
	width := 0
	for _, st := range stats {
		width = max(width, len(st.Path))
	}
	var b base.TextBuffer
	added, deleted := 0, 0
	for _, st := range stats {
		if st.Binary {
			b.Addf(" %-*s | Bin\n", width, st.Path)
			continue
		}
		added, deleted = added+st.Added, deleted+st.Deleted
		b.Addf(" %-*s | %d %s%s\n", width, st.Path, st.Added+st.Deleted, strings.Repeat("+", min(st.Added, 40)), strings.Repeat("-", min(st.Deleted, 40)))
	}
	b.Addf(" %d file%s changed, %d insertion%s(+), %d deletion%s(-)\n", len(stats), base.Plural(len(stats)), added, base.Plural(added), deleted, base.Plural(deleted))
	return b.String()
}

// StatusText writes entries as git status --short --branch does.
func StatusText(branch string, entries []Entry) string {
	var b base.TextBuffer
	if branch != "" {
		b.Addf("## %s\n", branch)
	}
	for _, e := range entries {
		if e.From != "" {
			b.Addf("%c%c %s -> %s\n", e.X, e.Y, e.From, e.Path)
			continue
		}
		b.Addf("%c%c %s\n", e.X, e.Y, e.Path)
	}
	return b.String()
}
