package design

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Spec is one design: geometry on a grid, in the colors of a palette. It has
// no free SVG in it, so it cannot describe a broken file.
type Spec struct {
	Name   string  `json:"name"`
	Width  float64 `json:"width,omitempty"`
	Height float64 `json:"height,omitempty"`
	// Palette names the colors; shapes use the names.
	Palette map[string]Color `json:"palette"`
	// Dark replaces colors on dark surfaces.
	Dark map[string]Color `json:"dark,omitempty"`
	// MonoCut are the colors that become gaps in the version of one color.
	MonoCut  []string  `json:"mono_cut,omitempty"`
	Shapes   []Shape   `json:"shapes"`
	Wordmark *Wordmark `json:"wordmark,omitempty"`
}

// Color is a hex color, or a gradient between two.
type Color struct {
	Hex   string  `json:"hex,omitempty"`
	From  string  `json:"from,omitempty"`
	To    string  `json:"to,omitempty"`
	Angle float64 `json:"angle,omitempty"`
}

// Shape is one part of the design. Which fields count depends on Kind.
type Shape struct {
	Kind string `json:"shape"`
	// Op is add, cut or clip: cut takes the shape out of everything before it
	// in its group, clip keeps only what is inside it.
	Op      string       `json:"op,omitempty"`
	Fill    string       `json:"fill,omitempty"`
	Opacity float64      `json:"opacity,omitempty"`
	X       float64      `json:"x,omitempty"`
	Y       float64      `json:"y,omitempty"`
	R       float64      `json:"r,omitempty"`
	W       float64      `json:"w,omitempty"`
	H       float64      `json:"h,omitempty"`
	Inner   float64      `json:"inner,omitempty"`
	Width   float64      `json:"width,omitempty"`
	Corner  float64      `json:"corner,omitempty"`
	Sides   int          `json:"sides,omitempty"`
	From    float64      `json:"from,omitempty"`
	To      float64      `json:"to,omitempty"`
	Round   bool         `json:"round,omitempty"`
	Closed  bool         `json:"closed,omitempty"`
	Points  [][2]float64 `json:"points,omitempty"`
	D       string       `json:"d,omitempty"`
	Text    string       `json:"text,omitempty"`
	Font    string       `json:"font,omitempty"`
	Shapes  []Shape      `json:"shapes,omitempty"`
	Rotate  float64      `json:"rotate,omitempty"`
	Scale   float64      `json:"scale,omitempty"`
	Repeat  int          `json:"repeat,omitempty"`
	Step    float64      `json:"step,omitempty"`
	About   *[2]float64  `json:"about,omitempty"`
	Mirror  string       `json:"mirror,omitempty"`
}

// Wordmark is the name set beside or below the mark, as outlines.
type Wordmark struct {
	Text     string  `json:"text"`
	Font     string  `json:"font"`
	Fill     string  `json:"fill"`
	Tracking float64 `json:"tracking,omitempty"` // thousandths of the font size
	// Height is that of the capitals, as a share of the mark's height.
	Height float64 `json:"height,omitempty"`
	Gap    float64 `json:"gap,omitempty"` // share of the mark's height
	Below  bool    `json:"below,omitempty"`
}

const (
	defaultSize = 64

	defaultWordmarkHeight = 0.5
	defaultWordmarkGap    = 0.28

	maxSize   = 4096
	maxShapes = 400
)

var (
	nameRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
	tokenRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,30}$`)
	hexRe   = regexp.MustCompile(`^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)
)

// item is a shape as it is painted: one path, in one color.
type item struct {
	path     path
	polygons [][]point
	fill     string
	opacity  float64
	// stroke is the width of an open line; 0 fills the path.
	stroke float64
	round  bool
	// holes are cut out of the path itself, as they lie within it. masks are
	// cut out with a mask, and clips keep what is inside.
	holes []path
	masks []path
	clips []path
	// text is set for letters, which keep their own counters.
	overlapping bool
}

func (i item) box() box { return bounds(i.polygons).grow(i.stroke / 2) }

