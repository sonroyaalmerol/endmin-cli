package design

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

type point struct{ x, y float64 }

func (p point) add(q point) point        { return point{p.x + q.x, p.y + q.y} }
func (p point) sub(q point) point        { return point{p.x - q.x, p.y - q.y} }
func (p point) mul(f float64) point      { return point{p.x * f, p.y * f} }
func (p point) len() float64             { return math.Hypot(p.x, p.y) }
func polar(c point, r, a float64) point  { return point{c.x + r*math.Cos(a), c.y + r*math.Sin(a)} }
func radians(degrees float64) float64    { return degrees * math.Pi / 180 }
func lerp(a, b point, t float64) point   { return a.add(b.sub(a).mul(t)) }
func near(a, b, tolerance float64) bool  { return math.Abs(a-b) <= tolerance }
func clamp(v, low, high float64) float64 { return math.Max(low, math.Min(high, v)) }

// segment is one absolute command of a path: M, L, Q, C, A or Z. Arcs stay
// arcs, so that a circle is written as one, and not as a polygon.
type segment struct {
	op       byte
	c1, c2   point // control points of Q and C
	to       point
	rx, ry   float64
	rotation float64 // of an ellipse, in degrees
	large    bool
	sweep    bool
}

type path []segment

func (p *path) move(to point) { *p = append(*p, segment{op: 'M', to: to}) }
func (p *path) line(to point) { *p = append(*p, segment{op: 'L', to: to}) }
func (p *path) close()        { *p = append(*p, segment{op: 'Z'}) }
func (p *path) arc(r float64, large, sweep bool, to point) {
	*p = append(*p, segment{op: 'A', rx: r, ry: r, large: large, sweep: sweep, to: to})
}

func circle(c point, r float64) path { return ellipse(c, r, r) }

func ellipse(c point, rx, ry float64) path {
	left, right := point{c.x - rx, c.y}, point{c.x + rx, c.y}
	return path{{op: 'M', to: left}, {op: 'A', rx: rx, ry: ry, sweep: true, to: right}, {op: 'A', rx: rx, ry: ry, sweep: true, to: left}, {op: 'Z'}}
}

// rounded is the closed polygon through points with corners of radius r,
// smaller where an edge leaves no room for it.
func rounded(points []point, r float64) path {
	var p path
	n := len(points)
	for i, at := range points {
		before, after := points[(i+n-1)%n], points[(i+1)%n]
		in, out := before.sub(at), after.sub(at)
		turn := math.Acos(clamp((in.x*out.x+in.y*out.y)/(in.len()*out.len()), -1, 1))
		cut, radius := 0.0, r
		if r > 0 && turn > 1e-6 && turn < math.Pi-1e-6 {
			cut = r / math.Tan(turn/2)
			if room := math.Min(in.len(), out.len()) / 2; cut > room {
				cut, radius = room, room*math.Tan(turn/2)
			}
		}
		start := at
		if cut > 0 {
			start = at.add(in.mul(cut / in.len()))
		}
		if i == 0 {
			p.move(start)
		} else {
			p.line(start)
		}
		if cut > 0 {
			p.arc(radius, false, in.x*out.y-in.y*out.x < 0, at.add(out.mul(cut/out.len())))
		}
	}
	p.close()
	return p
}

// transform is a similarity: a mirror, then a turn and a scale, then a shift.
// It maps circles to circles.
type transform struct {
	mirror bool // left to right
	angle  float64
	scale  float64
	shift  point
}

func (t transform) point(p point) point {
	if t.mirror {
		p.x = -p.x
	}
	sin, cos := math.Sincos(radians(t.angle))
	return point{(p.x*cos-p.y*sin)*t.scale + t.shift.x, (p.x*sin+p.y*cos)*t.scale + t.shift.y}
}

func (p path) apply(t transform) path {
	out := make(path, len(p))
	for i, s := range p {
		s.c1, s.c2, s.to = t.point(s.c1), t.point(s.c2), t.point(s.to)
		s.rx, s.ry = s.rx*t.scale, s.ry*t.scale
		if t.mirror {
			s.sweep = !s.sweep
			s.rotation = -s.rotation
		}
		s.rotation += t.angle
		out[i] = s
	}
	return out
}

