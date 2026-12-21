package toolloop

import (
	"crypto/rand"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// sigpipe is how a stage ends when a later one, such as head, stops reading
// early: no failure of its own.
const sigpipe = 141

// pipeStatus has bash report the exit codes of the command's last pipeline,
// whose own exit code is only that of its last stage: in `lint | tail` a
// failing lint reads as success. The codes come on stderr after marker.
type pipeStatus struct {
	marker string
}

func newPipeStatus() pipeStatus {
	return pipeStatus{marker: "endmin-pipestatus-" + rand.Text() + ":"}
}

// wrap appends to script what reports the statuses and keeps its exit code. A
// script that exits early reports none.
func (p pipeStatus) wrap(script string) string {
	return script + "\n__endmin_ps=(\"${PIPESTATUS[@]}\"); printf '\\n%s%s\\n' '" + p.marker + "' \"${__endmin_ps[*]}\" >&2; exit \"${__endmin_ps[-1]}\""
}

// take removes the report from stderr and says which earlier stage failed,
// if one did.
func (p pipeStatus) take(stderr string) (string, string) {
	at := strings.LastIndex(stderr, p.marker)
	if at < 0 {
		return stderr, ""
	}
	line, after, _ := strings.Cut(stderr[at+len(p.marker):], "\n")
	rest := strings.TrimSuffix(stderr[:at], "\n") + after
	codes := strings.Fields(line)
	if len(codes) < 2 {
		return rest, ""
	}
	failed := slices.ContainsFunc(codes[:len(codes)-1], func(code string) bool {
		return code != "0" && code != strconv.Itoa(sigpipe)
	})
	if !failed {
		return rest, ""
	}
	return rest, fmt.Sprintf("pipeline exit codes: %s (an earlier stage failed; the exit code is the last stage's)", strings.Join(codes, " "))
}
