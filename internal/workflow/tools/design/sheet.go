package design

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"strings"

	"github.com/fogleman/gg"
	xdraw "golang.org/x/image/draw"
)

const (
	lightSurface = "#FFFFFF"
	darkSurface  = "#0B0F19"
	paper        = "#E9ECF1"
)

// Renderer draws HTML as a PNG, width by height pixels on nothing.
type Renderer interface {
	Render(ctx context.Context, html string, width, height int) ([]byte, error)
}

// picture is one SVG to draw at one size.
type picture struct {
	svg  []byte
	w, h int
}

// render draws all pictures in one go, each at its true size, as a browser
// would show it.
func render(ctx context.Context, r Renderer, pictures []picture) ([]image.Image, error) {
	if r == nil {
		return nil, errors.New("this session has no browser to draw with")
	}
	width, height := 1, 0
	var page strings.Builder
	if _, err := page.WriteString(`<!doctype html><style>html,body{margin:0;background:transparent}img{position:absolute;left:0}</style>`); err != nil {
		return nil, err
	}
	places := make([]image.Rectangle, len(pictures))
	for i, p := range pictures {
		places[i] = image.Rect(0, height, p.w, height+p.h)
		// An image can neither run nor load anything, whatever is in it.
		if _, err := fmt.Fprintf(&page, `<img alt="" style="top:%dpx" width="%d" height="%d" src="data:image/svg+xml;base64,%s">`, height, p.w, p.h, base64.StdEncoding.EncodeToString(p.svg)); err != nil {
			return nil, err
		}
		width, height = max(width, p.w), height+p.h
	}
	data, err := r.Render(ctx, page.String(), width, height)
	if err != nil {
		return nil, err
	}
	whole, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("the drawing cannot be read: %w", err)
	}
	if whole.Bounds().Dx() < width || whole.Bounds().Dy() < height {
		return nil, fmt.Errorf("the drawing is %v, and not %d by %d", whole.Bounds(), width, height)
	}
	cut, ok := whole.(interface {
		SubImage(r image.Rectangle) image.Image
	})
	if !ok {
		return nil, errors.New("the drawing cannot be cut up")
	}
	out := make([]image.Image, len(pictures))
	for i, place := range places {
		out[i] = cut.SubImage(place.Add(whole.Bounds().Min))
	}
	return out, nil
}

// weight is where the mass of a drawing is: its middle, as shares of the size,
// and how much of the area it covers.
func weight(img image.Image) (x, y, covered float64) {
	b := img.Bounds()
	var sum float64
	for j := b.Min.Y; j < b.Max.Y; j++ {
		for i := b.Min.X; i < b.Max.X; i++ {
			_, _, _, a := img.At(i, j).RGBA()
			v := float64(a) / 0xffff
			sum += v
			x += v * (float64(i-b.Min.X) + 0.5)
			y += v * (float64(j-b.Min.Y) + 0.5)
		}
	}
	if sum == 0 {
		return 0.5, 0.5, 0
	}
	w, h := float64(b.Dx()), float64(b.Dy())
	return x / sum / w, y / sum / h, sum / (w * h)
}

// enlarge shows the pixels of a small drawing.
func enlarge(img image.Image, times int) image.Image {
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx()*times, b.Dy()*times))
	xdraw.NearestNeighbor.Scale(out, out.Bounds(), img, b, draw.Over, nil)
	return out
}

// sheet is the picture a model judges a design by.
type sheet struct{ *gg.Context }

func newSheet(w, h int) sheet {
	s := sheet{gg.NewContext(w, h)}
	s.SetHexColor(paper)
	s.Clear()
	return s
}

func (s sheet) tile(x, y, w, h float64, surface string) {
	s.SetHexColor(surface)
	s.DrawRectangle(x, y, w, h)
	s.Fill()
}

func (s sheet) label(text string, x, y float64) {
	s.SetHexColor("#475569")
	s.DrawString(text, x, y)
}

// place draws img in the middle of a tile.
func (s sheet) place(img image.Image, x, y, w, h float64) {
	at := image.Pt(int(x+(w-float64(img.Bounds().Dx()))/2), int(y+(h-float64(img.Bounds().Dy()))/2))
	target, ok := s.Image().(draw.Image)
	if !ok {
		return
	}
	draw.Draw(target, image.Rectangle{Min: at, Max: at.Add(img.Bounds().Size())}, img, img.Bounds().Min, draw.Over)
}

