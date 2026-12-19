// Package frontend makes models do frontend work the way a careful designer
// would: reuse the components a project has, build the components before the
// pages when there are none, and look at the result in a browser.
//
// Models skip such advice when it is only advice. So this package finds out
// what a project has, instead of asking a model to, and checks what can be
// checked: that a plan for new UI accounts for every component, and that
// whoever changed the UI looked at it. Any workflow can use it.
package frontend

import (
	_ "embed"
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

//go:embed frontend.md
var rulesText string

//go:embed fresh.md
var freshText string

// rules are what a model is told before it works on UI; freshRules follow
// for a project with no UI of its own yet.
var (
	rules      = prompt.New("frontend/frontend.md", rulesText)
	freshRules = prompt.New("frontend/fresh.md", freshText)
	lookAgain  = prompt.New("frontend/look-again", `changed: {{.Files}}. Start the app, open the changed pages with the {{tool "browser"}} tool, and take screenshots at widths {{.DesktopWidth}} and {{.PhoneWidth}}. Judge them as a designer would, fix what is wrong, look again, and then submit. Only if it truly cannot be run or opened, submit again with the exact error you got`, "Files")
)

// Components are what a component library is expected to have.
var Components = []string{
	"Container", "Grid", "Flex", "Stack", "Box", "Surface", "Divider", "Separator", "Aspect Ratio", "Scroll Area", "Resizable", "Split Pane", "Masonry",
	"Navbar", "App Bar", "Header", "Sidebar", "Navigation Rail", "Breadcrumbs", "Tabs", "Pagination", "Stepper", "Wizard", "Menu", "Navigation Menu", "Mega Menu", "Bottom Navigation", "Link", "Command Palette",
	"Text Input", "Textarea", "Password Input", "Number Input", "Checkbox", "Radio Group", "Switch", "Toggle", "Select", "Dropdown", "Multi-Select", "Tag Input", "Autocomplete", "Combobox", "Slider", "Range Slider",
	"Date Picker", "Date Range Picker", "Time Picker", "File Upload", "Dropzone", "Color Picker", "Rating", "Pin Input", "OTP Input", "Rich Text Editor", "Form Field", "Label", "Helper Text",
	"Button", "Icon Button", "Button Group", "Segmented Control", "Split Button", "Floating Action Button", "Toggle Button",
	"Table", "Data Grid", "Card", "List", "Tree View", "Accordion", "Collapsible", "Avatar", "Avatar Group", "Badge", "Tag", "Chip", "Key-Value List", "Description List", "Timeline", "Calendar", "Scheduler", "Carousel", "Code Block", "Syntax Highlighter", "Stat Card", "KPI Card",
	"Alert", "Callout", "Toast", "Snackbar", "Banner", "Progress Bar", "Spinner", "Loader", "Skeleton", "Empty State",
	"Modal", "Dialog", "Alert Dialog", "Drawer", "Sheet", "Popover", "Tooltip", "Dropdown Menu", "Context Menu", "Backdrop", "Overlay",
	"Heading", "Text", "Paragraph", "Blockquote", "Keyboard Shortcut", "Icon", "Image",
	"Portal", "Focus Trap", "Visually Hidden", "Transition", "Collapse", "Theme Provider",
}

// libraries are packages that bring components, by a prefix of their name.
var libraries = map[string]string{
	"@mui/material": "MUI", "@mui/joy": "MUI Joy", "@chakra-ui/": "Chakra UI", "@mantine/core": "Mantine", "antd": "Ant Design", "@radix-ui/": "Radix UI", "radix-ui": "Radix UI",
	"@headlessui/": "Headless UI", "@heroui/": "HeroUI", "@nextui-org/": "NextUI", "react-aria-components": "React Aria Components", "@base-ui-components/": "Base UI", "@base-ui/": "Base UI", "@ark-ui/": "Ark UI",
	"@fluentui/": "Fluent UI", "@carbon/react": "Carbon", "@shopify/polaris": "Polaris", "primereact": "PrimeReact", "primevue": "PrimeVue", "primeng": "PrimeNG", "vuetify": "Vuetify", "element-plus": "Element Plus",
	"naive-ui": "Naive UI", "quasar": "Quasar", "@nuxt/ui": "Nuxt UI", "reka-ui": "Reka UI", "radix-vue": "Radix Vue", "@angular/material": "Angular Material", "bits-ui": "Bits UI", "@skeletonlabs/": "Skeleton", "flowbite": "Flowbite",
	"daisyui": "daisyUI", "bootstrap": "Bootstrap", "react-bootstrap": "React Bootstrap", "semantic-ui": "Semantic UI", "@shoelace-style/shoelace": "Shoelace", "@awesome.me/webawesome": "Web Awesome", "grommet": "Grommet", "rsuite": "React Suite",
}

// frameworks are packages whose presence makes a project a frontend.
var frameworks = []string{"react", "react-dom", "vue", "svelte", "solid-js", "preact", "@angular/core", "lit", "astro", "next", "nuxt", "htmx.org", "alpinejs", "tailwindcss", "@builder.io/qwik"}

// componentDirs are the names of directories that hold components.
var componentDirs = []string{"components", "component", "ui", "primitives", "design-system", "widgets", "atoms", "molecules", "organisms", "elements"}

// skipped directories hold no source of the project's own.
var skipped = []string{"node_modules", "vendor", "dist", "build", "out", "target", "coverage", "storybook-static", "__tests__", "testdata"}

var (
	componentFiles = []string{".tsx", ".jsx", ".vue", ".svelte", ".astro", ".templ"}
	styleFiles     = []string{".css", ".scss", ".sass", ".less", ".styl", ".html", ".htm", ".hbs", ".ejs", ".njk", ".liquid", ".erb", ".twig", ".gohtml", ".tmpl"}
)

// maxWalked bounds how much of a repository Scan looks at, maxNamed how many
// components it names to a model.
const (
	maxWalked = 40000
	maxNamed  = 250
)

// Project is what a repository has of a frontend.
type Project struct {
	// Frontend says there is one.
	Frontend bool
	// Libraries are the component libraries it depends on.
	Libraries []string
	// Components are its own components, by directory.
	Components map[string][]string
}

// Scan finds out what the repository at root has.
func Scan(root string) Project {
	p := Project{Components: map[string][]string{}}
	walked := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if walked++; walked > maxWalked {
			return fs.SkipAll
		}
		if err != nil || entry == nil {
			return nil
		}
		name := entry.Name()
		switch {
		case entry.IsDir():
			if path != root && (strings.HasPrefix(name, ".") || slices.Contains(skipped, name)) {
				return fs.SkipDir
			}
		case name == "package.json":
			p.addPackage(path)
		case slices.Contains(componentFiles, filepath.Ext(name)):
			p.Frontend = true
			p.addComponent(root, path)
		}
		return nil
	})
	if err != nil {
		return p
	}
	for _, names := range p.Components {
		slices.Sort(names)
	}
	return p
}

