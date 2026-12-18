package codecheck

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

const (
	// crowded is how many files of code a directory holds before a new one
	// belongs in a subdirectory.
	crowded = 10
	// kin is how many files that share their first word make a directory.
	kin = 3
)

// vague are directory names that say nothing about what their files are for.
var vague = map[string]bool{"utils": true, "util": true, "helpers": true, "helper": true, "misc": true, "common": true, "shared": true, "stuff": true, "other": true, "general": true, "generic": true}

// layout finds new files of code laid out flat: in a directory that is already
// crowded, beside files that share their first word and so a subject, or in a
// new directory whose name says nothing. The path of a file is the first thing
// anyone reads of it, and a nested one says what the file is for.
func layout(root string, added []string) []Finding {
	byDir := map[string][]string{}
	for _, name := range added {
		if checked(name, "") && !testFile.MatchString(name) {
			dir := path.Dir(filepath.ToSlash(name))
			byDir[dir] = append(byDir[dir], name)
		}
	}
	var found []Finding
	for _, dir := range slices.Sorted(maps.Keys(byDir)) {
		fresh := byDir[dir]
		siblings := codeFiles(filepath.Join(root, filepath.FromSlash(dir)))
		at := func(format string, args ...any) {
			found = append(found, Finding{Path: fresh[0], Line: 1, Rule: RuleLayout, Text: fmt.Sprintf(format, args...)})
		}
		if len(siblings) > crowded {
			at("%s holds %d files of code side by side; group them into subdirectories named for what each group is about, and put this one in its group", dir, len(siblings))
		}
		groups := map[string][]string{}
		for _, name := range siblings {
			groups[firstWord(name)] = append(groups[firstWord(name)], name)
		}
		for _, word := range slices.Sorted(maps.Keys(groups)) {
			members := groups[word]
			if word == "" || word == path.Base(dir) || len(members) < kin || !slices.ContainsFunc(fresh, func(name string) bool { return slices.Contains(members, path.Base(name)) }) {
				continue
			}
			at("%s start with %q; move them into %s/%s/ and drop the word from their names", strings.Join(members, ", "), word, dir, word)
		}
		if base := path.Base(dir); vague[strings.ToLower(base)] && len(siblings) == len(fresh) {
			at("a directory named %s says nothing about what it holds; name it for its subject", base)
		}
	}
	return found
}

// codeFiles are the names of the files of code in dir, tests left out.
func codeFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && checked(entry.Name(), "") && !testFile.MatchString(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names
}

// firstWord is the first word of a file's name, whatever case it is written
// in; empty for a name of one word, which has nothing to group by.
func firstWord(name string) string {
	stem := strings.TrimSuffix(name, path.Ext(name))
	end := strings.IndexAny(stem, "_-.")
	if end < 0 {
		end = strings.IndexFunc(stem[min(1, len(stem)):], unicode.IsUpper)
		if end >= 0 {
			end++
		}
	}
	if end <= 0 {
		return ""
	}
	return strings.ToLower(stem[:end])
}