// around turns by angle about c.
func around(c point, angle float64) transform {
	t := transform{angle: angle, scale: 1}
	t.shift = c.sub(t.point(c))
	return t
}

// across mirrors left to right about the vertical line at x, or top to bottom
// about the horizontal one at y.
func acrossVertical(x float64) transform {
	return transform{mirror: true, scale: 1, shift: point{2 * x, 0}}
}
func acrossHorizontal(y float64) transform {
	return transform{mirror: true, angle: 180, scale: 1, shift: point{0, 2 * y}}
}

// String is the path as the d attribute has it, to two decimals.
func (p path) String() string {
	var b strings.Builder
	write := func(op byte, values ...float64) {
		if err := b.WriteByte(op); err != nil {
			return
		}
		for i, v := range values {
			text := number(v)
			if i > 0 && text[0] != '-' {
				text = " " + text
			}
			if _, err := b.WriteString(text); err != nil {
				return
			}
		}
	}
	for _, s := range p {
		switch s.op {
		case 'Z':
			write('Z')
		case 'Q':
			write('Q', s.c1.x, s.c1.y, s.to.x, s.to.y)
		case 'C':
			write('C', s.c1.x, s.c1.y, s.c2.x, s.c2.y, s.to.x, s.to.y)
		case 'A':
			rotation := 0.0
			if !near(s.rx, s.ry, 1e-9) {
				rotation = s.rotation
			}
			write('A', s.rx, s.ry, rotation, flag(s.large), flag(s.sweep), s.to.x, s.to.y)
		default:
			write(s.op, s.to.x, s.to.y)
		}
	}
	return b.String()
}

func flag(on bool) float64 {
	if on {
		return 1
	}
	return 0
}

func number(v float64) string {
	text := strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
	if text == "-0" {
		return "0"
	}
	return text
}

// nodes counts the points a designer would see on the path.
func (p path) nodes() int {
	n := 0
	for _, s := range p {
		if s.op != 'Z' {
			n++
		}
	}
	return n
}

// curveSteps is how finely curves are cut up for measuring; never for output.
const curveSteps = 24

// flatten is the path as closed polygons, for measuring.
func (p path) flatten() [][]point {
	var out [][]point
	var at, start point
	var current []point
	end := func() {
		if len(current) > 1 {
			out = append(out, current)
		}
		current = nil
	}
	for _, s := range p {
		switch s.op {
		case 'M':
			end()
			at, start = s.to, s.to
			current = []point{at}
			continue
		case 'Z':
			at = start
			end()
			current = []point{at}
			continue
		case 'L':
			current = append(current, s.to)
		case 'Q':
			for i := 1; i <= curveSteps; i++ {
				t := float64(i) / curveSteps
				current = append(current, lerp(lerp(at, s.c1, t), lerp(s.c1, s.to, t), t))
			}
		case 'C':
			for i := 1; i <= curveSteps; i++ {
				t := float64(i) / curveSteps
				a, b, c := lerp(at, s.c1, t), lerp(s.c1, s.c2, t), lerp(s.c2, s.to, t)
				current = append(current, lerp(lerp(a, b, t), lerp(b, c, t), t))
			}
		case 'A':
			current = append(current, s.arcPoints(at)...)
		}
		at = s.to
	}
	end()
	return out
}

// arcPoints follows the arc from from, as the SVG specification defines it.
func (s segment) arcPoints(from point) []point {
	rx, ry := math.Abs(s.rx), math.Abs(s.ry)
	if rx == 0 || ry == 0 || from == s.to {
		return []point{s.to}
	}
	sin, cos := math.Sincos(radians(s.rotation))
	d := from.sub(s.to).mul(0.5)
	x, y := cos*d.x+sin*d.y, -sin*d.x+cos*d.y
	if grow := x*x/(rx*rx) + y*y/(ry*ry); grow > 1 {
		rx, ry = rx*math.Sqrt(grow), ry*math.Sqrt(grow)
	}
	f := math.Sqrt(math.Max(0, (rx*rx*ry*ry-rx*rx*y*y-ry*ry*x*x)/(rx*rx*y*y+ry*ry*x*x)))
	if s.large == s.sweep {
		f = -f
	}
	cx, cy := f*rx*y/ry, -f*ry*x/rx
	middle := lerp(from, s.to, 0.5)
	center := point{cos*cx - sin*cy + middle.x, sin*cx + cos*cy + middle.y}
	a := math.Atan2((y-cy)/ry, (x-cx)/rx)
	b := math.Atan2((-y-cy)/ry, (-x-cx)/rx)
	turn := b - a
	if s.sweep && turn < 0 {
		turn += 2 * math.Pi
	} else if !s.sweep && turn > 0 {
		turn -= 2 * math.Pi
	}
	steps := max(int(math.Ceil(math.Abs(turn)/(math.Pi/2)*curveSteps)), 2)
	out := make([]point, 0, steps)
	for i := 1; i < steps; i++ {
		ps, pc := math.Sincos(a + turn*float64(i)/float64(steps))
		ex, ey := rx*pc, ry*ps
		out = append(out, point{cos*ex - sin*ey + center.x, sin*ex + cos*ey + center.y})
	}
	return append(out, s.to)
}

