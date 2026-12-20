package style

import (
	"charm.land/glamour/v2/ansi"
	"charm.land/lipgloss/v2"
)

const (
	HexText   = "#e8e6df"
	HexMuted  = "#aaa79d"
	HexDim    = "#807d74"
	HexAccent = "#f4c430"
	HexBlue   = "#56c2d6"
	HexGreen  = "#86c98f"
	HexRed    = "#f0705f"
	HexYellow = "#ff9f2e"
	HexViolet = "#c3a8ec"

	// HexGlint is the brightest point of a shimmer over accent text.
	HexGlint = "#fff6d6"
	HexSheen = "#fbe08a"
	// HexShell is the body of the mark, between the frame and the text.
	HexShell = "#5a5850"

	HexBorder       = "#f4c430"
	HexBorderAccent = "#f4c430"
	HexBorderMuted  = "#55534c"
	HexThinkingText = "#a29f95"

	HexUserMessageBg = "#2c2a22"
	HexSelectedBg    = "#3b3520"
	HexToolPendingBg = "#2a2925"
	HexToolSuccessBg = "#1f3326"
	HexToolErrorBg   = "#4a2420"

	HexThinkingOff     = "#6c6a63"
	HexThinkingMinimal = "#7d7864"
	HexThinkingLow     = "#9c9160"
	HexThinkingMedium  = "#c4a84a"
	HexThinkingHigh    = "#f4c430"
	HexThinkingXhigh   = "#ff9f2e"
	HexThinkingMax     = "#ff5c4d"

	HexMDHeading         = HexYellow
	HexMDLink            = HexBlue
	HexMDLinkURL         = HexMuted
	HexMDCode            = HexBlue
	HexMDCodeBlock       = HexText
	HexMDCodeBlockBorder = HexMuted
	HexMDQuote           = HexMuted
	HexMDQuoteBorder     = HexMuted
	HexMDHr              = HexMuted
	HexMDListBullet      = HexViolet

	HexDiffAdded     = HexGreen
	HexDiffRemoved   = HexRed
	HexDiffContext   = HexMuted
	HexDiffAddedBg   = "#1f3a2a"
	HexDiffRemovedBg = "#45262a"

	HexCodeKeyword = HexViolet
	HexCodeType    = "#5fbfb0"
	HexCodeFunc    = HexBlue
	HexCodeString  = HexGreen
	HexCodeNumber  = HexYellow
	HexCodeComment = HexDim
)

const (
	Gutter       = 1
	ColumnGap    = 2
	Ellipsis     = "…"
	DefaultWidth = 80
	MinWidth     = 20

	CompactWidth   = 60
	ShortHeight    = 24
	DialogMaxWidth = 100
	DiffTabWidth   = 4
)

type BaseStyles struct {
	Accent  lipgloss.Style
	Text    lipgloss.Style
	Muted   lipgloss.Style
	Dim     lipgloss.Style
	Success lipgloss.Style
	Error   lipgloss.Style
	Warning lipgloss.Style
}

type BorderStyles struct {
	Border lipgloss.Style
	Accent lipgloss.Style
	Muted  lipgloss.Style
}

type ChatStyles struct {
	UserMessage  lipgloss.Style
	Selected     lipgloss.Style
	ThinkingText lipgloss.Style
	Thinking     []lipgloss.Style
	NoticeInfo   lipgloss.Style
	NoticeWarn   lipgloss.Style
	NoticeError  lipgloss.Style
}

type ToolStyles struct {
	Panel   lipgloss.Style
	Title   lipgloss.Style
	Args    lipgloss.Style
	Preview lipgloss.Style
}

type FooterStyles struct {
	Cwd     lipgloss.Style
	Stats   lipgloss.Style
	Status  lipgloss.Style
	Context lipgloss.Style
	Warning lipgloss.Style
	Error   lipgloss.Style
}

type EditorStyles struct {
	Text        lipgloss.Style
	Muted       lipgloss.Style
	Dim         lipgloss.Style
	Accent      lipgloss.Style
	Placeholder lipgloss.Style
	CursorText  lipgloss.Style
}

type DialogStyles struct {
	View     lipgloss.Style
	Title    lipgloss.Style
	Text     lipgloss.Style
	Muted    lipgloss.Style
	Dim      lipgloss.Style
	Accent   lipgloss.Style
	Selected lipgloss.Style
	Success  lipgloss.Style
}