type compiler struct {
	fonts *fonts
	count int
}

// compile turns shapes into what is painted.
func (c *compiler) compile(shapes []Shape, at string, palette map[string]Color) ([]item, error) {
	var items []item
	for i, shape := range shapes {
		where := fmt.Sprintf("%s[%d] (%s)", at, i, shape.Kind)
		made, err := c.shape(shape, where, palette)
		if err != nil {
			return nil, err
		}
		if made, err = copies(made, shape); err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		if c.count += len(made); c.count > maxShapes {
			return nil, fmt.Errorf("%s: more than %d shapes; a logo needs a handful, and repeat and mirror draw the rest", where, maxShapes)
		}
		switch shape.Op {
		case "", "add":
			items = append(items, made...)
		case "cut", "clip":
			if len(items) == 0 {
				return nil, fmt.Errorf("%s: there is nothing before it in this group to %s", where, shape.Op)
			}
			for j := range items {
				items[j] = carve(items[j], made, shape.Op == "clip")
			}
		default:
			return nil, fmt.Errorf("%s: op is add, cut or clip, not %q", where, shape.Op)
		}
	}
	return items, nil
}

// carve cuts shapes out of it, or keeps only what is inside them.
func carve(it item, shapes []item, clip bool) item {
	if clip {
		var all path
		for _, s := range shapes {
			all = append(all, s.path...)
		}
		it.clips = append(slices.Clone(it.clips), all)
		return it
	}
	for _, s := range shapes {
		if !it.box().overlaps(s.box()) {
			continue
		}
		free := true
		for _, hole := range it.holes {
			free = free && !bounds(hole.flatten()).overlaps(s.box())
		}
		// A hole in the path itself is what every program understands; only
		// what crosses the edge needs a mask.
		if it.stroke == 0 && s.stroke == 0 && free && !it.overlapping && !s.overlapping && within(s.polygons, it.polygons) {
			it.holes = append(slices.Clone(it.holes), s.path)
		} else {
			it.masks = append(slices.Clone(it.masks), s.outline())
		}
	}
	return it
}

// outline is the area an item covers, for a mask.
func (i item) outline() path { return i.path }

// copies applies what places a shape: scale and turn, then mirror and repeat.
func copies(items []item, s Shape) ([]item, error) {
	all := emptyBox()
	for _, it := range items {
		all = all.union(bounds(it.polygons))
	}
	about := all.center()
	if s.About != nil {
		about = point{s.About[0], s.About[1]}
	}
	if s.Scale < 0 || s.Repeat < 0 || s.Repeat > 72 {
		return nil, errors.New("scale has to be above 0, and repeat at most 72")
	}
	if scale := s.Scale; s.Rotate != 0 || scale != 0 && scale != 1 {
		if scale == 0 {
			scale = 1
		}
		t := transform{angle: s.Rotate, scale: scale}
		t.shift = about.sub(t.point(about))
		items = move(items, t)
	}
	if s.Repeat > 1 {
		if s.About == nil {
			return nil, errors.New("repeat turns copies about a point: give it as about, such as the middle of the grid")
		}
		step := s.Step
		if step == 0 {
			step = 360 / float64(s.Repeat)
		}
		first := items
		for n := 1; n < s.Repeat; n++ {
			items = append(slices.Clone(items), move(first, around(about, step*float64(n)))...)
		}
	}
	if s.Mirror != "" {
		if s.About == nil {
			return nil, errors.New("mirror needs the point the axis goes through, as about")
		}
		var t transform
		switch s.Mirror {
		case "x":
			t = acrossVertical(about.x)
		case "y":
			t = acrossHorizontal(about.y)
		default:
			return nil, fmt.Errorf("mirror is x (left to right) or y (top to bottom), not %q", s.Mirror)
		}
		items = append(slices.Clone(items), move(items, t)...)
	}
	return items, nil
}

