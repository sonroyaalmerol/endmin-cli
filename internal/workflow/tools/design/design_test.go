package design

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
)

func TestShapesHaveTheSizeTheySay(t *testing.T) {
	c := &compiler{fonts: &fonts{}}
	palette := map[string]Color{"ink": {Hex: "#000000"}}
	for _, test := range []struct {
		shape Shape
		want  box
	}{
		{Shape{Kind: "circle", X: 32, Y: 32, R: 10}, box{point{22, 22}, point{42, 42}}},
		{Shape{Kind: "ellipse", X: 32, Y: 32, W: 20, H: 40}, box{point{22, 12}, point{42, 52}}},
		{Shape{Kind: "ring", X: 32, Y: 32, R: 10, Width: 3}, box{point{22, 22}, point{42, 42}}},
		{Shape{Kind: "rect", X: 4, Y: 8, W: 20, H: 10, Corner: 3}, box{point{4, 8}, point{24, 18}}},
		{Shape{Kind: "rect", X: 4, Y: 8, W: 20, H: 10, Corner: 99}, box{point{4, 8}, point{24, 18}}},
		{Shape{Kind: "polygon", Points: [][2]float64{{0, 0}, {10, 0}, {10, 10}}}, box{point{0, 0}, point{10, 10}}},
		{Shape{Kind: "polygon", X: 32, Y: 32, R: 10, Sides: 4}, box{point{22, 22}, point{42, 42}}},
		{Shape{Kind: "petal", X: 32, Y: 32, W: 10, H: 30}, box{point{27, 17}, point{37, 47}}},
		{Shape{Kind: "arc", X: 32, Y: 32, R: 10, Width: 4, From: 0, To: 180}, box{point{32, 22}, point{42, 42}}},
		{Shape{Kind: "arc", X: 32, Y: 32, R: 10, Width: 4, From: 0, To: 180, Round: true}, box{point{30, 22}, point{42, 42}}},
		{Shape{Kind: "line", Points: [][2]float64{{10, 10}, {30, 10}}, Width: 4}, box{point{8, 8}, point{32, 12}}},
		{Shape{Kind: "circle", X: 32, Y: 12, R: 4, Repeat: 4, About: &[2]float64{32, 32}}, box{point{8, 8}, point{56, 56}}},
		{Shape{Kind: "rect", X: 10, Y: 10, W: 4, H: 4, Mirror: "x", About: &[2]float64{32, 32}}, box{point{10, 10}, point{54, 14}}},
		{Shape{Kind: "rect", X: 10, Y: 10, W: 4, H: 4, Mirror: "y", About: &[2]float64{32, 32}}, box{point{10, 10}, point{14, 54}}},
		{Shape{Kind: "rect", X: 10, Y: 10, W: 20, H: 10, Rotate: 90}, box{point{15, 5}, point{25, 25}}},
		{Shape{Kind: "circle", X: 32, Y: 32, R: 10, Scale: 0.5}, box{point{27, 27}, point{37, 37}}},
	} {
		test.shape.Fill = "ink"
		items, err := c.compile([]Shape{test.shape}, "shapes", palette)
		if err != nil {
			t.Errorf("%+v: %v", test.shape, err)
			continue
		}
		got := emptyBox()
		for _, it := range items {
			got = got.union(it.box())
		}
		if !near(got.min.x, test.want.min.x, 0.1) || !near(got.min.y, test.want.min.y, 0.1) || !near(got.max.x, test.want.max.x, 0.1) || !near(got.max.y, test.want.max.y, 0.1) {
			t.Errorf("%s: covers %v, want %v", test.shape.Kind, got, test.want)
		}
	}
}

func area(p path) float64 {
	total := 0.0
	for _, polygon := range p.flatten() {
		sum := 0.0
		for i, a := range polygon {
			b := polygon[(i+1)%len(polygon)]
			sum += a.x*b.y - b.x*a.y
		}
		total += sum / 2
	}
	return math.Abs(total)
}