type RuleStyles struct {
	Dim    lipgloss.Style
	Accent lipgloss.Style
	// Sheen and Glint are the light of a shimmer, Glint its brightest.
	Sheen lipgloss.Style
	Glint lipgloss.Style
}

type MarkdownStyles struct {
	Heading         lipgloss.Style
	Link            lipgloss.Style
	LinkURL         lipgloss.Style
	Code            lipgloss.Style
	CodeBlock       lipgloss.Style
	CodeBlockBorder lipgloss.Style
	Quote           lipgloss.Style
	QuoteBorder     lipgloss.Style
	Hr              lipgloss.Style
	ListBullet      lipgloss.Style
}

type DiffStyles struct {
	Added     lipgloss.Style
	Removed   lipgloss.Style
	Context   lipgloss.Style
	AddedBg   lipgloss.Style
	RemovedBg lipgloss.Style
	LineNo    lipgloss.Style
}

type Styles struct {
	Base     BaseStyles
	Border   BorderStyles
	Chat     ChatStyles
	Tool     ToolStyles
	Footer   FooterStyles
	Editor   EditorStyles
	Dialog   DialogStyles
	Rule     RuleStyles
	Markdown MarkdownStyles
	Diff     DiffStyles
}

func NewStyles() Styles {
	fg := func(hex string) lipgloss.Style {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(hex))
	}
	bg := func(hex string) lipgloss.Style {
		return lipgloss.NewStyle().Background(lipgloss.Color(hex))
	}
	accent := fg(HexAccent)
	text := fg(HexText)
	muted := fg(HexMuted)
	dim := fg(HexDim)
	success := fg(HexGreen)
	failure := fg(HexRed)
	warning := fg(HexYellow)
	selected := bg(HexSelectedBg)
	return Styles{
		Base: BaseStyles{
			Accent:  accent,
			Text:    text,
			Muted:   muted,
			Dim:     dim,
			Success: success,
			Error:   failure,
			Warning: warning,
		},
		Border: BorderStyles{
			Border: fg(HexBorder),
			Accent: fg(HexBorderAccent),
			Muted:  fg(HexBorderMuted),
		},
		Chat: ChatStyles{
			UserMessage:  bg(HexUserMessageBg),
			Selected:     selected,
			ThinkingText: fg(HexThinkingText).Italic(true),
			Thinking: []lipgloss.Style{
				fg(HexThinkingOff),
				fg(HexThinkingMinimal),
				fg(HexThinkingLow),
				fg(HexThinkingMedium),
				fg(HexThinkingHigh),
				fg(HexThinkingXhigh),
				fg(HexThinkingMax),
			},
			NoticeInfo:  fg(HexDim),
			NoticeWarn:  warning,
			NoticeError: failure,
		},
		Tool: ToolStyles{
			Panel:   bg(HexToolPendingBg),
			Title:   fg(HexText).Bold(true),
			Args:    fg(HexDim),
			Preview: fg(HexMuted),
		},
		Footer: FooterStyles{
			Cwd:     dim,
			Stats:   dim,
			Status:  dim,
			Context: text,
			Warning: warning,
			Error:   failure,
		},
		Editor: EditorStyles{
			Text:        text,
			Muted:       muted,
			Dim:         dim,
			Accent:      accent,
			Placeholder: dim,
			CursorText:  text,
		},
		Dialog: DialogStyles{
			View:     lipgloss.NewStyle().Padding(0, Gutter),
			Title:    accent,
			Text:     text,
			Muted:    muted,
			Dim:      dim,
			Accent:   accent,
			Selected: selected,
			Success:  success,
		},
		Rule: RuleStyles{
			Dim:    dim,
			Accent: accent,
			Sheen:  fg(HexSheen),
			Glint:  fg(HexGlint).Bold(true),
		},
		Markdown: MarkdownStyles{
			Heading:         fg(HexMDHeading).Bold(true),
			Link:            fg(HexMDLink),
			LinkURL:         fg(HexMDLinkURL),
			Code:            fg(HexMDCode),
			CodeBlock:       fg(HexMDCodeBlock),
			CodeBlockBorder: fg(HexMDCodeBlockBorder),
			Quote:           fg(HexMDQuote),
			QuoteBorder:     fg(HexMDQuoteBorder),
			Hr:              fg(HexMDHr),
			ListBullet:      fg(HexMDListBullet),
		},
		Diff: DiffStyles{
			Added:     fg(HexDiffAdded),
			Removed:   fg(HexDiffRemoved),
			Context:   fg(HexDiffContext),
			AddedBg:   bg(HexDiffAddedBg),
			RemovedBg: bg(HexDiffRemovedBg),
			LineNo:    fg(HexDim),
		},
	}
}

