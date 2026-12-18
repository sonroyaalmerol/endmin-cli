package browser

import "github.com/sonroyaalmerol/endmin-cli/internal/base/prompt"

// The widths a page is looked at in, as a desktop and as a phone.
const (
	DesktopWidth = 1280
	PhoneWidth   = 390
)

// The tool and the widths, for prompts to name them.
func init() {
	prompt.Tools(Name)
	prompt.Value("DesktopWidth", DesktopWidth)
	prompt.Value("PhoneWidth", PhoneWidth)
}