func move(items []item, t transform) []item {
	paths := func(list []path) []path {
		out := make([]path, len(list))
		for i, p := range list {
			out[i] = p.apply(t)
		}
		return out
	}
	out := make([]item, len(items))
	for i, it := range items {
		it.path = it.path.apply(t)
		it.polygons = it.path.flatten()
		it.stroke *= t.scale
		it.holes, it.masks, it.clips = paths(it.holes), paths(it.masks), paths(it.clips)
		out[i] = it
	}
	return out
}

func (c *compiler) shape(s Shape, where string, palette map[string]Color) ([]item, error) {
	fail := func(format string, args ...any) ([]item, error) {
		return nil, fmt.Errorf(where+": "+format, args...)
	}
	adds := s.Op == "" || s.Op == "add"
	if s.Kind == "group" {
		if len(s.Shapes) == 0 {
			return fail("a group needs shapes")
		}
		return c.compile(s.Shapes, where+".shapes", palette)
	}
	if adds {
		if _, ok := palette[s.Fill]; !ok {
			return fail("fill is one of the palette's names (%s), not %q", strings.Join(names(palette), ", "), s.Fill)
		}
	}
	if s.Opacity < 0 || s.Opacity > 1 {
		return fail("opacity is between 0 and 1")
	}
	made := item{fill: s.Fill, opacity: s.Opacity}
	at := point{s.X, s.Y}
	needs := func(values map[string]float64) error {
		for _, name := range []string{"r", "w", "h", "width", "inner"} {
			if v, ok := values[name]; ok && v <= 0 {
				return fmt.Errorf("%s: it needs %s above 0", where, name)
			}
		}
		return nil
	}
	var err error
	switch s.Kind {
	case "circle":
		err = needs(map[string]float64{"r": s.R})
		made.path = circle(at, s.R)
	case "ellipse":
		err = needs(map[string]float64{"w": s.W, "h": s.H})
		made.path = ellipse(at, s.W/2, s.H/2)
	case "ring":
		if err = needs(map[string]float64{"r": s.R, "width": s.Width}); err == nil && s.Width >= s.R {
			return fail("the ring's width %s has to be below its radius %s", number(s.Width), number(s.R))
		}
		made.path = circle(at, s.R)
		made.holes = []path{circle(at, s.R-s.Width)}
	case "arc":
		if err = needs(map[string]float64{"r": s.R, "width": s.Width}); err == nil && s.Width >= s.R {
			return fail("the arc's width has to be below its radius")
		}
		if sweep := s.To - s.From; sweep <= 0 || sweep >= 360 {
			return fail("an arc goes clockwise from one angle to a larger one, less than 360 on; a ring goes all around")
		}
		made.path = band(at, s.R, s.Width, s.From, s.To, s.Round)
	case "rect":
		err = needs(map[string]float64{"w": s.W, "h": s.H})
		made.path = rounded([]point{at, {s.X + s.W, s.Y}, {s.X + s.W, s.Y + s.H}, {s.X, s.Y + s.H}}, s.Corner)
	case "polygon":
		points := at2(s.Points)
		if len(points) == 0 {
			if err = needs(map[string]float64{"r": s.R}); err == nil && (s.Sides < 3 || s.Sides > 60) {
				return fail("give points, or a regular polygon's center, r and 3 to 60 sides")
			}
			for i := range s.Sides {
				points = append(points, polar(at, s.R, 2*math.Pi*float64(i)/float64(s.Sides)-math.Pi/2))
			}
		}
		if err == nil && len(points) < 3 {
			return fail("a polygon has at least 3 points")
		}
		made.path = rounded(points, s.Corner)
	case "star":
		if err = needs(map[string]float64{"r": s.R, "inner": s.Inner}); err == nil && (s.Sides < 3 || s.Sides > 60 || s.Inner >= s.R) {
			return fail("a star has 3 to 60 sides, and inner below r")
		}
		var points []point
		for i := range s.Sides * 2 {
			r := s.R
			if i%2 == 1 {
				r = s.Inner
			}
			points = append(points, polar(at, r, math.Pi*float64(i)/float64(s.Sides)-math.Pi/2))
		}
		made.path = rounded(points, s.Corner)
	case "petal":
		// Two arcs of one circle that meet in two tips, w wide and h long.
		if err = needs(map[string]float64{"w": s.W, "h": s.H}); err == nil && s.W > s.H {
			return fail("a petal is longer (h) than it is wide (w)")
		}
		r := (s.W*s.W/4 + s.H*s.H/4) / s.W
		top, bottom := point{s.X, s.Y - s.H/2}, point{s.X, s.Y + s.H/2}
		made.path.move(top)
		made.path.arc(r, false, true, bottom)
		made.path.arc(r, false, true, top)
		made.path.close()
	case "crescent":
		if made.path, err = crescent(at, s.R, s.Inner, s.W); err != nil {
			return fail("%v", err)
		}
	case "line":
		points := at2(s.Points)
		if err = needs(map[string]float64{"width": s.Width}); err == nil && len(points) < 2 {
			return fail("a line has at least 2 points")
		}
		made.path = corners(points, s.Corner, s.Closed)
		made.stroke, made.round = s.Width, s.Round
	case "path":
		if made.path, err = parsePath(s.D); err != nil {
			return fail("%v", err)
		}
		made.stroke, made.round = s.Width, s.Round
	case "letters":
		if err = needs(map[string]float64{"h": s.H}); err == nil {
			made.path, err = c.letters(s, at)
		}
		if err != nil {
			return fail("%v", err)
		}
	case "":
		return fail("shape is missing")
	default:
		return fail("there is no such shape; use %s", strings.Join(shapeKinds, ", "))
	}
	if err != nil {
		return nil, err
	}
	made.polygons = made.path.flatten()
	if made.stroke == 0 {
		made.overlapping = !plain(made.polygons)
	}
	return []item{made}, nil
}

