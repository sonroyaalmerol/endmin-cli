package tui

type HeaderItem struct {
	chatBase
	text string
}

func NewHeaderItem(c *Common, md *Markdown, text string) *HeaderItem {
	item := &HeaderItem{chatBase: newBase(c, md, ""), text: text}
	item.final = true
	return item
}

func (i *HeaderItem) GroupRole() GroupRole {
	return RoleNeutral
}

func (i *HeaderItem) Kind() string {
	return "header"
}

func (i *HeaderItem) Text() string {
	return i.text
}

func (i *HeaderItem) SetText(text string) {
	if i.text == text {
		return
	}
	i.text = text
	i.Bump()
}

func (i *HeaderItem) Render(width int) string {
	return i.render(width, func(w int) string {
		return FitBlock(i.text, w)
	})
}