type box struct{ min, max point }

func emptyBox() box {
	return box{point{math.Inf(1), math.Inf(1)}, point{math.Inf(-1), math.Inf(-1)}}
}
func (b box) empty() bool   { return b.min.x > b.max.x }
func (b box) w() float64    { return b.max.x - b.min.x }
func (b box) h() float64    { return b.max.y - b.min.y }
func (b box) center() point { return lerp(b.min, b.max, 0.5) }
func (b box) grow(by float64) box {
	return box{point{b.min.x - by, b.min.y - by}, point{b.max.x + by, b.max.y + by}}
}
func (b box) with(p point) box {
	return box{point{math.Min(b.min.x, p.x), math.Min(b.min.y, p.y)}, point{math.Max(b.max.x, p.x), math.Max(b.max.y, p.y)}}
}
func (b box) union(o box) box {
	if o.empty() {
		return b
	}
	return b.with(o.min).with(o.max)
}
func (b box) overlaps(o box) bool {
	return b.min.x < o.max.x && o.min.x < b.max.x && b.min.y < o.max.y && o.min.y < b.max.y
}

func bounds(polygons [][]point) box {
	b := emptyBox()
	for _, polygon := range polygons {
		for _, p := range polygon {
			b = b.with(p)
		}
	}
	return b
}

// winding counts how often polygons go around p.
func winding(polygons [][]point, p point) int {
	n := 0
	for _, polygon := range polygons {
		for i, a := range polygon {
			b := polygon[(i+1)%len(polygon)]
			side := (b.x-a.x)*(p.y-a.y) - (p.x-a.x)*(b.y-a.y)
			switch {
			case a.y <= p.y && b.y > p.y && side > 0:
				n++
			case a.y > p.y && b.y <= p.y && side < 0:
				n--
			}
		}
	}
	return n
}

// plain says whether polygons fill the same with either fill rule, which they
// do unless contours overlap.
func plain(polygons [][]point) bool {
	const steps = 48
	b := bounds(polygons)
	for i := range steps {
		for j := range steps {
			p := point{b.min.x + b.w()*(float64(i)+0.37)/steps, b.min.y + b.h()*(float64(j)+0.61)/steps}
			if n := winding(polygons, p); n != 0 && n%2 == 0 {
				return false
			}
		}
	}
	return true
}

// within says whether all of inner is in what outer fills, clear of its edges.
func within(inner, outer [][]point) bool {
	if !bounds(outer).union(bounds(inner)).same(bounds(outer)) {
		return false
	}
	for _, polygon := range inner {
		for i, a := range polygon {
			b := polygon[(i+1)%len(polygon)]
			for _, t := range []float64{0, 0.25, 0.5, 0.75} {
				if winding(outer, lerp(a, b, t)) == 0 {
					return false
				}
			}
		}
	}
	for _, polygon := range outer {
		for i, a := range polygon {
			if winding(inner, a) != 0 || winding(inner, lerp(a, polygon[(i+1)%len(polygon)], 0.5)) != 0 {
				return false
			}
		}
	}
	return true
}

func (b box) same(o box) bool {
	return near(b.min.x, o.min.x, 1e-6) && near(b.min.y, o.min.y, 1e-6) && near(b.max.x, o.max.x, 1e-6) && near(b.max.y, o.max.y, 1e-6)
}

