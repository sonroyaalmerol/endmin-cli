package toolloop

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// sigpipe is how a stage ends when a later one, such as head, stops reading
// early: no failure of its own.
const sigpipe = 141

// pipeStatus has bash record the exit codes of the command's last pipeline,
// whose own exit code is only that of its last stage: in `lint | tail` a
// failing lint reads as success.
type pipeStatus struct {
	path string
}

func newPipeStatus() (pipeStatus, error) {
	f, err := os.CreateTemp("", "endmin-pipestatus-*")
	if err != nil {
		return pipeStatus{}, err
	}
	return pipeStatus{path: f.Name()}, f.Close()
}

// wrap appends to script what saves the statuses and keeps its exit code. A
// script that exits early leaves no record.
func (p pipeStatus) wrap(script string) string {
	return script + "\n__endmin_ps=(\"${PIPESTATUS[@]}\"); printf '%s' \"${__endmin_ps[*]}\" > '" + strings.ReplaceAll(p.path, "'", `'\''`) + "'; exit \"${__endmin_ps[-1]}\""
}

// note says which earlier stage failed, if one did.
func (p pipeStatus) note() string {
	data, err := os.ReadFile(p.path)
	if err != nil {
		return ""
	}
	codes := strings.Fields(string(data))
	if len(codes) < 2 {
		return ""
	}
	failed := slices.ContainsFunc(codes[:len(codes)-1], func(code string) bool {
		return code != "0" && code != strconv.Itoa(sigpipe)
	})
	if !failed {
		return ""
	}
	return fmt.Sprintf("pipeline exit codes: %s (an earlier stage failed; the exit code is the last stage's)", strings.Join(codes, " "))
}

func (p pipeStatus) remove() {
	_ = os.Remove(filepath.Clean(p.path))
}