func fit(w, h float64, room int) (int, int) {
	scale := float64(room) / math.Max(w, h)
	return max(int(math.Round(w*scale)), 1), max(int(math.Round(h*scale)), 1)
}

func fitIn(w, h, roomW, roomH float64) (int, int) {
	scale := math.Min(roomW/w, roomH/h)
	return max(int(math.Round(w*scale)), 1), max(int(math.Round(h*scale)), 1)
}

// review draws one design as it will be met: large on both surfaces with its
// grid, in one color, at the sizes of a favicon, and with its name.
func review(ctx context.Context, r Renderer, d *drawing) (image.Image, []string, error) {
	versions := map[string][]byte{}
	for _, version := range []string{onLight, onDark, onMono} {
		data, err := d.svg(version, false)
		if err != nil {
			return nil, nil, err
		}
		versions[version] = data
	}
	const large, middle, lockupW, lockupH = 360, 170, 455, 150
	w, h := fit(d.spec.Width, d.spec.Height, large-40)
	mw, mh := fit(d.spec.Width, d.spec.Height, middle-30)
	pictures := []picture{{versions[onLight], w, h}, {versions[onDark], w, h}, {versions[onMono], mw, mh}}
	for _, size := range []int{64, 32, 16} {
		sw, sh := fit(d.spec.Width, d.spec.Height, size)
		pictures = append(pictures, picture{versions[onLight], sw, sh}, picture{versions[onDark], sw, sh})
	}
	if len(d.words) > 0 {
		lw, lh := fitIn(d.lockup.w(), d.lockup.h(), lockupW-40, lockupH-30)
		for _, version := range []string{onLight, onDark} {
			data, err := d.svg(version, true)
			if err != nil {
				return nil, nil, err
			}
			pictures = append(pictures, picture{data, lw, lh})
		}
	}
	images, err := render(ctx, r, pictures)
	if err != nil {
		return nil, nil, err
	}
	const pad, text = 20, 22
	total := pad + text + large + pad + text + 140 + pad
	if len(d.words) > 0 {
		total += text + lockupH + pad
	}
	s := newSheet(pad+(large+pad)*2+middle+pad, total)
	y := float64(pad + text)
	// Large, with the grid and where the weight is.
	for i, surface := range []string{lightSurface, darkSurface} {
		x := float64(pad + i*(large+pad))
		s.label([]string{"on light, with the grid", "on dark"}[i], x, y-7)
		s.tile(x, y, large, large, surface)
		if i == 0 {
			s.grid(x+float64(large-w)/2, y+float64(large-h)/2, float64(w), float64(h))
		}
		s.place(images[i], x, y, large, large)
	}
	cx, cy, covered := weight(images[2])
	left, top := float64(pad)+float64(large-w)/2, y+float64(large-h)/2
	s.cross(left+cx*float64(w), top+cy*float64(h))
	// One color, dark on light and the other way around.
	x := float64(pad + 2*(large+pad))
	s.label("one color", x, y-7)
	s.tile(x, y, middle, middle, lightSurface)
	s.place(images[2], x, y, middle, middle)
	s.tile(x, y+middle+pad, middle, middle, "#000000")
	s.place(tint(images[2], color.White), x, y+middle+pad, middle, middle)
	y += large + pad + text
	s.label("64, 32 and 16 pixels, and the last two enlarged", pad, y-7)
	for i, surface := range []string{lightSurface, darkSurface} {
		x := float64(pad + i*(large+pad+middle/2+pad/2))
		width := float64(large + middle/2 - pad/2)
		s.tile(x, y, width, 140, surface)
		at := x + 10
		for j, zoom := range []int{1, 1, 1} {
			img := enlarge(images[3+j*2+i], zoom)
			s.place(img, at, y, float64(img.Bounds().Dx())+14, 140)
			at += float64(img.Bounds().Dx()) + 14
		}
		for _, j := range []int{1, 2} {
			img := enlarge(images[3+j*2+i], []int{0, 3, 6}[j])
			s.place(img, at, y, float64(img.Bounds().Dx())+14, 140)
			at += float64(img.Bounds().Dx()) + 14
		}
	}
	y += 140 + pad
	if len(d.words) > 0 {
		y += text
		s.label("with the name", pad, y-7)
		half := (float64(s.Width()) - 3*pad) / 2
		for i, surface := range []string{lightSurface, darkSurface} {
			x := pad + float64(i)*(half+pad)
			s.tile(x, y, half, lockupH, surface)
			s.place(images[9+i], x, y, half, lockupH)
		}
	}
	var notes []string
	if off := math.Hypot(cx-0.5, cy-0.5); off > 0.035 {
		notes = append(notes, fmt.Sprintf("its weight (the red cross) is %.0f%% of the width %s and %.0f%% of the height %s of the middle; shift it against that if it looks off balance",
			math.Abs(cx-0.5)*100, side(cx, "left", "right"), math.Abs(cy-0.5)*100, side(cy, "above", "below")))
	}
	if covered < 0.12 {
		notes = append(notes, fmt.Sprintf("it covers only %.0f%% of its area, which looks thin next to other icons", covered*100))
	}
	return s.Image(), notes, nil
}

