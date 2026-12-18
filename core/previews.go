package core

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// Previews shows users what their runs build.
type Previews interface {
	For(runID string, dirs []string) preview.ForRun
}

// WithPreviews lets every run show what it builds through p.
func WithPreviews(p Previews) Option {
	return func(o *options) { o.previews = p }
}

// Notify tells every frontend of the run something, as a notice beside the
// conversation.
func (r *Run) Notify(level, message string) {
	if r.host != nil {
		r.host.Notify(level, message)
	}
}

// WithGitHub lets every run work on GitHub as the user, through g.
func WithGitHub(g adapter.GitHub) Option {
	return func(o *options) { o.gitHub = g }
}
