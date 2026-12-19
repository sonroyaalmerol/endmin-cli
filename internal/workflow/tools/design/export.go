package design

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/fogleman/gg"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

type file struct {
	name string
	data []byte
}

func (s *Studio) export(ctx context.Context, spec Spec, dir string, replace bool) (string, error) {
	d, err := s.fonts.draw(spec)
	if err != nil {
		return "", fmt.Errorf("%s: %w", spec.Name, err)
	}
	if !s.shown[d.key()] {
		return "", errors.New("this design was not drawn yet, or changed since. Draw it, look at the picture, and export it when it is right")
	}
	if len(s.ideas) < wantedIdeas && !s.asked && d.logo() {
		s.asked = true
		return "", fmt.Errorf("you have drawn %d idea(s) so far, and the first one is rarely the best. Draw at least %d that differ in concept, not only in color or size, in one call, and compare them. If the user asked for exactly this design, export it again", len(s.ideas), wantedIdeas)
	}
	target, err := s.inside(dir)
	if err != nil {
		return "", err
	}
	files, note, err := s.files(ctx, d)
	if err != nil {
		return "", err
	}
	for _, f := range files {
		old, err := os.ReadFile(filepath.Join(target, f.name))
		if errors.Is(err, fs.ErrNotExist) || err == nil && bytes.Equal(old, f.data) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !replace {
			return "", fmt.Errorf("%s is there already and differs; nothing was written. Export with replace to replace it, or into another directory", filepath.ToSlash(filepath.Join(dir, f.name)))
		}
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return "", err
	}
	var list base.TextBuffer
	for _, f := range files {
		if err := fileio.WriteAtomic(filepath.Join(target, f.name), f.data, 0o644); err != nil {
			return "", err
		}
		list.Addf("- %s (%d bytes)\n", filepath.ToSlash(filepath.Join(dir, f.name)), len(f.data))
	}
	return "Exported:\n" + strings.TrimSpace(list.String()) + note, nil
}

// logo says whether the design is a logo or an icon, and not a larger drawing.
func (d *drawing) logo() bool { return near(d.spec.Width, d.spec.Height, 1e-9) && d.spec.Width <= 512 }

func (s *Studio) files(ctx context.Context, d *drawing) ([]file, string, error) {
	var files []file
	name := d.spec.Name
	add := func(suffix, version string, lockup bool) ([]byte, error) {
		data, err := d.svg(version, lockup)
		if err == nil {
			files = append(files, file{name + suffix + ".svg", data})
		}
		return data, err
	}
	mark, err := add("", onLight, false)
	if err != nil {
		return nil, "", err
	}
	if len(d.spec.Dark) > 0 {
		if _, err := add("-dark", onDark, false); err != nil {
			return nil, "", err
		}
	}
	if _, err := add("-mono", onMono, false); err != nil {
		return nil, "", err
	}
	if len(d.words) > 0 {
		if _, err := add("-lockup", onLight, true); err != nil {
			return nil, "", err
		}
		if len(d.spec.Dark) > 0 {
			if _, err := add("-lockup-dark", onDark, true); err != nil {
				return nil, "", err
			}
		}
		if _, err := add("-lockup-mono", onMono, true); err != nil {
			return nil, "", err
		}
	}
	saved, err := json.MarshalIndent(d.spec, "", "  ")
	if err != nil {
		return nil, "", err
	}
	files = append(files, file{name + ".logo.json", append(saved, '\n')})
	if !d.logo() {
		return files, "", nil
	}
	sizes := []int{SmallestIcon, 32, 48, 180, 192, 512}
	pictures := make([]picture, len(sizes))
	for i, size := range sizes {
		pictures[i] = picture{mark, size, size}
	}
	images, err := render(ctx, s.deps.Renderer, pictures)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return files, fmt.Sprintf("\nWithout PNGs and favicon.ico, as they could not be drawn: %v.", err), nil
	}
	var icons []file
	for i, img := range images {
		if sizes[i] == 180 {
			// Phones put this one on black where it is see-through.
			img = onSurface(img)
		}
		data, err := encodePNG(img)
		if err != nil {
			return nil, "", err
		}
		switch sizes[i] {
		case 16, 32, 48:
			icons = append(icons, file{data: data, name: fmt.Sprint(sizes[i])})
		case 180:
			files = append(files, file{"apple-touch-icon.png", data})
		default:
			files = append(files, file{fmt.Sprintf("%s-%d.png", name, sizes[i]), data})
		}
	}
	files = append(files, file{"favicon.ico", ico(icons, []int{16, 32, 48})})
	return files, "\nIn a web page:\n<link rel=\"icon\" href=\"favicon.ico\" sizes=\"32x32\">\n<link rel=\"icon\" href=\"" + name + ".svg\" type=\"image/svg+xml\">\n<link rel=\"apple-touch-icon\" href=\"apple-touch-icon.png\">", nil
}