func (s Styles) ThinkingFor(level string) lipgloss.Style {
	switch level {
	case "minimal":
		return s.Chat.Thinking[1]
	case "low":
		return s.Chat.Thinking[2]
	case "medium":
		return s.Chat.Thinking[3]
	case "high":
		return s.Chat.Thinking[4]
	case "xhigh":
		return s.Chat.Thinking[5]
	case "max":
		return s.Chat.Thinking[6]
	default:
		return s.Chat.Thinking[0]
	}
}

func (s Styles) MarkdownConfig() ansi.StyleConfig {
	boolPtr := func(v bool) *bool { return &v }
	colorPtr := func(hex string) *string { return &hex }
	block := func(color string, bold bool) ansi.StyleBlock {
		return ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{Color: colorPtr(color), Bold: boolPtr(bold)}}
	}
	return ansi.StyleConfig{
		Document: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{Color: colorPtr(HexText)},
		},
		Heading: block(HexMDHeading, true),
		H1:      block(HexMDHeading, true),
		H2:      block(HexMDHeading, true),
		H3:      block(HexMDHeading, true),
		H4:      block(HexMDHeading, true),
		H5:      block(HexMDHeading, true),
		H6:      block(HexMDHeading, true),
		Text:    ansi.StylePrimitive{Color: colorPtr(HexText)},
		Strong:  ansi.StylePrimitive{Bold: boolPtr(true)},
		Emph:    ansi.StylePrimitive{Italic: boolPtr(true)},
		Strikethrough: ansi.StylePrimitive{
			CrossedOut: boolPtr(true),
		},
		HorizontalRule: ansi.StylePrimitive{Color: colorPtr(HexMDHr)},
		Item:           ansi.StylePrimitive{BlockPrefix: "• "},
		Enumeration:    ansi.StylePrimitive{BlockPrefix: ". "},
		Task: ansi.StyleTask{
			Ticked:   "[✓] ",
			Unticked: "[ ] ",
		},
		Link:     ansi.StylePrimitive{Color: colorPtr(HexMDLink), Underline: boolPtr(true)},
		LinkText: ansi.StylePrimitive{Color: colorPtr(HexMDLink)},
		Code: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: colorPtr(HexMDCode),
			},
		},
		CodeBlock: ansi.StyleCodeBlock{
			StyleBlock: ansi.StyleBlock{
				StylePrimitive: ansi.StylePrimitive{Color: colorPtr(HexMDCodeBlock)},
				Margin:         uintPtr(0),
			},
			Chroma: chromaStyle(),
		},
		BlockQuote: ansi.StyleBlock{
			Indent:      uintPtr(1),
			IndentToken: strPtr("│ "),
			StylePrimitive: ansi.StylePrimitive{
				Color: colorPtr(HexMDQuote),
			},
		},
		List: ansi.StyleList{
			LevelIndent: 2,
		},
	}
}

func chromaStyle() *ansi.Chroma {
	color := func(hex string) ansi.StylePrimitive { return ansi.StylePrimitive{Color: strPtr(hex)} }
	italic := true
	return &ansi.Chroma{
		Text:                color(HexText),
		Comment:             ansi.StylePrimitive{Color: strPtr(HexCodeComment), Italic: &italic},
		CommentPreproc:      color(HexCodeKeyword),
		Keyword:             color(HexCodeKeyword),
		KeywordReserved:     color(HexCodeKeyword),
		KeywordNamespace:    color(HexCodeKeyword),
		KeywordType:         color(HexCodeType),
		Operator:            color(HexMuted),
		Punctuation:         color(HexMuted),
		Name:                color(HexText),
		NameBuiltin:         color(HexCodeType),
		NameClass:           color(HexCodeType),
		NameConstant:        color(HexCodeNumber),
		NameFunction:        color(HexCodeFunc),
		NameTag:             color(HexCodeKeyword),
		NameAttribute:       color(HexCodeFunc),
		Literal:             color(HexCodeString),
		LiteralNumber:       color(HexCodeNumber),
		LiteralString:       color(HexCodeString),
		LiteralStringEscape: color(HexCodeNumber),
		GenericInserted:     color(HexDiffAdded),
		GenericDeleted:      color(HexDiffRemoved),
	}
}

func uintPtr(v uint) *uint {
	return &v
}

func strPtr(v string) *string {
	return &v
}
