package desktop

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/programs"
)

func machineWithoutPrograms(os string, desktop bool, asked *[]string) programs.Machine {
	return programs.Machine{OS: os, Desktop: desktop, Has: func(name string) bool {
		*asked = append(*asked, name)
		return false
	}}
}

func TestCopyOnAWindowsDesktopStopsAtTheClipboardThatTookTheText(t *testing.T) {
	var asked []string
	var written string
	err := copyText(context.Background(), machineWithoutPrograms("windows", true, &asked), "héllo", func(text string) error {
		written = text
		return nil
	})
	if err != nil || written != "héllo" || len(asked) != 0 {
		t.Errorf("got error %v, written %q, programs asked for %q, want the text written and no program tried", err, written, asked)
	}
}

func TestCopyOnAWindowsDesktopFallsBackToClipExe(t *testing.T) {
	var asked []string
	refused := errors.New("clipboard is locked")
	err := copyText(context.Background(), machineWithoutPrograms("windows", true, &asked), "hello", func(string) error { return refused })
	if !errors.Is(err, refused) {
		t.Errorf("got error %v, want one that wraps the clipboard's own error", err)
	}
	if !slices.Equal(asked, []string{"clip.exe"}) {
		t.Errorf("programs asked for %q, want clip.exe after the clipboard refused", asked)
	}
}

func TestCopyOnAWindowsDesktopWritesNothingOnceCancelled(t *testing.T) {
	var asked []string
	var writes int
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := copyText(ctx, machineWithoutPrograms("windows", true, &asked), "hello", func(string) error {
		writes++
		return nil
	})
	if !errors.Is(err, context.Canceled) || writes != 0 || len(asked) != 0 {
		t.Errorf("got error %v, %d writes, programs asked for %q, want only the cancellation", err, writes, asked)
	}
}

func TestCopyOnHeadlessWindowsHasNoClipboard(t *testing.T) {
	var asked []string
	var writes int
	err := copyText(context.Background(), machineWithoutPrograms("windows", false, &asked), "hello", func(string) error {
		writes++
		return nil
	})
	if !errors.Is(err, ErrNoClipboard) || writes != 0 || len(asked) != 0 {
		t.Errorf("got error %v, %d writes, programs asked for %q, want ErrNoClipboard because nobody sits there", err, writes, asked)
	}
}
