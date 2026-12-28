package main

import (
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// fakePlainScreen is a screen plain can follow: tests send patches to it and
// read what plain sent back.
type fakePlainScreen struct {
	mu      sync.Mutex
	wake    chan struct{}
	patches []view.Patch
	events  chan view.Event
}

func newFakePlainScreen() *fakePlainScreen {
	return &fakePlainScreen{wake: make(chan struct{}, 1), events: make(chan view.Event, 4)}
}

func (s *fakePlainScreen) Wake() <-chan struct{} { return s.wake }

func (s *fakePlainScreen) Patches() []view.Patch {
	s.mu.Lock()
	defer s.mu.Unlock()
	patches := s.patches
	s.patches = nil
	return patches
}

func (s *fakePlainScreen) Do(event view.Event) { s.events <- event }

func (s *fakePlainScreen) CatchReturn(string, string) {}

func (s *fakePlainScreen) send(patch view.Patch) {
	s.mu.Lock()
	s.patches = append(s.patches, patch)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// captureWriter remembers what plain said and wakes a waiter on every write.
type captureWriter struct {
	mu    sync.Mutex
	text  strings.Builder
	wrote chan struct{}
}

func newCaptureWriter() *captureWriter {
	return &captureWriter{wrote: make(chan struct{}, 1)}
}

func (w *captureWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.text.Write(p)
	w.mu.Unlock()
	select {
	case w.wrote <- struct{}{}:
	default:
	}
	return len(p), nil
}

func (w *captureWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.text.String()
}

func waitForOutput(t *testing.T, w *captureWriter, want string) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		if strings.Contains(w.String(), want) {
			return
		}
		select {
		case <-w.wrote:
		case <-deadline:
			t.Fatalf("output never contained %q; got %q", want, w.String())
		}
	}
}

// A Link dialog draws a URL and asks for a line, then closes on its own while
// stdin is still open. runPlain must return instead of waiting on that read.
func TestRunPlainReturnsWhenALinkDialogClosesWithInputOpen(t *testing.T) {
	screen := newFakePlainScreen()
	in, input := io.Pipe()
	t.Cleanup(func() { input.Close() })
	out := newCaptureWriter()
	screen.send(view.Patch{Op: view.Put, Slot: view.Dialog, Nodes: []view.Node{{
		ID:    "link",
		Kind:  view.Field,
		Label: "Log in to Tailscale",
		URL:   "https://login.tailscale.com/a/xyz",
		Do:    "done",
	}}})
	done := make(chan error, 1)
	go func() { done <- runPlain(t.Context(), screen, in, out) }()
	waitForOutput(t, out, "go back")
	if !strings.Contains(out.String(), "https://login.tailscale.com/a/xyz") {
		t.Fatalf("output = %q, want the link URL", out.String())
	}
	screen.send(view.Patch{Op: view.Put, Slot: view.Dialog})
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runPlain = %v, want nil", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("runPlain hung on stdin after the dialog closed")
	}
}

// An answered prompt lets plain.read return to waiting before the dialog
// closes, so runPlain waits for the reader and forwards the answer.
func TestRunPlainWaitsForTheReaderAfterAnAnsweredPrompt(t *testing.T) {
	screen := newFakePlainScreen()
	in, input := io.Pipe()
	t.Cleanup(func() { input.Close() })
	out := newCaptureWriter()
	screen.send(view.Patch{Op: view.Put, Slot: view.Dialog, Nodes: []view.Node{{
		ID:      "pick",
		Kind:    view.List,
		Label:   "Pick one",
		Do:      "pick",
		Options: []view.Option{{ID: "one", Label: "One"}},
	}}})
	done := make(chan error, 1)
	go func() { done <- runPlain(t.Context(), screen, in, out) }()
	waitForOutput(t, out, "go back")
	if _, err := io.WriteString(input, "1\n"); err != nil {
		t.Fatalf("write answer: %v", err)
	}
	select {
	case got := <-screen.events:
		if got.Do != "pick" || got.Value != "one" {
			t.Fatalf("event = %+v, want pick one", got)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("screen never received the answer; output = %q", out.String())
	}
	screen.send(view.Patch{Op: view.Put, Slot: view.Dialog})
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runPlain = %v, want nil", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("runPlain hung after the answer was consumed")
	}
}