func (p *Project) addPackage(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var file struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if json.Unmarshal(data, &file) != nil {
		return
	}
	for _, dependencies := range []map[string]string{file.Dependencies, file.DevDependencies} {
		for name := range dependencies {
			p.Frontend = p.Frontend || slices.Contains(frameworks, name)
			for prefix, library := range libraries {
				matches := name == prefix || strings.HasSuffix(prefix, "/") && strings.HasPrefix(name, prefix)
				if !matches {
					continue
				}
				p.Frontend = true
				if !slices.Contains(p.Libraries, library) {
					p.Libraries = append(p.Libraries, library)
				}
			}
		}
	}
	slices.Sort(p.Libraries)
}

func (p *Project) addComponent(root, path string) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return
	}
	dir, file := filepath.Split(filepath.ToSlash(rel))
	dir = strings.TrimSuffix(dir, "/")
	name := strings.TrimSuffix(file, filepath.Ext(file))
	for _, other := range []string{".test", ".spec", ".stories", ".story"} {
		if strings.HasSuffix(name, other) {
			return
		}
	}
	// A component in a directory of its own is known by the directory.
	if at := strings.LastIndexByte(dir, '/'); at >= 0 && (strings.EqualFold(name, "index") || plain(name) == plain(dir[at+1:])) {
		dir, name = dir[:at], dir[at+1:]
	}
	if !slices.ContainsFunc(strings.Split(dir, "/"), func(part string) bool { return slices.Contains(componentDirs, strings.ToLower(part)) }) {
		return
	}
	if !slices.Contains(p.Components[dir], name) {
		p.Components[dir] = append(p.Components[dir], name)
	}
}

