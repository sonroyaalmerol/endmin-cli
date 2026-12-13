package chat

import (
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
)

type PlanItem struct {
	base
	entries []PlanEntry
}

func NewPlanItem(c *common.Common, md *common.Markdown, model string) *PlanItem {
	return &PlanItem{base: newBase(c, md, model)}
}

func (i *PlanItem) GroupRole() GroupRole {
	return RoleMember
}

func (i *PlanItem) Kind() string {
	return "plan"
}

func (i *PlanItem) Plan() []PlanEntry {
	return i.entries
}

func (i *PlanItem) SetEntries(entries []PlanEntry) {
	i.entries = entries
	i.Bump()
}

func (i *PlanItem) Restore(entries []PlanEntry) *PlanItem {
	i.entries = append([]PlanEntry(nil), entries...)
	i.final = true
	i.Bump()
	return i
}

func (i *PlanItem) Render(width int) string {
	if len(i.entries) == 0 {
		return ""
	}
	return i.render(width, func(w int) string {
		st := i.common.Styles
		lines := make([]string, 0, len(i.entries))
		for _, entry := range i.entries {
			icon := st.Base.Dim.Render("○")
			text := st.Base.Muted.Render(entry.Content)
			switch entry.Status {
			case "completed":
				icon = st.Base.Success.Render("✓")
			case "in_progress":
				icon = st.Base.Warning.Render("◐")
				text = st.Base.Text.Render(entry.Content)
			}
			lines = append(lines, common.Hang(icon+" ", text, w))
		}
		return strings.Join(lines, "\n")
	})
}
