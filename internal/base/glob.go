package base

import "path"

// MatchGlob matches the folders and the name of a path to those of a pattern,
// where ** is any number of them, none too. A malformed pattern matches
// nothing.
func MatchGlob(pattern, parts []string) bool {
	for i, want := range pattern {
		if want == "**" {
			for skip := i; skip <= len(parts); skip++ {
				if MatchGlob(pattern[i+1:], parts[skip:]) {
					return true
				}
			}
			return false
		}
		if i >= len(parts) {
			return false
		}
		if ok, err := path.Match(want, parts[i]); err != nil || !ok {
			return false
		}
	}
	return len(pattern) == len(parts)
}