var shapeKinds = []string{"circle", "ellipse", "ring", "arc", "rect", "polygon", "star", "petal", "crescent", "line", "path", "letters", "group"}

func at2(points [][2]float64) []point {
	out := make([]point, len(points))
	for i, p := range points {
		out[i] = point{p[0], p[1]}
	}
	return out
}

// band is an arc of a ring as a filled shape, 0 degrees at the top.
func band(c point, r, width, from, to float64, round bool) path {
	a, b := radians(from-90), radians(to-90)
	large := to-from > 180
	var p path
	p.move(polar(c, r, a))
	p.arc(r, large, true, polar(c, r, b))
	if round {
		p.arc(width/2, false, true, polar(c, r-width, b))
	} else {
		p.line(polar(c, r-width, b))
	}
	p.arc(r-width, large, false, polar(c, r-width, a))
	if round {
		p.arc(width/2, false, true, polar(c, r, a))
	}
	p.close()
	return p
}

// crescent is a disc of radius r without one of radius inner whose center is
// shift to the right.
func crescent(c point, r, inner, shift float64) (path, error) {
	if r <= 0 || inner <= 0 || shift <= 0 || shift >= r+inner || shift <= math.Abs(r-inner) {
		return nil, errors.New("a crescent is a disc of radius r without one of radius inner whose center is w to the right; their edges have to cross")
	}
	x := (shift*shift + r*r - inner*inner) / (2 * shift)
	y := math.Sqrt(r*r - x*x)
	top, bottom := c.add(point{x, -y}), c.add(point{x, y})
	var p path
	p.move(top)
	p.arc(r, x > 0, false, bottom)
	p.arc(inner, x > shift, true, top)
	p.close()
	return p, nil
}

// corners is the line through points with its corners rounded.
func corners(points []point, r float64, closed bool) path {
	if closed {
		return rounded(points, r)
	}
	var p path
	p.move(points[0])
	for i := 1; i < len(points)-1; i++ {
		// The corner as rounded draws it: a line to it and its arc.
		corner := rounded([]point{points[i-1], points[i], points[i+1]}, r)
		for j, s := range corner {
			if j > 0 && s.op == 'L' {
				p = append(p, s)
				if j+1 < len(corner) && corner[j+1].op == 'A' {
					p = append(p, corner[j+1])
				}
				break
			}
		}
	}
	p.line(points[len(points)-1])
	return p
}

