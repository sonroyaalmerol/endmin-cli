package tui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

type footerState struct {
	cwd        string
	home       string
	branch     string
	stage      string
	model      string
	primary    string
	effort     string
	driver     string
	usage      *usageData
	statuses   map[string]string
	hideStatus bool
}

func (f footerState) render(lay common.Layout, st styles.Styles) string {
	content := lay.Content()
	lines := make([]string, 0, 3)
	if lay.Short {
		lines = append(lines, f.shortLine(content, st))
	} else {
		lines = append(lines, f.cwdLine(lay.Compact, content, st))
		if stats := f.statsLine(lay.Compact, content, st); stats != "" {
			lines = append(lines, stats)
		}
	}
	if !f.hideStatus {
		if status := f.statusLine(content, st); status != "" {
			lines = append(lines, status)
		}
	}
	for i := range lines {
		lines[i] = common.Indent(common.Fit(lines[i], content), styles.Gutter)
	}
	return strings.Join(lines, "\n")
}

func (f footerState) cwdLine(compact bool, width int, st styles.Styles) string {
	short := common.ShortenHome(f.cwd, f.home)
	withBranch := short
	if f.branch != "" {
		withBranch += " (" + f.branch + ")"
	}
	full := withBranch
	if f.stage != "" {
		full += " • " + f.stage
	}
	if compact {
		return st.Footer.Cwd.Render(common.FirstFit(width, full, withBranch, short, filepath.Base(f.cwd)))
	}
	return st.Footer.Cwd.Render(common.Fit(full, width))
}

func (f footerState) shortLine(width int, st styles.Styles) string {
	left := st.Footer.Cwd.Render(common.ShortenHome(f.cwd, f.home))
	right := f.modelLabel()
	text, style := f.context(st)
	if text != "" {
		if right == "" {
			right = style.Render(text)
		} else {
			right += " " + style.Render(text)
		}
	}
	return common.Columns(left, right, width)
}

func (f footerState) statsLine(compact bool, width int, st styles.Styles) string {
	left := f.statsLeft(st)
	right := f.modelLabel()
	if !compact && f.primary != "" && f.model != "" && f.model != f.primary {
		right = "stage " + right
	}
	if f.effort != "" {
		if right == "" {
			right = f.effort
		} else {
			right += " • " + f.effort
		}
	}
	if right == "" {
		return common.Fit(left, width)
	}
	return common.Columns(left, st.Footer.Stats.Render(right), width)
}

func (f footerState) modelLabel() string {
	return common.ProviderModelLabel(f.model, f.driver)
}

func (f footerState) statsLeft(st styles.Styles) string {
	parts := make([]string, 0, 2)
	if f.usage != nil && f.usage.Meta != nil {
		if f.usage.Meta.PromptTokens > 0 {
			parts = append(parts, "↑"+common.FormatTokens(int(f.usage.Meta.PromptTokens)))
		}
		if f.usage.Meta.CompletionTokens > 0 {
			parts = append(parts, "↓"+common.FormatTokens(int(f.usage.Meta.CompletionTokens)))
		}
	}
	left := st.Footer.Stats.Render(strings.Join(parts, " "))
	text, style := f.context(st)
	context := style.Render(text)
	if len(parts) == 0 {
		return context
	}
	return left + " " + context
}

func (f footerState) context(st styles.Styles) (string, lipgloss.Style) {
	if f.usage == nil || f.usage.Size <= 0 {
		return "0%", st.Footer.Stats
	}
	percent := f.usage.Used * 100 / f.usage.Size
	text := fmt.Sprintf("%d%%/%s", percent, common.FormatTokens(int(f.usage.Size)))
	switch {
	case f.usage.Used*100 > 90*f.usage.Size:
		return text, st.Footer.Error
	case f.usage.Used*100 > 70*f.usage.Size:
		return text, st.Footer.Warning
	default:
		return text, st.Footer.Context
	}
}

func (f footerState) statusLine(width int, st styles.Styles) string {
	if len(f.statuses) == 0 {
		return ""
	}
	keys := make([]string, 0, len(f.statuses))
	for key := range f.statuses {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	texts := make([]string, 0, len(keys))
	for _, key := range keys {
		text := strings.TrimSpace(f.statuses[key])
		if text == "" {
			continue
		}
		texts = append(texts, text)
	}
	if len(texts) == 0 {
		return ""
	}
	return common.Fit(st.Footer.Status.Render(strings.Join(texts, " ")), width)
}