func TestCornersAreRoundedInwards(t *testing.T) {
	square := []point{{0, 0}, {10, 0}, {10, 10}, {0, 10}}
	backwards := []point{{0, 10}, {10, 10}, {10, 0}, {0, 0}}
	want := 100 - (4-math.Pi)*9
	for _, points := range [][]point{square, backwards} {
		if got := area(rounded(points, 3)); !near(got, want, 0.1) {
			t.Errorf("area = %v, want %v", got, want)
		}
	}
	if p, err := crescent(point{}, 10, 10, 5); err != nil || area(p) > 100 || area(p) < 90 {
		t.Errorf("crescent = %v, %v", area(p), err)
	}
	if _, err := crescent(point{}, 10, 4, 2); err == nil {
		t.Error("a disc within another is no crescent")
	}
}

func TestParsePathReadsWhatSVGAllows(t *testing.T) {
	for d, want := range map[string]string{
		"M0 0h10v10H0z":                           "M0 0L10 0L10 10L0 10Z",
		"m5,5 10,0 0 10":                          "M5 5L15 5L15 15",
		"M0 0L1.5.5-1-2":                          "M0 0L1.5 0.5L-1-2",
		"M0 0C0 5 5 10 10 10S20 15 20 20":         "M0 0C0 5 5 10 10 10C15 10 20 15 20 20",
		"M0 0Q5 5 10 0T20 0":                      "M0 0Q5 5 10 0Q15-5 20 0",
		"M0 0a5 5 0 1010 0":                       "M0 0A5 5 0 1 0 10 0",
		"M0 0A0 5 0 0 0 10 0":                     "M0 0L10 0",
		"M1e1 0l1e-1 0":                           "M10 0L10.1 0",
		"M0 0 L 3.14159 2.71828 Z M1 1 l1 1 l1-1": "M0 0L3.14 2.72ZM1 1L2 2L3 1",
	} {
		p, err := parsePath(d)
		if err != nil || p.String() != want {
			t.Errorf("%q = %q, %v, want %q", d, p.String(), err, want)
			continue
		}
		if again, err := parsePath(p.String()); err != nil || again.String() != want {
			t.Errorf("%q does not read back: %q, %v", want, again.String(), err)
		}
	}
	for _, d := range []string{"", "L0 0", "M0 0L", "M0 0Lx", "M0 0A5 5 0 2 0 1 1", "M0 0L1e99 0", "M0 0Z5", "M0"} {
		if p, err := parsePath(d); err == nil {
			t.Errorf("%q was read as %q", d, p.String())
		}
	}
}

func TestCutsAreHolesWhereTheyCanBe(t *testing.T) {
	c := &compiler{fonts: &fonts{}}
	palette := map[string]Color{"ink": {Hex: "#000000"}}
	disc := Shape{Kind: "circle", X: 32, Y: 32, R: 20, Fill: "ink"}
	for name, test := range map[string]struct {
		cuts         []Shape
		holes, masks int
	}{
		"inside":          {[]Shape{{Kind: "circle", X: 32, Y: 32, R: 5, Op: "cut"}}, 1, 0},
		"across the edge": {[]Shape{{Kind: "circle", X: 52, Y: 32, R: 5, Op: "cut"}}, 0, 1},
		"outside":         {[]Shape{{Kind: "circle", X: 5, Y: 5, R: 3, Op: "cut"}}, 0, 0},
		"covers it":       {[]Shape{{Kind: "circle", X: 32, Y: 32, R: 25, Op: "cut"}}, 0, 1},
		"two overlapping": {[]Shape{{Kind: "circle", X: 30, Y: 32, R: 5, Op: "cut"}, {Kind: "circle", X: 34, Y: 32, R: 5, Op: "cut"}}, 1, 1},
		"two apart":       {[]Shape{{Kind: "circle", X: 24, Y: 32, R: 3, Op: "cut"}, {Kind: "circle", X: 40, Y: 32, R: 3, Op: "cut"}}, 2, 0},
	} {
		items, err := c.compile(append([]Shape{disc}, test.cuts...), "shapes", palette)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 1 || len(items[0].holes) != test.holes || len(items[0].masks) != test.masks {
			t.Errorf("%s: %d holes and %d masks, want %d and %d", name, len(items[0].holes), len(items[0].masks), test.holes, test.masks)
		}
	}
}

func design(change func(*Spec)) Spec {
	s := Spec{Name: "acme", Palette: map[string]Color{"ink": {Hex: "#0F172A"}, "sun": {From: "#F97316", To: "#DB2777", Angle: 45}},
		Dark: map[string]Color{"ink": {Hex: "#FFFFFF"}},
		Shapes: []Shape{
			{Kind: "ring", X: 32, Y: 32, R: 28, Width: 8, Fill: "ink"},
			{Kind: "circle", X: 32, Y: 32, R: 10, Fill: "sun"},
		}}
	if change != nil {
		change(&s)
	}
	return s
}

