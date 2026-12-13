package tui

import "charm.land/lipgloss/v2"

const (
	hexText   = "#dee0e1"
	hexMuted  = "#9da5a9"
	hexDim    = "#7e888e"
	hexAccent = "#a798d7"
	hexBlue   = "#69add0"
	hexGreen  = "#68b78d"
	hexRed    = "#ea7f81"
	hexYellow = "#cd9a22"
	hexBlueBg = "#213b49"
	hexViolet = "#a798d7"
	hexOrange = "#de8d5a"
	hexTeal   = "#5db3ba"

	hexBorder       = "#5fa8cc"
	hexBorderAccent = "#a08ed5"
	hexBorderMuted  = "#768186"
	hexThinkingText = "#96a0a4"

	hexUserMessageBg = "#213b49"
	hexSelectedBg    = "#213b49"
	hexToolPendingBg = "#34383a"
	hexToolSuccessBg = "#254131"
	hexToolErrorBg   = "#5b282a"

	hexThinkingOff     = "#6c767b"
	hexThinkingMinimal = "#68808d"
	hexThinkingLow     = "#5489a4"
	hexThinkingMedium  = "#6185cc"
	hexThinkingHigh    = "#9776e5"
	hexThinkingXhigh   = "#de54c1"
	hexThinkingMax     = "#fe5462"

	hexMDHeading         = hexYellow
	hexMDLink            = hexBlue
	hexMDLinkURL         = hexMuted
	hexMDCode            = hexViolet
	hexMDCodeBlock       = hexGreen
	hexMDCodeBlockBorder = hexMuted
	hexMDQuote           = hexMuted
	hexMDQuoteBorder     = hexMuted
	hexMDHr              = hexMuted
	hexMDListBullet      = hexViolet

	hexDiffAdded   = hexGreen
	hexDiffRemoved = hexRed
	hexDiffContext = hexMuted
)

type styles struct {
	accent     lipgloss.Style
	text       lipgloss.Style
	muted      lipgloss.Style
	dim        lipgloss.Style
	success    lipgloss.Style
	errorStyle lipgloss.Style
	warning    lipgloss.Style

	userMessage lipgloss.Style
	selected    lipgloss.Style
	toolPending lipgloss.Style
	toolSuccess lipgloss.Style
	toolError   lipgloss.Style
	toolTitle   lipgloss.Style
	toolOutput  lipgloss.Style

	border       lipgloss.Style
	borderAccent lipgloss.Style
	borderMuted  lipgloss.Style

	thinkingText lipgloss.Style
	thinking     []lipgloss.Style

	noticeInfo  lipgloss.Style
	noticeWarn  lipgloss.Style
	noticeError lipgloss.Style

	mdHeading         lipgloss.Style
	mdLink            lipgloss.Style
	mdLinkURL         lipgloss.Style
	mdCode            lipgloss.Style
	mdCodeBlock       lipgloss.Style
	mdCodeBlockBorder lipgloss.Style
	mdQuote           lipgloss.Style
	mdQuoteBorder     lipgloss.Style
	mdHr              lipgloss.Style
	mdListBullet      lipgloss.Style

	diffAdded   lipgloss.Style
	diffRemoved lipgloss.Style
	diffContext lipgloss.Style
}

func newStyles() styles {
	fg := func(hex string) lipgloss.Style {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(hex))
	}
	bg := func(hex string) lipgloss.Style {
		return lipgloss.NewStyle().Background(lipgloss.Color(hex))
	}
	return styles{
		accent:     fg(hexAccent),
		text:       fg(hexText),
		muted:      fg(hexMuted),
		dim:        fg(hexDim),
		success:    fg(hexGreen),
		errorStyle: fg(hexRed),
		warning:    fg(hexYellow),

		userMessage: bg(hexUserMessageBg).Padding(0, 1),
		selected:    bg(hexSelectedBg),
		toolPending: bg(hexToolPendingBg).Padding(0, 1),
		toolSuccess: bg(hexToolSuccessBg).Padding(0, 1),
		toolError:   bg(hexToolErrorBg).Padding(0, 1),
		toolTitle:   fg(hexText).Bold(true),
		toolOutput:  fg(hexMuted),

		border:       fg(hexBorder),
		borderAccent: fg(hexBorderAccent),
		borderMuted:  fg(hexBorderMuted),

		thinkingText: fg(hexThinkingText).Italic(true),
		thinking: []lipgloss.Style{
			fg(hexThinkingOff),
			fg(hexThinkingMinimal),
			fg(hexThinkingLow),
			fg(hexThinkingMedium),
			fg(hexThinkingHigh),
			fg(hexThinkingXhigh),
			fg(hexThinkingMax),
		},

		noticeInfo:  fg(hexDim),
		noticeWarn:  fg(hexYellow),
		noticeError: fg(hexRed),

		mdHeading:         fg(hexMDHeading).Bold(true),
		mdLink:            fg(hexMDLink),
		mdLinkURL:         fg(hexMDLinkURL),
		mdCode:            fg(hexMDCode),
		mdCodeBlock:       fg(hexMDCodeBlock),
		mdCodeBlockBorder: fg(hexMDCodeBlockBorder),
		mdQuote:           fg(hexMDQuote),
		mdQuoteBorder:     fg(hexMDQuoteBorder),
		mdHr:              fg(hexMDHr),
		mdListBullet:      fg(hexMDListBullet),

		diffAdded:   fg(hexDiffAdded),
		diffRemoved: fg(hexDiffRemoved),
		diffContext: fg(hexDiffContext),
	}
}

func (s styles) thinkingFor(level string) lipgloss.Style {
	switch level {
	case "minimal":
		return s.thinking[1]
	case "low":
		return s.thinking[2]
	case "medium":
		return s.thinking[3]
	case "high":
		return s.thinking[4]
	case "xhigh":
		return s.thinking[5]
	case "max":
		return s.thinking[6]
	default:
		return s.thinking[0]
	}
}
