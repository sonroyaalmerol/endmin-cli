//go:build windows

package tui

// defaultEditorCommand is the fallback used when neither VISUAL nor EDITOR is
// set. notepad ships with every supported Windows version.
const defaultEditorCommand = "notepad"