func TestABrokenDesignIsRefusedWithWhatToDo(t *testing.T) {
	f := &fonts{}
	f.once.Do(func() {})
	for want, change := range map[string]func(*Spec){
		"outside the 64 by 64 canvas":    func(s *Spec) { s.Shapes[0].X = 50 },
		"shapes[1] (circle): fill is":    func(s *Spec) { s.Shapes[1].Fill = "#ff0000" },
		"there is no such shape; use":    func(s *Spec) { s.Shapes[0].Kind = "blob" },
		"it needs r above 0":             func(s *Spec) { s.Shapes[1].R = 0 },
		"lower case letters":             func(s *Spec) { s.Name = "../x" },
		"as #RRGGBB":                     func(s *Spec) { s.Palette["ink"] = Color{Hex: "navy"} },
		"no \"moon\" in the palette":     func(s *Spec) { s.Dark["moon"] = Color{Hex: "#fff"} },
		"there is nothing before it":     func(s *Spec) { s.Shapes[0].Op = "cut" },
		"give it as about":               func(s *Spec) { s.Shapes[1].Repeat = 3 },
		"below its radius":               func(s *Spec) { s.Shapes[0].Width = 30 },
		"is not installed":               func(s *Spec) { s.Wordmark = &Wordmark{Text: "x", Font: "Nope Sans", Fill: "ink"} },
		"more than 400 shapes":           func(s *Spec) { s.Shapes = append(s.Shapes, make60x60()...) },
		"path: it has to start with M":   func(s *Spec) { s.Shapes[1] = Shape{Kind: "path", D: "L0 0", Fill: "ink"} },
		"shapes[1] (group).shapes[0] (r": func(s *Spec) { s.Shapes[1] = Shape{Kind: "group", Shapes: []Shape{{Kind: "rect", Fill: "ink"}}} },
	} {
		if _, err := f.draw(design(change)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want one with %q", err, want)
		}
	}
}

func make60x60() []Shape {
	dots := make([]Shape, 8)
	for i := range dots {
		dots[i] = Shape{Kind: "circle", X: 32, Y: 10, R: 1, Fill: "ink", Repeat: 60, About: &[2]float64{32, 32}}
	}
	return dots
}

func TestProblemsNameWhatADesignerWouldSendBack(t *testing.T) {
	f := &fonts{}
	for want, change := range map[string]func(*Spec){
		"disappears": func(s *Spec) {
			s.Shapes = append(s.Shapes, Shape{Kind: "line", Points: [][2]float64{{20, 32}, {44, 32}}, Width: 1, Fill: "ink"})
		},
		"off center by -10, 0": func(s *Spec) { s.Shapes = []Shape{{Kind: "circle", X: 22, Y: 32, R: 20, Fill: "ink"}} },
		"on a dark surface":    func(s *Spec) { s.Dark = nil; s.Shapes = s.Shapes[:1] },
		"falls between two pixels": func(s *Spec) {
			s.Shapes = append(s.Shapes, Shape{Kind: "rect", X: 12, Y: 10, W: 40, H: 8, Fill: "ink"})
		},
		"nothing uses the":     func(s *Spec) { s.Shapes = s.Shapes[:1] },
		"empty on its closest": func(s *Spec) { s.Shapes[0].R, s.Shapes[0].Width = 12, 4; s.Shapes[1].R = 4 },
		"need a mask":          func(s *Spec) { s.Shapes = append(s.Shapes, Shape{Kind: "circle", X: 60, Y: 32, R: 6, Op: "cut"}) },
	} {
		d, err := f.draw(design(change))
		if err != nil {
			t.Fatal(err)
		}
		if found := strings.Join(d.problems(), "\n"); !strings.Contains(found, want) {
			t.Errorf("problems = %q, want %q", found, want)
		}
	}
	d, err := f.draw(design(nil))
	if err != nil {
		t.Fatal(err)
	}
	if found := d.problems(); len(found) != 0 {
		t.Errorf("a sound design has problems: %q", found)
	}
}