func names(palette map[string]Color) []string {
	out := make([]string, 0, len(palette))
	for name := range palette {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// check validates what does not need the geometry, and fills in defaults.
func (s *Spec) check() error {
	if !nameRe.MatchString(s.Name) {
		return fmt.Errorf("name %q: use lower case letters, digits and dashes, as it names the files", s.Name)
	}
	if s.Width == 0 && s.Height == 0 {
		s.Width, s.Height = defaultSize, defaultSize
	}
	if s.Width < 8 || s.Height < 8 || s.Width > maxSize || s.Height > maxSize {
		return fmt.Errorf("width and height are between 8 and %d; leave both out for the %d grid of a logo", maxSize, defaultSize)
	}
	if len(s.Palette) == 0 || len(s.Palette) > 12 {
		return errors.New("palette names 1 to 12 colors, such as {\"ink\":{\"hex\":\"#0F172A\"}}")
	}
	for _, palette := range []map[string]Color{s.Palette, s.Dark} {
		for name, color := range palette {
			if !tokenRe.MatchString(name) {
				return fmt.Errorf("palette: %q is not a name; use one such as ink or accent", name)
			}
			if _, ok := s.Palette[name]; !ok {
				return fmt.Errorf("dark: there is no %q in the palette to replace", name)
			}
			stops := []string{color.Hex}
			if color.Hex == "" {
				stops = []string{color.From, color.To}
			}
			for _, stop := range stops {
				if !hexRe.MatchString(stop) {
					return fmt.Errorf("palette: %s is %q; give hex, or from and to for a gradient, each as #RRGGBB", name, stop)
				}
			}
		}
	}
	for _, name := range s.MonoCut {
		if _, ok := s.Palette[name]; !ok {
			return fmt.Errorf("mono_cut: there is no %q in the palette", name)
		}
	}
	if len(s.Shapes) == 0 {
		return errors.New("shapes is empty")
	}
	if w := s.Wordmark; w != nil {
		if strings.TrimSpace(w.Text) == "" || w.Font == "" {
			return errors.New("wordmark needs text and font")
		}
		if _, ok := s.Palette[w.Fill]; !ok {
			return fmt.Errorf("wordmark: fill is one of the palette's names (%s), not %q", strings.Join(names(s.Palette), ", "), w.Fill)
		}
		if w.Height == 0 {
			w.Height = defaultWordmarkHeight
		}
		if w.Gap == 0 {
			w.Gap = defaultWordmarkGap
		}
		if w.Height < 0.1 || w.Height > 2 || w.Gap < 0 || w.Gap > 2 || math.Abs(w.Tracking) > 500 {
			return errors.New("wordmark: height is 0.1 to 2 and gap 0 to 2 times the mark's height, tracking -500 to 500")
		}
	}
	return nil
}

func rgb(hex string) (r, g, b float64) {
	digits := strings.TrimPrefix(hex, "#")
	if len(digits) == 3 {
		digits = string([]byte{digits[0], digits[0], digits[1], digits[1], digits[2], digits[2]})
	}
	v, err := strconv.ParseUint(digits, 16, 32)
	if err != nil {
		return 0, 0, 0
	}
	return float64(v >> 16), float64(v >> 8 & 255), float64(v & 255)
}

// contrast is the WCAG contrast ratio of two hex colors.
func contrast(a, b string) float64 {
	luminance := func(hex string) float64 {
		channel := func(v float64) float64 {
			if v /= 255; v <= 0.04045 {
				return v / 12.92
			}
			return math.Pow((v+0.055)/1.055, 2.4)
		}
		r, g, b := rgb(hex)
		return 0.2126*channel(r) + 0.7152*channel(g) + 0.0722*channel(b)
	}
	x, y := luminance(a), luminance(b)
	return (math.Max(x, y) + 0.05) / (math.Min(x, y) + 0.05)
}
