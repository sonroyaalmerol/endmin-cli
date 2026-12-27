package shell

import (
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Change is a file or folder that a script changes, deletes or replaces.
type Change struct {
	// Path is absolute, with forward slashes.
	Path string
	// Elevated is set when the script changes it through sudo or the like.
	Elevated bool
	// Own is set when only the path's own entry changes, such as its mode,
	// and not what a folder holds.
	Own bool
}

// Changes lists the paths a script writes, deletes, moves or changes the mode
// of, so that they can be kept before it runs. Unknown are the parts that
// change files which are only known while the script runs.
func Changes(dialect Dialect, command string, where Where) (changes []Change, unknown []string, err error) {
	script, err := Parse(dialect, command)
	if err != nil {
		return nil, nil, err
	}
	at := newFolders(where, script)
	add := func(call Call, word Word, elevated, own bool) {
		name := strings.ReplaceAll(word.Text, `\`, "/")
		// What find reaches below a place is kept with the place.
		for strings.HasSuffix(name, "/{}") {
			own = false
			name = strings.TrimSuffix(name, "/{}")
		}
		if at.of(word) == nowhere {
			return
		}
		fulls := absolute(at, name)
		if word.Open || len(fulls) == 0 {
			if !slices.Contains(unknown, call.Text) {
				unknown = append(unknown, call.Text)
			}
			return
		}
		for _, full := range fulls {
			i := slices.IndexFunc(changes, func(c Change) bool { return c.Path == full })
			if i < 0 {
				changes = append(changes, Change{Path: full, Elevated: elevated, Own: own})
				continue
			}
			changes[i].Elevated = changes[i].Elevated || elevated
			changes[i].Own = changes[i].Own && own
		}
	}
	for _, call := range script.Calls {
		for _, r := range call.Redirects {
			if r.Write {
				add(call, r.Word, false, false)
			}
		}
		if call.Name == "" || call.Open || call.readsOnly() {
			continue
		}
		for _, found := range call.fileChanges(at) {
			add(call, found.path, call.Elevated, found.own)
		}
	}
	return changes, unknown, nil
}

// absolute are the paths from the top that a name may mean: one for each
// folder the script may be in; none when one of those is not known.
func absolute(at *folders, name string) []string {
	if drive().MatchString(name) || strings.HasPrefix(name, "/") {
		return []string{path.Clean(name)}
	}
	if at.where.Root == "" || at.lost {
		return nil
	}
	var out []string
	for _, from := range at.at {
		full, ok := at.resolve(from, name)
		if !ok {
			return nil
		}
		out = append(out, filepath.ToSlash(full))
	}
	return out
}