func TestSanitizeTakesOutWhatRunsOrLoads(t *testing.T) {
	hostile := `<?xml version="1.0"?><!DOCTYPE svg [<!ENTITY x "y">]><!-- c -->
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" xmlns:inkscape="i" viewBox="10 20 100 50" onload="alert(1)" inkscape:version="1">
<script>alert(1)</script><foreignObject><iframe src="http://x"/></foreignObject><image href="http://x/a.png"/>
<style>@import url(http://x/a.css);</style><style>.a{fill:url(#g)}</style>
<a href="javascript:alert(1)"><path d="M0 0L9 9"/></a>
<path class="a" d="m 0.123456,0 l 10 10 z" fill="url( http://x/#a )" onclick="x()"/>
<use xlink:href="#p"/><use href="http://x/y.svg#p"/><animate attributeName="href" to="javascript:alert(1)"/>
<rect width="5" height="5" style="background:url(https://x)" fill="url(#g)"/>
<text x="1">a &amp; b <tspan>c</tspan></text></svg>`
	clean, found, err := sanitize([]byte(hostile))
	if err != nil {
		t.Fatal(err)
	}
	text := string(clean)
	for _, bad := range []string{"script", "alert", "foreignObject", "iframe", "http://x", "https://x", "import", "onload", "onclick", "animate", "inkscape", "ENTITY", "<image", "<!--"} {
		if strings.Contains(text, bad) {
			t.Errorf("%q is still there:\n%s", bad, text)
		}
	}
	for _, want := range []string{`width="100" height="50" viewBox="0 0 100 50"`, `transform="translate(-10 -20)"`, `d="M0.12 0L10.12 10Z"`, `<use href="#p"/>`, `fill="url(#g)"`, "a &amp; b <tspan>c</tspan>", ".a{fill:url(#g)}"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is missing:\n%s", want, text)
		}
	}
	if !found.Text || found.Width != 100 || len(found.Removed) < 8 {
		t.Errorf("report = %+v", found)
	}
	again, _, err := sanitize(clean)
	if err != nil || !bytes.Equal(again, clean) {
		t.Errorf("cleaning twice changes it: %v\n%s", err, again)
	}
	for name, broken := range map[string]string{
		"no size":    `<svg xmlns="http://www.w3.org/2000/svg"><path d="M0 0L1 1"/></svg>`,
		"no area":    `<svg viewBox="0 0 0 10"/>`,
		"not closed": `<svg viewBox="0 0 1 1"><g></svg>`,
		"entity":     `<svg viewBox="0 0 1 1"><title>&lol;</title></svg>`,
		"html":       `<html><svg viewBox="0 0 1 1"/></html>`,
		"deep":       `<svg viewBox="0 0 1 1">` + strings.Repeat("<g>", 300) + strings.Repeat("</g>", 300) + `</svg>`,
		"empty":      ``,
	} {
		if out, _, err := sanitize([]byte(broken)); err == nil {
			t.Errorf("%s was accepted: %s", name, out)
		}
	}
}

// painter stands in for the browser: every picture is a gray square.
type painter struct {
	err  error
	html string
}

var pictureRe = regexp.MustCompile(`top:(\d+)px" width="(\d+)" height="(\d+)"`)

func (p *painter) Render(_ context.Context, html string, width, height int) ([]byte, error) {
	if p.err != nil {
		return nil, p.err
	}
	p.html = html
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for _, m := range pictureRe.FindAllStringSubmatch(html, -1) {
		var v [3]int
		for i := range v {
			n, err := strconv.Atoi(m[i+1])
			if err != nil {
				return nil, err
			}
			v[i] = n
		}
		draw.Draw(img, image.Rect(0, v[0], v[1], v[0]+v[2]), image.NewUniform(color.Gray{Y: 90}), image.Point{}, draw.Src)
	}
	var out bytes.Buffer
	err := png.Encode(&out, img)
	return out.Bytes(), err
}

