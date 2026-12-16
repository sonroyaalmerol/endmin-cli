package design

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"strings"

	svg "github.com/ajstarks/svgo/float"
)

// The versions of a design that are drawn and exported.
const (
	onLight = "light"
	onDark  = "dark"
	onMono  = "mono"
)

// drawing is a compiled design.
type drawing struct {
	spec  Spec
	mark  []item
	words []item // the wordmark, placed for the lockup
	// lockup is the size of mark and wordmark together, and shift where the
	// mark lies in it.
	lockup box
}

func (f *fonts) draw(spec Spec) (*drawing, error) {
	if err := spec.check(); err != nil {
		return nil, err
	}
	c := &compiler{fonts: f}
	mark, err := c.compile(spec.Shapes, "shapes", spec.Palette)
	if err != nil {
		return nil, err
	}
	d := &drawing{spec: spec, mark: mark}
	canvas := box{max: point{spec.Width, spec.Height}}
	ink := emptyBox()
	for _, it := range mark {
		b := it.box()
		if len(it.clips) == 0 && !canvas.grow(0.01).union(b).same(canvas.grow(0.01)) {
			return nil, fmt.Errorf("a %s shape covers x %s to %s and y %s to %s, outside the %s by %s canvas; move or scale it",
				it.fill, number(b.min.x), number(b.max.x), number(b.min.y), number(b.max.y), number(spec.Width), number(spec.Height))
		}
		ink = ink.union(b)
	}
	d.lockup = canvas
	if w := spec.Wordmark; w != nil {
		p, _, capital, err := f.outline(w.Text, w.Font, w.Tracking)
		if err != nil {
			return nil, fmt.Errorf("wordmark: %w", err)
		}
		// Capitals are as high as asked, whatever the font's own proportions.
		scale := spec.Height * w.Height / capital
		p = p.apply(transform{scale: scale})
		b := bounds(p.flatten())
		capitals := capital * scale
		gap := spec.Height * w.Gap
		var to point
		if w.Below {
			to = point{ink.center().x - b.center().x, ink.max.y + gap + capitals}
		} else {
			// The capitals, not the descenders, sit in the mark's middle.
			to = point{ink.max.x + gap - b.min.x, ink.center().y + capitals/2}
		}
		p = p.apply(transform{scale: 1, shift: to})
		word := item{path: p, polygons: p.flatten(), fill: w.Fill}
		d.words = []item{word}
		// The space around stays what the mark has on its own.
		margin := math.Max(0, math.Min(math.Min(ink.min.x, ink.min.y), math.Min(spec.Width-ink.max.x, spec.Height-ink.max.y)))
		d.lockup = ink.union(word.box()).grow(margin)
	}
	return d, nil
}

// ink is what the mark covers.
func (d *drawing) ink() box {
	b := emptyBox()
	for _, it := range d.mark {
		b = b.union(it.box())
	}
	return b
}

// palette is the colors of a version; mono draws everything in one.
func (d *drawing) palette(version string) map[string]Color {
	out := make(map[string]Color, len(d.spec.Palette))
	for name, color := range d.spec.Palette {
		out[name] = color
		if replaced, ok := d.spec.Dark[name]; ok && version == onDark {
			out[name] = replaced
		}
		if version == onMono {
			out[name] = Color{Hex: "#000000"}
		}
	}
	return out
}

// svg writes one version, of the mark alone or with its wordmark.
func (d *drawing) svg(version string, lockup bool) ([]byte, error) {
	items, size := d.mark, box{max: point{d.spec.Width, d.spec.Height}}
	if lockup && len(d.words) > 0 {
		items, size = append(slices.Clone(d.mark), d.words...), d.lockup
		shift := transform{scale: 1, shift: point{-size.min.x, -size.min.y}}
		items = move(items, shift)
	}
	if version == onMono {
		items = d.mono(items)
	}
	w := &writer{palette: d.palette(version), size: size, gradients: map[string]string{}}
	var out bytes.Buffer
	w.canvas = svg.New(&out)
	w.canvas.Decimals = 2
	w.canvas.Startview(size.w(), size.h(), 0, 0, size.w(), size.h())
	title := d.spec.Name
	if d.spec.Wordmark != nil {
		title = d.spec.Wordmark.Text
	}
	w.canvas.Title(title)
	w.definitions(items)
	for i, it := range items {
		w.paint(i, it)
	}
	w.canvas.End()
	clean, _, err := sanitize(out.Bytes())
	return clean, err
}

