package conversation

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/scratch"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

// What the user attaches to a message is not put into it: the agent is told
// where it is and reads what it needs. A file of the user's stays where it
// is. Content that has no file, such as a long paste, is kept in one for as
// long as the conversation may come back to it, and deleted when the session
// closes; what a crash leaves behind goes when the next session starts.

// Attached goes with a message.
type Attached struct {
	Images []llm.Image
	Files  []Attachment
}

// Empty says whether the message carries nothing besides its text.
func (a Attached) Empty() bool { return len(a.Images) == 0 && len(a.Files) == 0 }

// Attachment is a file that goes with a message by reference.
type Attachment struct {
	// Label is what stands for it in the message, such as "[File #1: a.pdf]".
	Label string `json:"label,omitempty"`
	// Path is a file or folder of the user's; it is never changed or deleted.
	Path string `json:"path,omitempty"`
	// Name and Content are a file that has no path here.
	Name    string `json:"name,omitempty"`
	Content string `json:"content,omitempty"`
}

// Files are what a session's messages refer to.
type Files struct {
	mu sync.Mutex
	// dir holds the contents that came without a file.
	dir   *scratch.Dir
	count int
	// paths may be read wherever they are, resolved.
	paths []string
	// typed maps a message as the agent gets it to what the user typed.
	typed map[string]string
}

// PastedRoot is where sessions keep contents that came without a file: in
// the user's own cache folder, readable by nobody else.
func PastedRoot() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "endmin-cli", "pasted")
}

// SweepPasted deletes what sessions that did not close left behind.
func SweepPasted(log *slog.Logger) {
	if err := scratch.Sweep(PastedRoot()); err != nil {
		log.Warn("workflow: delete leftover pasted files", "error", err)
	}
}

// Refer is text as the agent gets it, with where each file is.
func (a *Files) Refer(text string, files []Attachment) (string, error) {
	if len(files) == 0 {
		return text, nil
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	lines := make([]string, 0, len(files))
	for _, file := range files {
		line, err := a.place(file)
		if err != nil {
			return "", err
		}
		lines = append(lines, line)
	}
	full := strings.TrimSpace(text + "\n\n<attached>\n" + strings.Join(lines, "\n") + "\nOnly these references are in this message, not the contents. Read what you need, in parts when it is long; " +
		"a worker you hand work to may not be able to open them, so give it the parts it needs.\n</attached>")
	if a.typed == nil {
		a.typed = map[string]string{}
	}
	a.typed[full] = text
	return full, nil
}

// place makes file readable for the agent and says where it is.
func (a *Files) place(file Attachment) (string, error) {
	path, kept := file.Path, ""
	if path == "" {
		if a.dir == nil {
			dir, err := scratch.New(PastedRoot())
			if err != nil {
				return "", fmt.Errorf("keep the attached text: %w", err)
			}
			a.dir = dir
		}
		a.count++
		path = filepath.Join(a.dir.Path(), fmt.Sprintf("%d-%s", a.count, fileName(file.Name)))
		if err := os.WriteFile(path, []byte(file.Content), 0o600); err != nil {
			return "", fmt.Errorf("keep the attached text: %w", err)
		}
		kept = ", a temporary copy that is deleted when this conversation is closed"
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("attach %s: %w", path, err)
	}
	what := "file"
	size := sizeText(info.Size())
	if info.IsDir() {
		what, size = "folder", "a folder"
	} else if kept != "" {
		size = fmt.Sprintf("%d lines, %s", strings.Count(strings.TrimRight(file.Content, "\n"), "\n")+1, size)
	}
	label := file.Label
	if label == "" {
		label = "The attached " + what
	}
	a.paths = append(a.paths, basepkg.ResolveLenient(path))
	return fmt.Sprintf("%s is at %s (%s)%s.", label, path, size, kept), nil
}

func fileName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '-'
		}
		return r
	}, filepath.Base(strings.TrimSpace(name)))
	if name = strings.Trim(name, ". "); name == "" {
		return "pasted.txt"
	}
	return name
}

func sizeText(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

// Readable says whether the user attached path, or a folder it is in.
func (a *Files) Readable(resolved string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, path := range a.paths {
		if basepkg.Within(path, resolved) {
			return true
		}
	}
	return false
}

// AsTyped is a message of the user's as they typed it.
func (a *Files) AsTyped(text string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if typed, ok := a.typed[text]; ok {
		return typed
	}
	return text
}

func (a *Files) Queue(q Queue) Queue {
	for _, list := range [][]string{q.Steering, q.FollowUp} {
		for i, text := range list {
			list[i] = a.AsTyped(text)
		}
	}
	return q
}

// Close deletes the contents that were kept.
func (a *Files) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dir == nil {
		return nil
	}
	dir := a.dir
	a.dir, a.paths = nil, nil
	return dir.Close()
}
