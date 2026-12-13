package chat

import (
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
)

type BannerItem struct {
	base
	text    string
	current string
	primary string
	driver  string
}

func NewBannerItem(c *common.Common, md *common.Markdown, text, model, primary, driver string) *BannerItem {
	item := &BannerItem{base: newBase(c, md, model), text: text, current: model, primary: primary, driver: driver}
	item.final = true
	return item
}

func (i *BannerItem) GroupRole() GroupRole {
	return RoleReset
}

func (i *BannerItem) Kind() string {
	return "banner"
}

func (i *BannerItem) Text() string {
	return i.text
}

func (i *BannerItem) SetModelContext(current, primary, driver string) {
	if i.current == current && i.primary == primary && i.driver == driver {
		return
	}
	i.current = current
	i.primary = primary
	i.driver = driver
	i.Bump()
}

func (i *BannerItem) Render(width int) string {
	return i.render(width, func(w int) string {
		text := i.text
		if i.current != "" && i.primary != "" && i.current != i.primary {
			text += " · " + common.ProviderModelLabel(i.current, i.driver)
		}
		label := common.Fit(text+" ", w)
		fill := strings.Repeat("─", max(w-ansi.StringWidth(label), 0))
		return i.common.Styles.Base.Accent.Render(label + fill)
	})
}