// parsePath reads the d attribute of a path, with everything that SVG allows
// there, as absolute segments.
func parsePath(d string) (path, error) {
	r := reader{text: d}
	var p path
	var at, start, control point
	var op, last byte
	for {
		r.space()
		if r.done() {
			break
		}
		if c := r.text[r.at]; strings.IndexByte("MmLlHhVvCcSsQqTtAaZz", c) >= 0 {
			op = c
			r.at++
		} else if op == 0 || op == 'Z' || op == 'z' {
			return nil, fmt.Errorf("path: unexpected %q at %d", c, r.at)
		}
		if len(p) == 0 && op != 'M' && op != 'm' {
			return nil, errors.New("path: it has to start with M")
		}
		from := point{}
		if op >= 'a' {
			from = at
		}
		var s segment
		switch op &^ 0x20 {
		case 'Z':
			p.close()
			at, last = start, 'Z'
			continue
		case 'M':
			s = segment{op: 'M', to: r.point().add(from)}
			start = s.to
		case 'L':
			s = segment{op: 'L', to: r.point().add(from)}
		case 'H':
			s = segment{op: 'L', to: point{r.number() + from.x, at.y}}
		case 'V':
			s = segment{op: 'L', to: point{at.x, r.number() + from.y}}
		case 'C':
			s = segment{op: 'C', c1: r.point().add(from), c2: r.point().add(from), to: r.point().add(from)}
		case 'S':
			s = segment{op: 'C', c1: at, c2: r.point().add(from), to: r.point().add(from)}
			if last == 'C' || last == 'S' {
				s.c1 = at.mul(2).sub(control)
			}
		case 'Q':
			s = segment{op: 'Q', c1: r.point().add(from), to: r.point().add(from)}
		case 'T':
			s = segment{op: 'Q', c1: at, to: r.point().add(from)}
			if last == 'Q' || last == 'T' {
				s.c1 = at.mul(2).sub(control)
			}
		case 'A':
			s = segment{op: 'A', rx: math.Abs(r.number()), ry: math.Abs(r.number()), rotation: r.number(), large: r.flag(), sweep: r.flag(), to: r.point().add(from)}
			if s.rx == 0 || s.ry == 0 {
				s = segment{op: 'L', to: s.to}
			}
		}
		if r.err != nil {
			return nil, r.err
		}
		control = s.c1
		if s.op == 'C' {
			control = s.c2
		}
		p = append(p, s)
		at, last = s.to, op&^0x20
		// More points after a move are lines.
		switch op {
		case 'M':
			op = 'L'
		case 'm':
			op = 'l'
		}
	}
	if len(p) < 2 {
		return nil, errors.New("path: it draws nothing")
	}
	return p, nil
}

type reader struct {
	text string
	at   int
	err  error
}

func (r *reader) done() bool { return r.at >= len(r.text) }

func (r *reader) space() {
	for !r.done() && strings.IndexByte(" \t\r\n,", r.text[r.at]) >= 0 {
		r.at++
	}
}

func (r *reader) flag() bool {
	r.space()
	if r.err == nil && (r.done() || r.text[r.at] != '0' && r.text[r.at] != '1') {
		r.err = fmt.Errorf("path: a flag of an arc is 0 or 1, at %d", r.at)
	}
	if r.err != nil {
		return false
	}
	r.at++
	return r.text[r.at-1] == '1'
}

func (r *reader) number() float64 {
	r.space()
	if r.err != nil {
		return 0
	}
	start, dot, exponent := r.at, false, false
	for ; !r.done(); r.at++ {
		c := r.text[r.at]
		signed := r.at == start || (r.text[r.at-1]|0x20) == 'e'
		switch {
		case c >= '0' && c <= '9':
		case (c == '-' || c == '+') && signed:
		case c == '.' && !dot && !exponent:
			dot = true
		case c|0x20 == 'e' && !exponent && r.at > start:
			exponent = true
		default:
			goto end
		}
	}
end:
	v, err := strconv.ParseFloat(r.text[start:r.at], 64)
	if err != nil || math.Abs(v) > 1e7 {
		r.err = fmt.Errorf("path: a number is missing at %d", start)
		return 0
	}
	return v
}

func (r *reader) point() point { x := r.number(); return point{x, r.number()} }
