//go:build !windows

package tui

// defaultEditorCommand is the fallback used when neither VISUAL nor EDITOR is
// set.
const defaultEditorCommand = "vi"
