package design

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
)

// Name is the tool's name.
const Name = "svg_design"

const (
	maxDesigns = 6
	// wantedIdeas is how many designs have to be drawn before the first export
	// passes without a question.
	wantedIdeas = 3
	listedFonts = 60
)

//go:embed guide.md
var guideText string

// guide is how to draw a mark, told before a model draws one.
var guide = prompt.New("design/guide.md", guideText)

var aboutDesign = regexp.MustCompile(`(?i)\b(logos?|logotypes?|wordmarks?|lockups?|monograms?|favicons?|brand(ing)?( mark| identity| assets?)?|app icons?|icon set|svg|vector (art|graphics?|drawings?)|emblems?|mascots?)\b`)

// Guidance is what a model is told before it works on task; empty when that
// is not about a logo or a drawing.
func Guidance(task string) string {
	if !aboutDesign.MatchString(task) {
		return ""
	}
	return strings.TrimSpace(guide.Text().String())
}

// Deps are what the tool needs.
type Deps struct {
	// Root is the project, the only place files are read from and written to.
	Root string
	// Renderer draws what is shown to the model; without one it works blind.
	Renderer Renderer
	// Watch records the files that are written; see adapter.Deps.
	Watch func(ctx context.Context, tool string, args json.RawMessage) (done func())
	// Teach has the first drawing come back with how to design well, for a
	// model that was not told by Guidance.
	Teach bool
}

// Studio is the tool of one model, and remembers what it was shown.
type Studio struct {
	deps  Deps
	fonts fonts

	mu     sync.Mutex
	shown  map[[sha256.Size]byte]bool
	ideas  map[string]bool
	asked  bool
	taught bool
}

func New(deps Deps) *Studio {
	return &Studio{deps: deps, fonts: fonts{project: deps.Root}, shown: map[[sha256.Size]byte]bool{}, ideas: map[string]bool{}}
}

var description = prompt.New("design/tool", `Design logos, icons and other vector drawings, and see them. You describe geometry on a grid and the tool writes the SVG, so never write SVG yourself. Actions:
- draw: up to {{.MaxDesigns}} designs in designs, or a saved one by file. One design comes back as a review sheet: large on light and dark with the grid, in one color, at {{.ReviewLargeIcon}}, {{.ReviewMiddleIcon}} and {{.SmallestIcon}} pixels, and with its name. Several come back side by side. Look at the picture and at what is reported, then change the design and draw again.
- export: one design in designs, exactly as it was last drawn, into the directory dir: SVGs of the mark, for dark surfaces and in one color, with the name when there is one, PNGs, a favicon.ico, and <name>.logo.json to draw it again later.
- check: an SVG that exists, by file: shows it and says what is wrong. clean rewrites it: scripts and links removed, viewBox and size made consistent.
- fonts: the installed fonts whose name holds the words of query. Only those and font files in the project can be used.

A design: name (names the files), palette {{lit "{\"ink\":{\"hex\":\"#0F172A\"},\"sun\":{\"from\":\"#F97316\",\"to\":\"#DB2777\",\"angle\":45}}"}}, shapes, and optionally dark (replacement colors for dark surfaces), {{arg "svg_design" "designs.mono_cut"}} (colors that become gaps in the one-color version), wordmark, and width and height for drawings that are not on the {{.DefaultGrid}} by {{.DefaultGrid}} grid of a logo. x goes right, y down, angles are clockwise degrees with {{lit "0"}} at the top.

Shapes, painted in order; fill is a palette name:
- circle x y r; ellipse x y w h; ring x y r width (r is the outer edge); arc x y r width from to, round for round ends
- rect x y w h (x y is the top left) corner; polygon x y r sides corner, or points and corner; star x y r inner sides corner
- petal x y w h: a leaf with tips at the top and bottom; crescent x y r inner w: a disc without one of radius inner that is w to the right
- line points width corner, round for round ends, closed; path d, filled, or with width as a line
- letters text font h, with the middle of the ink at x y and capitals h high
- group shapes, to place or cut several together
For every shape: op cut takes it out of everything before it in its group, op clip keeps only what is inside it (neither needs fill); rotate and scale about its own middle, or about the point about; repeat n copies turned around about (step degrees apart, or evenly all around); mirror x or y adds the mirror image across about; opacity.
wordmark: text, font, fill, height (capitals, as a share of the mark's height, {{.WordmarkHeight}}), gap ({{.WordmarkGap}}), tracking (thousandths, {{lit "-20"}} is slightly tight), below to set it under the mark.`)

