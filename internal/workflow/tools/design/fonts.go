package design

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// Text in a design is turned into outlines, so that it looks the same where
// the font is not installed. The fonts are those of the machine and the ones
// that lie in the project.

const (
	maxFontFiles = 4000
	maxFontSize  = 40 << 20
)

type face struct {
	family string
	style  string
	file   string
	index  int
}

func (f face) name() string { return strings.TrimSpace(f.family + " " + f.style) }

type fonts struct {
	project string

	once  sync.Once
	faces []face
}

func fontDirs(project string) []string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	dirs := []string{project}
	switch runtime.GOOS {
	case "windows":
		dirs = append(dirs, filepath.Join(os.Getenv("WINDIR"), "Fonts"), filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "Windows", "Fonts"))
	case "darwin":
		dirs = append(dirs, "/System/Library/Fonts", "/Library/Fonts", filepath.Join(home, "Library", "Fonts"))
	default:
		dirs = append(dirs, "/usr/share/fonts", "/usr/local/share/fonts", filepath.Join(home, ".local", "share", "fonts"), filepath.Join(home, ".fonts"))
	}
	return dirs
}

func (f *fonts) all() []face {
	f.once.Do(func() {
		seen := map[string]bool{}
		files := 0
		for _, dir := range fontDirs(f.project) {
			if dir == "" {
				continue
			}
			err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
				if err != nil {
					return nil // a directory that cannot be read has no fonts for us
				}
				if entry.IsDir() {
					if name := entry.Name(); name == "node_modules" || name == ".git" {
						return filepath.SkipDir
					}
					return nil
				}
				switch strings.ToLower(filepath.Ext(path)) {
				case ".ttf", ".otf", ".ttc", ".otc":
				default:
					return nil
				}
				if files++; files > maxFontFiles {
					return filepath.SkipAll
				}
				for _, found := range readFaces(path) {
					if !seen[found.name()] {
						seen[found.name()] = true
						f.faces = append(f.faces, found)
					}
				}
				return nil
			})
			if err != nil {
				continue
			}
		}
		slices.SortFunc(f.faces, func(a, b face) int { return strings.Compare(a.name(), b.name()) })
	})
	return f.faces
}

// readFaces names the fonts of a file without reading all of it.
func readFaces(path string) (out []face) {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() {
		if err := file.Close(); err != nil {
			out = nil
		}
	}()
	collection, err := sfnt.ParseCollectionReaderAt(file)
	if err != nil {
		return nil
	}
	for i := range collection.NumFonts() {
		parsed, err := collection.Font(i)
		if err != nil {
			continue
		}
		pick := func(ids ...sfnt.NameID) string {
			for _, id := range ids {
				if name, err := parsed.Name(nil, id); err == nil && name != "" {
					return name
				}
			}
			return ""
		}
		found := face{family: pick(sfnt.NameIDTypographicFamily, sfnt.NameIDFamily), style: pick(sfnt.NameIDTypographicSubfamily, sfnt.NameIDSubfamily), file: path, index: i}
		if found.family != "" && !strings.HasPrefix(found.family, ".") {
			out = append(out, found)
		}
	}
	return out
}

// search lists the fonts whose name holds every word of query.
func (f *fonts) search(query string) []string {
	var out []string
	for _, found := range f.all() {
		name := strings.ToLower(found.name())
		if !slices.ContainsFunc(strings.Fields(strings.ToLower(query)), func(word string) bool { return !strings.Contains(name, word) }) {
			out = append(out, found.name())
		}
	}
	return out
}

// families are the names of the font families, without the many that Noto has
// for single scripts.
func (f *fonts) families() []string {
	var out []string
	for _, found := range f.all() {
		words := strings.Fields(found.family)
		if words[0] == "Noto" && len(words) > 2 && !slices.Contains([]string{"Mono", "Display", "Condensed"}, words[2]) {
			continue
		}
		if !slices.Contains(out, found.family) {
			out = append(out, found.family)
		}
	}
	return out[:min(len(out), listedFonts)]
}