// Missing are the Components that the project has none of its own for.
func (p Project) Missing() []string {
	have := map[string]bool{}
	for _, names := range p.Components {
		for _, name := range names {
			have[plain(name)] = true
		}
	}
	var missing []string
	for _, name := range Components {
		if key := plain(name); !have[key] && !have[strings.TrimSuffix(key, "s")] && !have[key+"s"] {
			missing = append(missing, name)
		}
	}
	return missing
}

// plain is a component's name without how it is written: DropdownMenu and
// dropdown-menu are the same.
func plain(name string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, name)
}

var (
	// Words that mean a frontend by themselves, and ones that do only in a
	// project that has one.
	aboutUI  = regexp.MustCompile(`(?i)\b(front[- ]?end|ui|ux|user interface|web ?(?:site|page|app|ui)s?|web applications?|landing page|home ?page|css|tailwind|design system|component library|responsive|dark mode|react|vue|svelte|next\.?js|nuxt|astro)\b`)
	mayBeUI  = regexp.MustCompile(`(?i)\b(dashboard|layout|styl(?:e|es|ing)|components?|light mode|themes?|colou?rs?|spacing|button|modal|dialog|sidebar|nav(?:bar|igation)|forms?|animations?|pages?|screen|angular|html|looks?)\b`)
	terminal = regexp.MustCompile(`(?i)\b(tui|terminal|command[- ]line|cli)\b`)
	makesNew = regexp.MustCompile(`(?i)\b(from scratch|greenfield|brand[- ]new|build|create|make|develop|design|bootstrap|scaffold|start|write|code)\b`)
	redoes   = regexp.MustCompile(`(?i)\b(from scratch|re-?design(?:s|ed|ing)?|revamp(?:s|ed|ing)?|overhaul(?:s|ed|ing)?|re-?build(?:s|ing)?|re-?do|modern(?:ize|ise)|face-?lift|new (?:look|design|ui|front-?end))\b`)
)

// About says whether a task is about the UI of a project.
func (p Project) About(task string) bool {
	if terminal.MatchString(task) && !strings.Contains(strings.ToLower(task), "web") {
		return false
	}
	return aboutUI.MatchString(task) || p.Frontend && mayBeUI.MatchString(task)
}

// Fresh says whether a task makes a UI from nothing or redoes a whole one.
func (p Project) Fresh(task string) bool {
	if !p.About(task) {
		return false
	}
	return redoes.MatchString(task) || len(p.Components) == 0 && len(p.Libraries) == 0 && makesNew.MatchString(task)
}

// Guidance is what a model is told before it works on task; empty when that
// has nothing to do with a frontend.
func (p Project) Guidance(task string) string {
	if !p.About(task) {
		return ""
	}
	var b base.TextBuffer
	b.Add(rules.Text().String())
	b.Add("\n### What the project has\n\n")
	if len(p.Libraries) > 0 {
		b.Add("Component libraries it depends on: " + strings.Join(p.Libraries, ", ") + ". Use their components.\n")
	}
	if len(p.Components) == 0 {
		b.Add("No components of its own were found; look once more where this project would keep them.\n")
	} else {
		b.Add("Its own components, found by the harness in the files:\n")
		left := maxNamed
		for _, dir := range slices.Sorted(maps.Keys(p.Components)) {
			names := p.Components[dir]
			if left <= 0 {
				b.Add("- more in other directories; search before you write one\n")
				break
			}
			shown := names[:min(len(names), left)]
			left -= len(shown)
			b.Add("- " + dir + ": " + strings.Join(shown, ", "))
			if len(shown) < len(names) {
				b.Addf(" and %d more", len(names)-len(shown))
			}
			b.Add("\n")
		}
	}
	if p.Fresh(task) {
		b.Add("\n" + freshRules.Text().String() + "\nComponents the project has none of its own for: " + strings.Join(p.Missing(), ", ") + ".\n")
	}
	return b.String()
}

// Unplanned are the components a plan for new UI says nothing about.
func (p Project) Unplanned(plan string) []string {
	text := plain(plan)
	var out []string
	for _, name := range p.Missing() {
		if !strings.Contains(text, strings.TrimSuffix(plain(name), "s")) {
			out = append(out, name)
		}
	}
	return out
}

// IsUI says whether a file decides how something looks.
func IsUI(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return slices.Contains(componentFiles, ext) || slices.Contains(styleFiles, ext)
}
