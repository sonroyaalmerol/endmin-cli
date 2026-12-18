package frontend

import (
	"encoding/json"
	"errors"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/browser"
	"strconv"
	"strings"
	"sync"
)

// Look watches a model's tool calls and knows whether it has looked at the
// UI since it last changed it.
type Look struct {
	mu      sync.Mutex
	changed []string
	asked   bool
}

// ErrNotSeen sends back work on the UI that nobody looked at.
var ErrNotSeen = errors.New("you changed how the UI looks and have not looked at it since")

// Changed notes that a file was changed; only those of the UI count.
func (l *Look) Changed(path string) {
	if !IsUI(path) {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.changed = append(l.changed, path)
}

// Seen notes a screenshot.
func (l *Look) Seen() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.changed, l.asked = nil, false
}

// Edited is Changed for the arguments of an edit tool.
func (l *Look) Edited(arguments string) {
	var args struct {
		Path     string `json:"path"`
		FilePath string `json:"file_path"`
	}
	if json.Unmarshal([]byte(arguments), &args) == nil {
		l.Changed(args.Path + args.FilePath)
	}
}

// Browsed is Seen for the arguments of a browser tool call that took a
// screenshot.
func (l *Look) Browsed(arguments string) {
	var args struct {
		Action string `json:"action"`
	}
	if json.Unmarshal([]byte(arguments), &args) == nil && args.Action == "screenshot" {
		l.Seen()
	}
}

// Check refuses work whose UI was not looked at, once: the second time the
// model is believed, as there are reasons it cannot look.
func (l *Look) Check() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.changed) == 0 || l.asked {
		return nil
	}
	l.asked = true
	files := l.changed[:min(len(l.changed), 5)]
	return errors.Join(ErrNotSeen, errors.New("changed: "+strings.Join(files, ", ")+
		". Start the app, open the changed pages with the browser tool, and take screenshots at widths "+strconv.Itoa(browser.DesktopWidth)+" and "+strconv.Itoa(browser.PhoneWidth)+". Judge them as a designer would, fix what is wrong, look again, and then submit. "+
		"Only if it truly cannot be run or opened, submit again with the exact error you got"))
}