func (f *fonts) load(name string) (*sfnt.Font, error) {
	want := strings.ToLower(strings.Join(strings.Fields(name), " "))
	all := f.all()
	index := slices.IndexFunc(all, func(x face) bool { return strings.ToLower(x.name()) == want })
	if index < 0 {
		index = slices.IndexFunc(all, func(x face) bool { return strings.ToLower(x.name()) == want+" regular" })
	}
	if index < 0 {
		similar := f.search(strings.Fields(name + " ")[0])
		hint := "call the fonts action to see which there are"
		if len(similar) > 0 {
			hint = "there is " + strings.Join(similar[:min(len(similar), 8)], ", ")
		}
		return nil, fmt.Errorf("the font %q is not installed and not in the project: %s", name, hint)
	}
	found := all[index]
	info, err := os.Stat(found.file)
	if err != nil {
		return nil, err
	}
	if info.Size() > maxFontSize {
		return nil, fmt.Errorf("the font file %s is too large", found.file)
	}
	data, err := os.ReadFile(found.file)
	if err != nil {
		return nil, err
	}
	collection, err := sfnt.ParseCollection(data)
	if err != nil {
		return nil, err
	}
	return collection.Font(found.index)
}

// outline is text set in a font of size 1 with its baseline at 0: the path,
// the width it advances, and the height of its capitals.
func (f *fonts) outline(text, name string, tracking float64) (p path, width, capital float64, err error) {
	loaded, err := f.load(name)
	if err != nil {
		return nil, 0, 0, err
	}
	var buffer sfnt.Buffer
	const size = 1000
	ppem := fixed.I(size)
	unit := func(v fixed.Int26_6) float64 { return float64(v) / 64 / size }
	at := func(q fixed.Point26_6, x float64) point { return point{unit(q.X) + x, unit(q.Y)} }
	var last sfnt.GlyphIndex
	x := 0.0
	for i, r := range text {
		glyph, err := loaded.GlyphIndex(&buffer, r)
		if err != nil {
			return nil, 0, 0, err
		}
		if glyph == 0 {
			return nil, 0, 0, fmt.Errorf("the font %s has no %q", name, r)
		}
		if i > 0 {
			if kern, err := loaded.Kern(&buffer, last, glyph, ppem, font.HintingNone); err == nil {
				x += unit(kern)
			}
			x += tracking / 1000
		}
		segments, err := loaded.LoadGlyph(&buffer, glyph, ppem, nil)
		if err != nil {
			return nil, 0, 0, fmt.Errorf("the font %s: %q: %w", name, r, err)
		}
		open := false
		for _, s := range segments {
			switch s.Op {
			case sfnt.SegmentOpMoveTo:
				if open {
					p.close()
				}
				p.move(at(s.Args[0], x))
				open = true
			case sfnt.SegmentOpLineTo:
				p.line(at(s.Args[0], x))
			case sfnt.SegmentOpQuadTo:
				p = append(p, segment{op: 'Q', c1: at(s.Args[0], x), to: at(s.Args[1], x)})
			case sfnt.SegmentOpCubeTo:
				p = append(p, segment{op: 'C', c1: at(s.Args[0], x), c2: at(s.Args[1], x), to: at(s.Args[2], x)})
			}
		}
		if open {
			p.close()
		}
		advance, err := loaded.GlyphAdvance(&buffer, glyph, ppem, font.HintingNone)
		if err != nil {
			return nil, 0, 0, err
		}
		x += unit(advance)
		last = glyph
	}
	if len(p) == 0 {
		return nil, 0, 0, errors.New("the text has nothing to draw")
	}
	capital = 0.7
	if glyph, err := loaded.GlyphIndex(&buffer, 'H'); err == nil && glyph != 0 {
		if b, _, err := loaded.GlyphBounds(&buffer, glyph, ppem, font.HintingNone); err == nil && b.Min.Y < 0 {
			capital = -unit(b.Min.Y)
		}
	}
	return p, x, capital, nil
}

// letters is the text of a shape with capitals of height h, its ink centered
// on at.
func (c *compiler) letters(s Shape, at point) (path, error) {
	if strings.TrimSpace(s.Text) == "" || s.Font == "" {
		return nil, errors.New("letters need text and font")
	}
	p, _, capital, err := c.fonts.outline(s.Text, s.Font, 0)
	if err != nil {
		return nil, err
	}
	p = p.apply(transform{scale: s.H / capital})
	center := bounds(p.flatten()).center()
	return p.apply(transform{scale: 1, shift: at.sub(center)}), nil
}