// mono turns the parts in the colors of mono_cut into gaps, so that a design
// of several colors still reads in one.
func (d *drawing) mono(items []item) []item {
	var out []item
	for _, it := range items {
		if !slices.Contains(d.spec.MonoCut, it.fill) {
			out = append(out, it)
			continue
		}
		for i := range out {
			out[i] = carve(out[i], []item{it}, false)
		}
	}
	return out
}

type writer struct {
	canvas    *svg.SVG
	palette   map[string]Color
	size      box
	gradients map[string]string
}

func (w *writer) definitions(items []item) {
	var used []string
	needed := false
	for _, it := range items {
		if color := w.palette[it.fill]; color.Hex == "" && !slices.Contains(used, it.fill) {
			used = append(used, it.fill)
		}
		needed = needed || len(it.masks) > 0 || len(it.clips) > 0
	}
	if len(used) == 0 && !needed {
		return
	}
	w.canvas.Def()
	for _, name := range used {
		color := w.palette[name]
		w.gradients[name] = "g-" + name
		// Across the box of the shape, at the angle given.
		sin, cos := math.Sincos(radians(color.Angle))
		reach := 50 * (math.Abs(cos) + math.Abs(sin))
		at := func(v float64) uint8 { return uint8(clamp(math.Round(v), 0, 100)) }
		w.canvas.LinearGradient(w.gradients[name], at(50-cos*reach), at(50-sin*reach), at(50+cos*reach), at(50+sin*reach),
			[]svg.Offcolor{{Offset: 0, Color: color.From, Opacity: 1}, {Offset: 100, Color: color.To, Opacity: 1}})
	}
	for i, it := range items {
		for j, clip := range it.clips {
			w.canvas.ClipPath(fmt.Sprintf(`id="c%d-%d"`, i, j))
			w.canvas.Path(clip.String())
			w.canvas.ClipEnd()
		}
		if len(it.masks) > 0 {
			w.canvas.Mask(fmt.Sprintf("m%d", i), 0, 0, w.size.w(), w.size.h(), `maskUnits="userSpaceOnUse"`)
			w.canvas.Rect(0, 0, w.size.w(), w.size.h(), `fill="#fff"`)
			for _, mask := range it.masks {
				w.canvas.Path(mask.String(), `fill="#000"`)
			}
			w.canvas.MaskEnd()
		}
	}
	w.canvas.DefEnd()
}

func (w *writer) paint(i int, it item) {
	color := w.palette[it.fill].Hex
	if id, ok := w.gradients[it.fill]; ok {
		color = "url(#" + id + ")"
	}
	attributes := []string{fmt.Sprintf(`fill=%q`, color)}
	if it.stroke > 0 {
		attributes = []string{`fill="none"`, fmt.Sprintf(`stroke=%q`, color), fmt.Sprintf(`stroke-width=%q`, number(it.stroke))}
		if it.round {
			attributes = append(attributes, `stroke-linecap="round"`, `stroke-linejoin="round"`)
		}
	}
	d := it.path
	if len(it.holes) > 0 {
		d = slices.Clone(d)
		for _, hole := range it.holes {
			d = append(d, hole...)
		}
		attributes = append(attributes, `fill-rule="evenodd"`)
	}
	if it.opacity > 0 && it.opacity < 1 {
		attributes = append(attributes, fmt.Sprintf(`opacity=%q`, number(it.opacity)))
	}
	if len(it.masks) > 0 {
		attributes = append(attributes, fmt.Sprintf(`mask="url(#m%d)"`, i))
	}
	// An element takes one clip, so more of them are nested.
	for j := range it.clips {
		w.canvas.Group(fmt.Sprintf(`clip-path="url(#c%d-%d)"`, i, j))
	}
	w.canvas.Path(d.String(), attributes...)
	for range it.clips {
		w.canvas.Gend()
	}
}

