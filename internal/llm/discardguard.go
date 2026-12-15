package llm

import "slices"

// discardRefusal is what bash returns for a git command that would throw
// away uncommitted changes. Workers share the tree with the user, so a change
// they did not make is likely the user's own work.
const discardRefusal = "[discard-guard] `%s` discards uncommitted changes, which may be the user's own work: refused. Undo your own edits with edit_file, and leave changes you did not make alone."

// discardingGit reports the first git command in command, including inside
// bash -c and similar wrappers, that discards uncommitted work. It runs
// whatever the shell guard mode, since nothing a worker needs requires it.
func discardingGit(command string) (string, bool) {
	return discardingSegment(splitShellSegments(command), 0)
}

func discardingSegment(segments []shellSegment, depth int) (string, bool) {
	for _, segment := range segments {
		if discardsWork(shellFields(segment.text)) {
			return clipShellSegment(segment.text), true
		}
		if depth >= maxShellGuardDepth {
			continue
		}
		if text, ok := discardingSegment(shellGuardInner(segment), depth+1); ok {
			return text, true
		}
	}
	return "", false
}

func discardsWork(fields []string) bool {
	index := 0
	for index < len(fields) && isShellAssignment(fields[index]) {
		index++
	}
	if index >= len(fields) || shellBaseName(fields[index]) != "git" {
		return false
	}
	args := gitSubcommand(fields[index+1:])
	if len(args) == 0 {
		return false
	}
	sub, rest := args[0], args[1:]
	has := func(flags ...string) bool {
		return slices.ContainsFunc(rest, func(arg string) bool { return slices.Contains(flags, arg) })
	}
	switch sub {
	case "restore":
		// --staged alone only unstages; any worktree restore drops edits.
		return !has("--staged", "-S") || has("--worktree", "-W")
	case "checkout":
		return has("--", ".", "-f", "--force", "-p", "--patch")
	case "switch":
		return has("--discard-changes", "-f", "--force")
	case "reset":
		return has("--hard", "--merge", "--keep")
	case "stash":
		return len(rest) == 0 || !slices.Contains([]string{"list", "show"}, rest[0])
	case "clean":
		return !has("-n", "--dry-run")
	}
	return false
}

// gitSubcommand skips git's global options, including those that take a
// value (-C dir, -c key=value), and returns the subcommand and its arguments.
func gitSubcommand(args []string) []string {
	for index := 0; index < len(args); index++ {
		switch arg := args[index]; {
		case arg == "-C" || arg == "-c" || arg == "--git-dir" || arg == "--work-tree" || arg == "--namespace":
			index++
		case len(arg) > 0 && arg[0] == '-':
		default:
			return args[index:]
		}
	}
	return nil
}
