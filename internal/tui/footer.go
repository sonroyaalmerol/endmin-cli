package tui

import (
	"fmt"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

type footerState struct {
	cwd      string
	home     string
	branch   string
	stage    string
	model    string
	primary  string
	effort   string
	driver   string
	usage    *usageData
	statuses map[string]string
}

func (f footerState) render(width int, st styles) string {
	if width <= 0 {
		width = 80
	}
	lines := []string{f.cwdLine(st)}
	if stats := f.statsLine(width, st); stats != "" {
		lines = append(lines, stats)
	}
	if status := f.statusLine(st); status != "" {
		lines = append(lines, status)
	}
	for i := range lines {
		lines[i] = ansi.Truncate(lines[i], width, "…")
	}
	return strings.Join(lines, "\n")
}

func (f footerState) cwdLine(st styles) string {
	cwd := shortenHome(f.cwd, f.home)
	if f.branch != "" {
		cwd += " (" + f.branch + ")"
	}
	if f.stage != "" {
		cwd += " • " + f.stage
	}
	return st.dim.Render(cwd)
}

func (f footerState) statsLine(width int, st styles) string {
	left := f.statsLeft(st)
	right := f.modelLabel()
	if f.primary != "" && f.model != "" && f.model != f.primary {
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
		return left
	}
	rightWidth := lipgloss.Width(right)
	if rightWidth >= width {
		return st.dim.Render(ansi.Truncate(right, width, "…"))
	}
	if lipgloss.Width(left)+rightWidth+2 > width {
		left = ansi.Truncate(left, max(width-rightWidth-3, 0), "…")
	}
	padding := width - lipgloss.Width(left) - rightWidth
	if padding < 2 {
		padding = 2
	}
	return left + strings.Repeat(" ", padding) + st.dim.Render(right)
}

func (f footerState) modelLabel() string {
	return providerModelLabel(f.model, f.driver)
}

func providerModelLabel(model, driver string) string {
	if model == "" {
		return "no model"
	}
	if index := strings.Index(model, "/"); index > 0 {
		return "(" + model[:index] + ") " + model[index+1:]
	}
	if driver == agyDriverName || modelconfig.IsAntigravity(model) {
		return "(" + modelconfig.DriverProvider + ") " + model
	}
	return model
}

func (f footerState) statsLeft(st styles) string {
	parts := make([]string, 0, 2)
	if f.usage != nil && f.usage.Meta != nil {
		if f.usage.Meta.PromptTokens > 0 {
			parts = append(parts, "↑"+formatTokens(int(f.usage.Meta.PromptTokens)))
		}
		if f.usage.Meta.CompletionTokens > 0 {
			parts = append(parts, "↓"+formatTokens(int(f.usage.Meta.CompletionTokens)))
		}
	}
	left := st.dim.Render(strings.Join(parts, " "))
	text, style := f.context(st)
	context := style.Render(text)
	if left == "" {
		return context
	}
	return left + " " + context
}

func (f footerState) context(st styles) (string, lipgloss.Style) {
	if f.usage == nil || f.usage.Size <= 0 {
		return "0%", st.dim
	}
	percent := f.usage.Used * 100 / f.usage.Size
	text := fmt.Sprintf("%d%%/%s", percent, formatTokens(int(f.usage.Size)))
	switch {
	case f.usage.Used*100 > 90*f.usage.Size:
		return text, st.errorStyle
	case f.usage.Used*100 > 70*f.usage.Size:
		return text, st.warning
	default:
		return text, st.text
	}
}

func (f footerState) statusLine(st styles) string {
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
	return st.dim.Render(strings.Join(texts, " "))
}
