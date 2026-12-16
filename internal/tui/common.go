package tui

import (
	tea "charm.land/bubbletea/v2"
	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
	"fmt"
	"github.com/charmbracelet/x/ansi"
	"strconv"
	"strings"
	"time"
)

type Common struct {
	Styles *Styles
	Cwd    string
	Home   string
	// Quiet stops the spinners: the run shows no sign of life.
	Quiet bool
}

// quietFrame stands where the spinner is while nothing happens.
const quietFrame = "◌"

// spinner is the spinner's frame at now, or a still mark while the run is
// quiet.
func (c *Common) spinner(now time.Time) string {
	if c.Quiet {
		return quietFrame
	}
	return SpinnerFrame(now)
}

// WrapRows splits text into rows no wider than width. Rows are substrings of
// text, not copies, unless a line had to be wrapped.
func WrapRows(text string, width int) []string {
	if width < 1 {
		width = 1
	}
	lines := make([]string, 0, strings.Count(text, "\n")+1)
	for rest := text; ; {
		line, more, found := strings.Cut(rest, "\n")
		if line == "" || ansi.StringWidth(line) <= width {
			lines = append(lines, line)
		} else {
			lines = append(lines, strings.Split(ansi.Wrap(line, width, ""), "\n")...)
		}
		if !found {
			return lines
		}
		rest = more
	}
}

func VisualRows(text string, width int) int {
	if width < 1 {
		width = 1
	}
	rows := 0
	for _, line := range strings.Split(text, "\n") {
		cells := ansi.StringWidth(line)
		lineRows := (cells + width - 1) / width
		if lineRows < 1 {
			lineRows = 1
		}
		rows += lineRows
	}
	return rows
}

func BgCodes(bg lipgloss.Style) (string, string) {
	background := bg.GetBackground()
	rendered := lipgloss.NewStyle().Background(background).Render(" ")
	idx := strings.Index(rendered, " ")
	if idx < 0 {
		return "", ""
	}
	return rendered[:idx], rendered[idx+1:]
}

func FillLine(line string, bg lipgloss.Style, width int) string {
	if width <= 0 {
		return line
	}
	line = Clip(line, width)
	prefix, suffix := BgCodes(bg)
	if prefix == "" {
		return line + strings.Repeat(" ", max(width-ansi.StringWidth(line), 0))
	}
	line = strings.ReplaceAll(line, "\x1b[0m", "\x1b[0m"+prefix)
	line = strings.ReplaceAll(line, "\x1b[m", "\x1b[m"+prefix)
	padding := width - ansi.StringWidth(line)
	if padding < 0 {
		line = Clip(line, width)
		padding = width - ansi.StringWidth(line)
	}
	return prefix + line + strings.Repeat(" ", max(padding, 0)) + suffix
}

func FillBlock(text string, bg lipgloss.Style, width int) string {
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = FillLine(lines[i], bg, width)
	}
	return strings.Join(lines, "\n")
}

func FormatTokens(n int) string {
	if n < 1000 {
		return strconv.Itoa(n)
	}
	switch {
	case n < 10000:
		return trimZero(fmt.Sprintf("%.1fk", float64(n)/1000))
	case n < 1000000:
		return fmt.Sprintf("%dk", n/1000)
	default:
		return trimZero(fmt.Sprintf("%.1fM", float64(n)/1000000))
	}
}

func trimZero(s string) string {
	return strings.Replace(s, ".0", "", 1)
}

func ShortenHome(path, home string) string {
	if home == "" {
		return path
	}
	home = strings.TrimSuffix(home, "/")
	if path == home {
		return "~"
	}
	if strings.HasPrefix(path, home+"/") {
		return "~" + strings.TrimPrefix(path, home)
	}
	return path
}

func ProviderModelLabel(model string) string {
	if model == "" {
		return "no model"
	}
	if index := strings.Index(model, "/"); index > 0 {
		return "(" + model[:index] + ") " + model[index+1:]
	}
	return model
}

