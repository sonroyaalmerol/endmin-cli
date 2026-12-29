package tooldef

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const (
	unreadHead  = "\n\nAlso there, of a kind this tool does not read: "
	unreadLimit = 40
)

// UnreadNote names files a listing found but its reader may not open. Without
// it a model takes them for missing.
func UnreadNote(names []string) string {
	names = slices.Compact(slices.Sorted(slices.Values(names)))
	if len(names) == 0 {
		return ""
	}
	shown := make([]string, 0, min(len(names), unreadLimit)+1)
	for _, name := range names[:min(len(names), unreadLimit)] {
		shown = append(shown, strconv.Quote(name))
	}
	if more := len(names) - len(shown); more > 0 {
		shown = append(shown, fmt.Sprintf("and %d more", more))
	}
	return unreadHead + strings.Join(shown, ", ")
}
