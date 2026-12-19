//go:build !windows

package editor

// defaultEditorCommand is the fallback used when neither VISUAL nor EDITOR is
// set.
const defaultEditorCommand = "vi"
