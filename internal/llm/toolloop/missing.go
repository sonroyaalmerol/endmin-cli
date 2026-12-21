package toolloop

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

// notFound is how bash, dash and busybox say a command's program is missing.
var notFound = regexp.MustCompile(`(?m)^(?:\S*/)?(?:bash|dash|ash|sh)(?:\.exe)?: (?:line )?(?:\d+: )?([\w.+-]+): (?:command )?not found\r?$`)

// missingPrograms has the host install what a command's shell did not find,
// and is what to tell the model. The command is not run again: the part of it
// before the missing program may have changed something.
func missingPrograms(ctx context.Context, result process.RunResult) string {
	var asked []string
	note := ""
	for _, text := range []string{result.Stderr, result.Stdout} {
		for _, found := range notFound.FindAllStringSubmatch(text, -1) {
			name := found[1]
			if slices.Contains(asked, name) {
				continue
			}
			asked = append(asked, name)
			if _, err := exec.LookPath(name); err == nil {
				continue
			}
			if err := base.EnsureProgram(ctx, name); err != nil {
				note += fmt.Sprintf("\n%s did not run (%v). Do not report what it would have checked as passed.", name, err)
			} else {
				note += fmt.Sprintf("\n%s was missing and is installed now. Run the command again.", name)
			}
		}
	}
	return note
}