func studio(t *testing.T, p *painter) *Studio {
	t.Helper()
	root := t.TempDir()
	for name, data := range map[string][]byte{"Go-Bold.ttf": gobold.TTF, "Go-Regular.ttf": goregular.TTF} {
		if err := os.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return New(Deps{Root: root, Renderer: p})
}

func call(t *testing.T, s *Studio, action string, more map[string]any, designs ...Spec) (string, int, error) {
	t.Helper()
	args := map[string]any{"action": action}
	for k, v := range more {
		args[k] = v
	}
	if len(designs) > 0 {
		args["designs"] = designs
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	text, images, err := s.Tool().RunImages(t.Context(), raw)
	return text, len(images), err
}

func TestOnlyWhatWasSeenAndComparedIsExported(t *testing.T) {
	s := studio(t, &painter{})
	named := design(func(s *Spec) { s.Wordmark = &Wordmark{Text: "AVa", Font: "Go Bold", Fill: "ink", Tracking: -20} })
	to := map[string]any{"dir": "brand"}
	if _, _, err := call(t, s, "export", to, named); err == nil || !strings.Contains(err.Error(), "not drawn yet") {
		t.Fatalf("err = %v", err)
	}
	if text, images, err := call(t, s, "draw", nil, named); err != nil || images != 1 || !strings.Contains(text, "16 pixel") {
		t.Fatalf("draw = %q, %d images, %v", text, images, err)
	}
	if _, _, err := call(t, s, "export", to, named); err == nil || !strings.Contains(err.Error(), "1 idea(s)") {
		t.Fatalf("a single idea: %v", err)
	}
	text, _, err := call(t, s, "export", to, named)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"acme.svg", "acme-dark.svg", "acme-mono.svg", "acme-lockup.svg", "acme-lockup-dark.svg", "acme-lockup-mono.svg", "acme.logo.json", "acme-192.png", "acme-512.png", "apple-touch-icon.png", "favicon.ico"} {
		data, err := os.ReadFile(filepath.Join(s.deps.Root, "brand", name))
		if err != nil || len(data) == 0 || !strings.Contains(text, "brand/"+name) {
			t.Errorf("%s: %v", name, err)
		}
		if strings.HasSuffix(name, ".svg") && (bytes.Contains(data, []byte("<text")) || !bytes.HasPrefix(data, []byte("<svg xmlns="))) {
			t.Errorf("%s = %.200s", name, data)
		}
	}
	icon, err := os.ReadFile(filepath.Join(s.deps.Root, "brand", "favicon.ico"))
	if err != nil {
		t.Fatal(err)
	}
	if count := binary.LittleEndian.Uint16(icon[4:]); count != 3 {
		t.Fatalf("the icon holds %d pictures", count)
	}
	for i := range 3 {
		size, offset := binary.LittleEndian.Uint32(icon[6+16*i+8:]), binary.LittleEndian.Uint32(icon[6+16*i+12:])
		img, err := png.Decode(bytes.NewReader(icon[offset : offset+size]))
		if err != nil || img.Bounds().Dx() != int(icon[6+16*i]) {
			t.Fatalf("picture %d: %v", i, err)
		}
	}
	// The saved design draws the same, and a changed one does not overwrite.
	if _, images, err := call(t, s, "draw", map[string]any{"file": "brand/acme.logo.json"}); err != nil || images != 1 {
		t.Fatalf("draw the saved design: %v", err)
	}
	changed := design(func(s *Spec) { s.Shapes[1].R = 9 })
	if _, _, err := call(t, s, "draw", nil, changed); err != nil {
		t.Fatal(err)
	}
	if _, _, err := call(t, s, "export", to, changed); err == nil || !strings.Contains(err.Error(), "is there already") {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := call(t, s, "export", map[string]any{"dir": "brand", "replace": true}, changed); err != nil {
		t.Fatal(err)
	}
}

func TestThreeIdeasPassAndVariationsAreOne(t *testing.T) {
	s := studio(t, &painter{})
	square := design(func(s *Spec) { s.Shapes = []Shape{{Kind: "rect", X: 8, Y: 8, W: 48, H: 48, Fill: "ink"}} })
	star := design(func(s *Spec) {
		s.Shapes = []Shape{{Kind: "star", X: 32, Y: 32, R: 28, Inner: 14, Sides: 5, Fill: "ink"}}
	})
	recolored := design(func(s *Spec) { s.Palette["ink"] = Color{Hex: "#112233"} })
	if text, images, err := call(t, s, "draw", nil, design(nil), recolored, square); err != nil || images != 1 || !strings.Contains(text, "strongest") {
		t.Fatalf("draw = %q, %v", text, err)
	}
	if len(s.ideas) != 2 {
		t.Fatalf("%d ideas, want 2", len(s.ideas))
	}
	if _, _, err := call(t, s, "draw", nil, star); err != nil {
		t.Fatal(err)
	}
	if _, _, err := call(t, s, "export", map[string]any{"dir": "."}, star); err != nil {
		t.Fatal(err)
	}
}

func TestItWorksBlindButSaysSo(t *testing.T) {
	s := studio(t, &painter{err: errors.New("no browser")})
	text, images, err := call(t, s, "draw", nil, design(nil))
	if err != nil || images != 0 || !strings.Contains(text, "nobody has looked") {
		t.Fatalf("draw = %q, %v", text, err)
	}
	s.asked = true
	if text, _, err := call(t, s, "export", map[string]any{"dir": "."}, design(nil)); err != nil || !strings.Contains(text, "Without PNGs") {
		t.Fatalf("export = %q, %v", text, err)
	}
}

func TestFilesStayInTheProject(t *testing.T) {
	s := studio(t, &painter{})
	outside := filepath.Join(t.TempDir(), "x.svg")
	if err := os.WriteFile(outside, []byte(`<svg viewBox="0 0 1 1"/>`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{outside, "../x.svg", ""} {
		if _, _, err := call(t, s, "clean", map[string]any{"file": name}); err == nil {
			t.Errorf("%q was read", name)
		}
	}
	path := filepath.Join(s.deps.Root, "a.svg")
	if err := os.WriteFile(path, []byte(`<svg width="10px" height="20"><script>x</script><path d="M0 0L5 5"/></svg>`), 0o600); err != nil {
		t.Fatal(err)
	}
	text, images, err := call(t, s, "check", map[string]any{"file": "a.svg"})
	if err != nil || images != 1 || !strings.Contains(text, "<script>") {
		t.Fatalf("check = %q, %v", text, err)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Contains(data, []byte("<script>")) {
		t.Fatalf("check changed the file: %s, %v", data, err)
	}
	if _, _, err := call(t, s, "clean", map[string]any{"file": "a.svg"}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || bytes.Contains(data, []byte("script")) || !bytes.Contains(data, []byte(`viewBox="0 0 10 20"`)) {
		t.Fatalf("cleaned = %s, %v", data, err)
	}
}

func TestLettersAreOutlinesOfTheSizeAsked(t *testing.T) {
	s := studio(t, &painter{})
	if found := s.fonts.search("go bold"); len(found) == 0 || found[0] != "Go Bold" {
		t.Fatalf("fonts = %q", found)
	}
	if text, _, err := call(t, s, "fonts", map[string]any{"query": "zzz"}); err != nil || !strings.Contains(text, "families are here:") || !strings.Contains(text, "Go") {
		t.Fatalf("fonts = %q, %v", text, err)
	}
	d, err := s.fonts.draw(design(func(s *Spec) {
		s.Shapes = []Shape{{Kind: "letters", Text: "H", Font: "go bold", X: 32, Y: 32, H: 30, Fill: "ink"}}
		s.Wordmark = &Wordmark{Text: "Hp", Font: "Go Regular", Fill: "ink", Height: 1}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if b := d.ink(); !near(b.h(), 30, 0.2) || !near(b.center().x, 32, 0.1) || !near(b.center().y, 32, 0.1) {
		t.Fatalf("the letter covers %v", b)
	}
	if b := d.words[0].box(); b.min.x < d.ink().max.x || !near(b.min.y, 0, 0.3) {
		t.Fatalf("the wordmark covers %v", b)
	}
	if _, err := s.fonts.draw(design(func(s *Spec) {
		s.Wordmark = &Wordmark{Text: "漢", Font: "Go Bold", Fill: "ink"}
	})); err == nil || !strings.Contains(err.Error(), "has no") {
		t.Fatalf("err = %v", err)
	}
}

func TestGuidanceIsForDesignTasks(t *testing.T) {
	for task, want := range map[string]bool{"make a logo for acme": true, "Add a favicon": true, "export the chart as SVG": true, "fix the login bug": false, "rebrand nothing, fix the login": false} {
		if got := Guidance(task) != ""; got != want {
			t.Errorf("%q: %v, want %v", task, got, want)
		}
	}
	if !json.Valid(parameters) {
		t.Fatal("the schema is not JSON")
	}
}
