package chat

import (
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
)

type BannerItem struct {
	base
	text    string
	primary string
	driver  string
}

func NewBannerItem(c *common.Common, md *common.Markdown, text, model, primary, driver string) *BannerItem {
	item := &BannerItem{base: newBase(c, md, model), text: text, primary: primary, driver: driver}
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

func (i *BannerItem) SetModelContext(primary, driver string) {
	if i.primary == primary && i.driver == driver {
		return
	}
	i.primary = primary
	i.driver = driver
	i.Bump()
}

func (i *BannerItem) Render(width int) string {
	return i.render(width, func(w int) string {
		text := i.text
		if i.model != "" && i.primary != "" && i.model != i.primary {
			text += " · " + common.ProviderModelLabel(i.model, i.driver)
		}
		label := ansi.Truncate(text+" ", w, "")
		fill := strings.Repeat("─", max(w-ansi.StringWidth(label), 0))
		return i.common.Styles.Base.Accent.Render(label + fill)
	})
}