// betweenPixels names the straight edges that a 16 pixel favicon cannot draw
// sharply.
func (d *drawing) betweenPixels() string {
	pixel := d.spec.Width / 16
	for _, it := range d.mark {
		for _, polygon := range it.polygons {
			for i, a := range polygon {
				b := polygon[(i+1)%len(polygon)]
				length, at, axis := math.Abs(b.x-a.x), a.y, "y"
				if near(a.x, b.x, 1e-6) {
					length, at, axis = math.Abs(b.y-a.y), a.x, "x"
				} else if !near(a.y, b.y, 1e-6) {
					continue
				}
				if length < 4*pixel || it.stroke > 0 || near(at/pixel, math.Round(at/pixel), 0.05) {
					continue
				}
				return fmt.Sprintf("a long straight edge at %s %s falls between two pixels of a 16 pixel favicon and looks blurred there; %s as multiples of %s stay sharp", axis, number(at), axis, number(pixel))
			}
		}
	}
	return ""
}

// problems are what a careful designer would send back, from the geometry and
// the colors alone.
func (d *drawing) problems() []string {
	var out []string
	grid := math.Max(d.spec.Width, d.spec.Height)
	square := near(d.spec.Width, d.spec.Height, 1e-9)
	ink := d.ink()
	if off := ink.center().sub(point{d.spec.Width / 2, d.spec.Height / 2}); off.len() > grid*0.02 {
		out = append(out, fmt.Sprintf("the mark sits off center by %s, %s; add -(that) to x and y, unless its weight calls for it", number(off.x), number(off.y)))
	}
	if square {
		if margin := math.Min(math.Min(ink.min.x, ink.min.y), math.Min(d.spec.Width-ink.max.x, d.spec.Height-ink.max.y)); margin > grid*0.2 {
			out = append(out, fmt.Sprintf("the mark leaves %s of %s empty on its closest side; let it fill the grid more, or it looks small next to others", number(margin), number(grid)))
		}
		thinnest := math.Inf(1)
		nodes, masks := 0, 0
		for _, it := range d.mark {
			if it.stroke > 0 {
				thinnest = math.Min(thinnest, it.stroke)
			} else {
				b := bounds(it.polygons)
				thinnest = math.Min(thinnest, math.Min(b.w(), b.h()))
			}
			nodes += it.path.nodes()
			for _, hole := range it.holes {
				nodes += hole.nodes()
			}
			masks += len(it.masks)
		}
		if pixels := thinnest * 16 / grid; pixels < 1 {
			out = append(out, fmt.Sprintf("the thinnest part is %s wide, %.1f pixels in a 16 pixel favicon, where it disappears; at least %s stays visible", number(thinnest), pixels, number(grid/16)))
		}
		if len(d.mark) > 12 || nodes > 120 {
			out = append(out, fmt.Sprintf("%d shapes with %d points are a lot for a logo; take away what nobody would miss", len(d.mark), nodes))
		}
		if blurred := d.betweenPixels(); blurred != "" {
			out = append(out, blurred)
		}
		if masks > 0 {
			out = append(out, fmt.Sprintf("%d cuts cross an edge and need a mask, which some plotters and Android icons cannot read; fine for the web", masks))
		}
	}
	used := map[string]bool{}
	for _, it := range append(slices.Clone(d.mark), d.words...) {
		used[it.fill] = true
	}
	for _, name := range names(d.spec.Palette) {
		if !used[name] {
			out = append(out, fmt.Sprintf("nothing uses the color %s", name))
		}
	}
	if len(used) > 4 {
		out = append(out, fmt.Sprintf("%d colors; most good logos have one to three", len(used)))
	}
	for _, surface := range []struct{ version, hex string }{{onLight, lightSurface}, {onDark, darkSurface}} {
		best := 0.0
		var faint []string
		palette := d.palette(surface.version)
		for _, name := range names(d.spec.Palette) {
			if !used[name] {
				continue
			}
			color := palette[name]
			ratio := contrast(color.Hex+color.From, surface.hex)
			if color.Hex == "" {
				ratio = math.Max(ratio, contrast(color.To, surface.hex))
			}
			best = math.Max(best, ratio)
			if ratio < 3 {
				faint = append(faint, fmt.Sprintf("%s (%.1f:1)", name, ratio))
			}
		}
		if len(faint) > 0 && (best < 3 || surface.version == onDark && len(d.spec.Dark) == 0) {
			fix := "choose darker ones"
			if surface.version == onDark {
				fix = "give lighter ones under dark"
			}
			out = append(out, fmt.Sprintf("hard to see on a %s surface: %s; %s", surface.version, strings.Join(faint, ", "), fix))
		}
	}
	return out
}