// onSurface puts a drawing on white, with room around it.
func onSurface(img image.Image) image.Image {
	b := img.Bounds()
	c := gg.NewContext(b.Dx(), b.Dy())
	c.SetHexColor(lightSurface)
	c.Clear()
	const inset = 0.12
	c.ScaleAbout(1-2*inset, 1-2*inset, float64(b.Dx())/2, float64(b.Dy())/2)
	plain := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(plain, plain.Bounds(), img, b.Min, draw.Src)
	c.DrawImage(plain, 0, 0)
	return c.Image()
}

// ico packs PNGs into an icon file.
func ico(icons []file, sizes []int) []byte {
	const header, entry = 6, 16
	out := binary.LittleEndian.AppendUint16(nil, 0)
	out = binary.LittleEndian.AppendUint16(out, 1)
	out = binary.LittleEndian.AppendUint16(out, uint16(len(icons)))
	offset := header + entry*len(icons)
	for i, icon := range icons {
		out = append(out, byte(sizes[i]), byte(sizes[i]), 0, 0)
		out = binary.LittleEndian.AppendUint16(out, 1)
		out = binary.LittleEndian.AppendUint16(out, 32)
		out = binary.LittleEndian.AppendUint32(out, uint32(len(icon.data)))
		out = binary.LittleEndian.AppendUint32(out, uint32(offset))
		offset += len(icon.data)
	}
	for _, icon := range icons {
		out = append(out, icon.data...)
	}
	return out
}

// reviewFile shows an SVG from anywhere on both surfaces and at small sizes.
func reviewFile(ctx context.Context, r Renderer, data []byte, width, height float64) (image.Image, error) {
	const large, pad, text = 480, 20, 22
	w, h := fit(width, height, large-30)
	pictures := []picture{{data, w, h}}
	square := math.Max(width, height)/math.Min(width, height) < 1.5
	if square {
		for _, size := range []int{64, 32, 16} {
			sw, sh := fit(width, height, size)
			pictures = append(pictures, picture{data, sw, sh})
		}
	}
	images, err := render(ctx, r, pictures)
	if err != nil {
		return nil, err
	}
	total := pad + text + h + 30 + pad
	if square {
		total += text + 120 + pad
	}
	s := newSheet(pad+2*(large+pad), total)
	for i, surface := range []string{lightSurface, darkSurface} {
		x, y := float64(pad+i*(large+pad)), float64(pad+text)
		s.label([]string{"on light", "on dark"}[i], x, y-7)
		s.tile(x, y, large, float64(h+30), surface)
		s.place(images[0], x, y, large, float64(h+30))
		if !square {
			continue
		}
		y += float64(h + 30 + pad + text)
		s.label("64, 32 and 16 pixels, and the last enlarged", x, y-7)
		s.tile(x, y, large, 120, surface)
		at := x + 10
		for _, img := range append(append([]image.Image{}, images[1:]...), enlarge(images[3], 6)) {
			s.place(img, at, y, float64(img.Bounds().Dx())+16, 120)
			at += float64(img.Bounds().Dx()) + 16
		}
	}
	return s.Image(), nil
}