func side(at float64, low, high string) string {
	if at < 0.5 {
		return low
	}
	return high
}

// grid draws the eighths of the canvas and its middle.
func (s sheet) grid(x, y, w, h float64) {
	s.SetLineWidth(1)
	for i := 0; i <= 8; i++ {
		s.SetHexColor("#DCE3EC")
		if i == 4 {
			s.SetHexColor("#9DB2CE")
		}
		f := float64(i) / 8
		s.DrawLine(math.Round(x+f*w)+0.5, y, math.Round(x+f*w)+0.5, y+h)
		s.DrawLine(x, math.Round(y+f*h)+0.5, x+w, math.Round(y+f*h)+0.5)
		s.Stroke()
	}
}

func (s sheet) cross(x, y float64) {
	s.SetLineWidth(2)
	s.SetHexColor("#EF4444")
	s.DrawLine(x-7, y, x+7, y)
	s.DrawLine(x, y-7, x, y+7)
	s.Stroke()
}

func tint(img image.Image, c color.Color) image.Image {
	out := image.NewRGBA(image.Rect(0, 0, img.Bounds().Dx(), img.Bounds().Dy()))
	draw.DrawMask(out, out.Bounds(), image.NewUniform(c), image.Point{}, img, img.Bounds().Min, draw.Over)
	return out
}

// compare draws several designs side by side, as whoever chooses sees them.
func compare(ctx context.Context, r Renderer, drawings []*drawing) (image.Image, error) {
	const cell, pad, text, strip = 300, 16, 22, 60
	var pictures []picture
	for _, d := range drawings {
		light, err := d.svg(onLight, false)
		if err != nil {
			return nil, err
		}
		dark, err := d.svg(onDark, false)
		if err != nil {
			return nil, err
		}
		w, h := fit(d.spec.Width, d.spec.Height, cell-60)
		sw, sh := fit(d.spec.Width, d.spec.Height, 32)
		tw, th := fit(d.spec.Width, d.spec.Height, 16)
		pictures = append(pictures, picture{light, w, h}, picture{light, sw, sh}, picture{light, tw, th}, picture{dark, sw, sh}, picture{dark, tw, th})
	}
	images, err := render(ctx, r, pictures)
	if err != nil {
		return nil, err
	}
	columns := min(len(drawings), 3)
	rows := (len(drawings) + columns - 1) / columns
	s := newSheet(pad+columns*(cell+pad), pad+rows*(text+cell+strip+pad))
	for i, d := range drawings {
		x, y := float64(pad+i%columns*(cell+pad)), float64(pad+i/columns*(text+cell+strip+pad)+text)
		s.label(fmt.Sprintf("%d. %s", i+1, d.spec.Name), x, y-7)
		s.tile(x, y, cell, cell, lightSurface)
		s.place(images[i*5], x, y, cell, cell)
		for j, surface := range []string{lightSurface, darkSurface} {
			left := x + float64(j*cell/2)
			s.tile(left, y+cell, cell/2, strip, surface)
			s.place(images[i*5+1+j*2], left, y+cell, 80, strip)
			s.place(images[i*5+2+j*2], left+70, y+cell, 60, strip)
		}
	}
	return s.Image(), nil
}

func encodePNG(img image.Image) ([]byte, error) {
	var out bytes.Buffer
	err := png.Encode(&out, img)
	return out.Bytes(), err
}