func Description() prompt.Text { return description.Text() }

var parameters = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["action"],"properties":{` +
	`"action":{"type":"string","enum":["draw","export","check","clean","fonts"]},` +
	`"designs":{"type":"array","maxItems":6,"items":{"type":"object","additionalProperties":false,"required":["name","palette","shapes"],"properties":{` +
	`"name":{"type":"string","pattern":"^[a-z0-9][a-z0-9-]{0,40}$"},"width":{"type":"number"},"height":{"type":"number"},` +
	`"palette":{"type":"object","additionalProperties":` + colorSchema + `},"dark":{"type":"object","additionalProperties":` + colorSchema + `},` +
	`"mono_cut":{"type":"array","items":{"type":"string"}},` +
	`"shapes":{"type":"array","minItems":1,"items":{"type":"object","required":["shape"],"properties":{` +
	`"shape":{"type":"string","enum":["circle","ellipse","ring","arc","rect","polygon","star","petal","crescent","line","path","letters","group"]},` +
	`"op":{"type":"string","enum":["add","cut","clip"]},"fill":{"type":"string"},"opacity":{"type":"number"},` +
	`"x":{"type":"number"},"y":{"type":"number"},"r":{"type":"number"},"w":{"type":"number"},"h":{"type":"number"},"inner":{"type":"number"},"width":{"type":"number"},"corner":{"type":"number"},"sides":{"type":"integer"},"from":{"type":"number"},"to":{"type":"number"},"round":{"type":"boolean"},"closed":{"type":"boolean"},` +
	`"points":{"type":"array","items":{"type":"array","items":{"type":"number"},"minItems":2,"maxItems":2}},"d":{"type":"string"},"text":{"type":"string"},"font":{"type":"string"},` +
	`"shapes":{"type":"array","description":"group: shapes like these","items":{"type":"object"}},` +
	`"rotate":{"type":"number"},"scale":{"type":"number"},"repeat":{"type":"integer"},"step":{"type":"number"},"about":{"type":"array","items":{"type":"number"},"minItems":2,"maxItems":2},"mirror":{"type":"string","enum":["x","y"]}}}},` +
	`"wordmark":{"type":"object","additionalProperties":false,"required":["text","font","fill"],"properties":{"text":{"type":"string"},"font":{"type":"string"},"fill":{"type":"string"},"height":{"type":"number"},"gap":{"type":"number"},"tracking":{"type":"number"},"below":{"type":"boolean"}}}}}},` +
	`"file":{"type":"string","description":"draw: a .logo.json; check, clean: an .svg; inside the project"},` +
	`"dir":{"type":"string","description":"export: the directory for the files, inside the project"},` +
	`"replace":{"type":"boolean","description":"export: replace files that are there already"},` +
	`"query":{"type":"string","description":"fonts: words of the name, such as inter bold"}}}`)

const colorSchema = `{"type":"object","additionalProperties":false,"properties":{"hex":{"type":"string"},"from":{"type":"string"},"to":{"type":"string"},"angle":{"type":"number"}}}`

// ToolSpec is the tool without a project, to describe it.
func ToolSpec() llm.ToolSpec {
	return llm.ToolSpec{Name: Name, Description: Description(), Parameters: parameters}
}

func (s *Studio) Tool() toolloop.Tool {
	return toolloop.Tool{
		ToolSpec: ToolSpec(),
		Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
			text, _, err := s.run(ctx, raw)
			return text, err
		},
		RunImages: s.run,
	}
}

// Writes says whether an action changes files.
func Writes(action string) bool { return action == "export" || action == "clean" }

func (s *Studio) run(ctx context.Context, raw json.RawMessage) (string, []llm.Image, error) {
	var args struct {
		Action  string `json:"action"`
		Designs []Spec `json:"designs"`
		File    string `json:"file"`
		Dir     string `json:"dir"`
		Replace bool   `json:"replace"`
		Query   string `json:"query"`
	}
	if err := toolloop.DecodeArgs(raw, &args); err != nil {
		return "", nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deps.Watch != nil && Writes(args.Action) {
		defer s.deps.Watch(ctx, "", nil)()
	}
	switch args.Action {
	case "fonts":
		return s.listFonts(args.Query), nil, nil
	case "check", "clean":
		return s.check(ctx, args.File, args.Action == "clean")
	case "draw":
		if len(args.Designs) == 0 && args.File != "" {
			spec, err := s.saved(args.File)
			if err != nil {
				return "", nil, err
			}
			args.Designs = []Spec{spec}
		}
		return s.draw(ctx, args.Designs)
	case "export":
		if len(args.Designs) != 1 {
			return "", nil, errors.New("export one design, the one you chose")
		}
		text, err := s.export(ctx, args.Designs[0], args.Dir, args.Replace)
		return text, nil, err
	}
	return "", nil, fmt.Errorf("there is no action %q", args.Action)
}

func (s *Studio) listFonts(query string) string {
	found := s.fonts.search(query)
	if len(found) == 0 {
		return fmt.Sprintf("No installed font has %q in its name. These families are here: %s. Others can be used once a .ttf or .otf file whose license allows it is in the project.", query, strings.Join(s.fonts.families(), ", "))
	}
	text := strings.Join(found[:min(len(found), listedFonts)], "\n")
	if len(found) > listedFonts {
		text += fmt.Sprintf("\n… and %d more; add a word to query", len(found)-listedFonts)
	}
	return text
}

func (s *Studio) draw(ctx context.Context, specs []Spec) (string, []llm.Image, error) {
	if len(specs) == 0 || len(specs) > maxDesigns {
		return "", nil, fmt.Errorf("draw 1 to %d designs", maxDesigns)
	}
	drawings := make([]*drawing, len(specs))
	for i, spec := range specs {
		d, err := s.fonts.draw(spec)
		if err != nil {
			return "", nil, fmt.Errorf("designs[%d] %s: %w. Nothing was drawn", i, spec.Name, err)
		}
		drawings[i] = d
	}
	var text base.TextBuffer
	var picture image.Image
	var notes []string
	var err error
	if len(drawings) == 1 {
		picture, notes, err = review(ctx, s.deps.Renderer, drawings[0])
	} else {
		picture, err = compare(ctx, s.deps.Renderer, drawings)
	}
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}
	blind := err != nil
	if blind {
		text.Addf("The designs are sound but could not be shown: %v. Say in your report that nobody has looked at them.\n", err)
	}
	for i, d := range drawings {
		s.shown[d.key()] = true
		s.ideas[d.form()] = true
		found := d.problems()
		if len(drawings) == 1 {
			found = append(found, notes...)
		}
		text.Addf("\n%d. %s: ", i+1, d.spec.Name)
		if len(found) == 0 {
			text.Add("nothing to report from its measures.\n")
			continue
		}
		text.Add("\n")
		for _, problem := range found {
			text.Add("   - " + problem + "\n")
		}
	}
	if blind {
		return strings.TrimSpace(text.String()), nil, nil
	}
	if s.deps.Teach && !s.taught {
		s.taught = true
		text.Add("\n" + strings.TrimSpace(guide.Text().String()) + "\n")
	}
	text.Add("\nNow judge the picture. Start with the 16 pixel version: can you tell what it is? ")
	if len(drawings) > 1 {
		text.Add("Say which idea is strongest and why, then draw that one alone and refine it.")
	} else {
		text.Add("Name what is weakest, change it and draw again; export once nothing stands out any more.")
	}
	data, err := encodePNG(picture)
	if err != nil {
		return "", nil, err
	}
	img, err := llm.PrepareImage(data)
	if err != nil {
		return "", nil, err
	}
	return strings.TrimSpace(text.String()), []llm.Image{img}, nil
}

// key tells a design from any other.
func (d *drawing) key() [sha256.Size]byte {
	data, err := json.Marshal(d.spec)
	if err != nil {
		return [sha256.Size]byte{}
	}
	return sha256.Sum256(data)
}

// form is a design without what makes a variation of one idea: the kinds of
// its shapes, and not their colors, places or measures.
func (d *drawing) form() string {
	var kinds func(shapes []Shape) string
	kinds = func(shapes []Shape) string {
		out := ""
		for _, shape := range shapes {
			out += shape.Kind + shape.Op + shape.Text + "(" + kinds(shape.Shapes) + ")"
		}
		return out
	}
	return kinds(d.spec.Shapes)
}

func (s *Studio) check(ctx context.Context, file string, clean bool) (string, []llm.Image, error) {
	path, err := s.inside(file)
	if err != nil {
		return "", nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	tidy, found, err := sanitize(data)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", file, err)
	}
	var text base.TextBuffer
	text.Addf("%s: %s by %s, %d elements, %d path points, %d bytes.\n", file, number(found.Width), number(found.Height), found.Elements, found.Nodes, len(data))
	if len(found.Removed) > 0 {
		verb := "It has what does not belong in an SVG"
		if clean {
			verb = "Removed"
		}
		text.Addf("%s: %s.\n", verb, strings.Join(found.Removed, ", "))
	}
	if found.Text {
		text.Add("It has text that looks different where its font is missing; in a logo, use letters or a wordmark of a design, which are outlines.\n")
	}
	if found.Nodes > 400 {
		text.Add("It has many points for a drawing that should stay crisp when small.\n")
	}
	if clean {
		if err := fileio.WriteAtomic(path, tidy, 0o644); err != nil {
			return "", nil, err
		}
		text.Addf("Rewrote it with %d bytes, viewBox 0 0 %s %s.\n", len(tidy), number(found.Width), number(found.Height))
	}
	picture, err := reviewFile(ctx, s.deps.Renderer, tidy, found.Width, found.Height)
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}
	if err != nil {
		text.Addf("It could not be shown: %v.", err)
		return text.String(), nil, nil
	}
	shown, err := encodePNG(picture)
	if err != nil {
		return "", nil, err
	}
	img, err := llm.PrepareImage(shown)
	if err != nil {
		return "", nil, err
	}
	return strings.TrimSpace(text.String()), []llm.Image{img}, nil
}

// inside is the path of a file of the project.
func (s *Studio) inside(name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", errors.New("say which file or directory, relative to the project")
	}
	path := filepath.FromSlash(name)
	if !filepath.IsAbs(path) {
		path = filepath.Join(s.deps.Root, path)
	}
	// Resolved, so that a link does not lead out of the project.
	resolved := fspath.ResolveLenient(path)
	if !fspath.Within(fspath.ResolveLenient(s.deps.Root), resolved) {
		return "", fmt.Errorf("%s is not in the project", name)
	}
	return resolved, nil
}

func (s *Studio) saved(name string) (Spec, error) {
	path, err := s.inside(name)
	if err != nil {
		return Spec{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Spec{}, err
	}
	var spec Spec
	if err := toolloop.DecodeArgs(data, &spec); err != nil {
		return Spec{}, fmt.Errorf("%s is not a saved design: %w", name, err)
	}
	return spec, nil
}