func FuzzyScore(query, candidate string) (int, bool) {
	if query == "" {
		return 0, true
	}
	q := strings.ToLower(query)
	c := strings.ToLower(candidate)
	score := 0
	qi := 0
	prev := -2
	for ci := 0; ci < len(c) && qi < len(q); ci++ {
		if c[ci] != q[qi] {
			continue
		}
		add := 1
		switch {
		case ci == 0:
			add += 20
		case isBoundary(c[ci-1]):
			add += 12
		case ci == prev+1:
			add += 6
		}
		if prev >= 0 && ci > prev+1 {
			add -= 2 * (ci - prev - 1)
		}
		score += add
		prev = ci
		qi++
	}
	if qi < len(q) {
		return 0, false
	}
	if strings.HasPrefix(c, q) {
		score += 30
	}
	score -= len(c) / 4
	return score, true
}

func isBoundary(b byte) bool {
	switch b {
	case '-', '_', '.', '/', ' ', '@', ':':
		return true
	}
	return false
}

func RankMatches(query string, candidates []string, limit int) []string {
	type scored struct {
		value string
		score int
	}
	matches := make([]scored, 0, len(candidates))
	for _, candidate := range candidates {
		score, ok := FuzzyScore(query, candidate)
		if !ok {
			continue
		}
		matches = append(matches, scored{value: candidate, score: score})
	}
	for i := 1; i < len(matches); i++ {
		for j := i; j > 0; j-- {
			if matches[j].score > matches[j-1].score ||
				(matches[j].score == matches[j-1].score && matches[j].value < matches[j-1].value) {
				matches[j], matches[j-1] = matches[j-1], matches[j]
				continue
			}
			break
		}
	}
	out := make([]string, 0, len(matches))
	for i, match := range matches {
		if limit > 0 && i >= limit {
			break
		}
		out = append(out, match.value)
	}
	return out
}

type Markdown struct {
	styles Styles
	cache  map[int]*glamour.TermRenderer
	// gaps are the blank rows between blocks of two kinds, plus one; zero
	// is not measured yet.
	gaps [blockKinds][blockKinds]uint8
}

func NewMarkdown(st Styles) *Markdown {
	return &Markdown{styles: st, cache: map[int]*glamour.TermRenderer{}}
}

func (m *Markdown) Render(text string, width int) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	width = WidthOr(width)
	if width < 8 {
		return strings.TrimRight(text, "\n")
	}
	renderer := m.cache[width]
	if renderer == nil {
		built, err := glamour.NewTermRenderer(glamour.WithStyles(m.styles.MarkdownConfig()), glamour.WithWordWrap(width))
		if err != nil {
			return strings.TrimRight(text, "\n")
		}
		renderer = built
		m.cache[width] = renderer
	}
	out, err := renderer.Render(strings.ReplaceAll(text, "\t", strings.Repeat(" ", diffTabWidth)))
	if err != nil {
		return strings.TrimRight(text, "\n")
	}
	return strings.TrimRight(compactANSI(out), "\n")
}

const animTickDelay = 33 * time.Millisecond

type animTickMsg struct {
	gen int
}

func animTickCmd(gen int) tea.Cmd {
	return tea.Tick(animTickDelay, func(time.Time) tea.Msg {
		return animTickMsg{gen: gen}
	})
}

func (a *ui) ensureAnim() tea.Cmd {
	if a.animArmed || !a.needsAnim() {
		return nil
	}
	a.animArmed = true
	a.animGen++
	return animTickCmd(a.animGen)
}

func (a *ui) needsAnim() bool {
	return a.working() || a.tr.Backlog()
}

var SpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

const frameDelay = 80 * time.Millisecond

type Spinner struct {
	now time.Time
}

func SpinnerFrame(now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	idx := int(now.UnixMilli()/frameDelay.Milliseconds()) % len(SpinnerFrames)
	if idx < 0 {
		idx += len(SpinnerFrames)
	}
	return SpinnerFrames[idx]
}

func (s *Spinner) Advance(now time.Time) {
	s.now = now
}

func (s *Spinner) Render() string {
	return SpinnerFrame(s.now)
}
