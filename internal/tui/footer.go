package tui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"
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

func (f footerState) render(lay Layout, st Styles) string {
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
		lines[i] = Indent(Fit(lines[i], content), Gutter)
	}
	return strings.Join(lines, "\n")
}

func (f footerState) cwdLine(compact bool, width int, st Styles) string {
	short := ShortenHome(f.cwd, f.home)
	withBranch := short
	if f.branch != "" {
		withBranch += " (" + f.branch + ")"
	}
	full := withBranch
	if f.stage != "" {
		full += " • " + f.stage
	}
	if compact {
		return st.Footer.Cwd.Render(FirstFit(width, full, withBranch, short, filepath.Base(f.cwd)))
	}
	return st.Footer.Cwd.Render(Fit(full, width))
}

func (f footerState) shortLine(width int, st Styles) string {
	left := st.Footer.Cwd.Render(ShortenHome(f.cwd, f.home))
	right := f.modelLabel()
	text, style := f.context(st)
	if text != "" {
		if right == "" {
			right = style.Render(text)
		} else {
			right += " " + style.Render(text)
		}
	}
	return Columns(left, right, width)
}

func (f footerState) statsLine(compact bool, width int, st Styles) string {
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
		return Fit(left, width)
	}
	return Columns(left, st.Footer.Stats.Render(right), width)
}

func (f footerState) modelLabel() string {
	return ProviderModelLabel(f.model, f.driver)
}

func (f footerState) statsLeft(st Styles) string {
	parts := make([]string, 0, 2)
	if f.usage != nil && f.usage.Meta != nil {
		if f.usage.Meta.PromptTokens > 0 {
			parts = append(parts, "↑"+FormatTokens(int(f.usage.Meta.PromptTokens)))
		}
		if f.usage.Meta.CompletionTokens > 0 {
			parts = append(parts, "↓"+FormatTokens(int(f.usage.Meta.CompletionTokens)))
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

func (f footerState) context(st Styles) (string, lipgloss.Style) {
	if f.usage == nil || f.usage.Size <= 0 {
		return "0%", st.Footer.Stats
	}
	percent := f.usage.Used * 100 / f.usage.Size
	text := fmt.Sprintf("%d%%/%s", percent, FormatTokens(int(f.usage.Size)))
	switch {
	case f.usage.Used*100 > 90*f.usage.Size:
		return text, st.Footer.Error
	case f.usage.Used*100 > 70*f.usage.Size:
		return text, st.Footer.Warning
	default:
		return text, st.Footer.Context
	}
}

func (f footerState) statusLine(width int, st Styles) string {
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
	return Fit(st.Footer.Status.Render(strings.Join(texts, " ")), width)
}
