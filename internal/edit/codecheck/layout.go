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

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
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
// new directory whose name says nothing, repeats its parent's or nests one
// internal directory in another. The path of a file is the first thing
// anyone reads of it, and a nested one says what the file is for.
func layout(root string, added []string) []Finding {
	byDir := map[string][]string{}
	for _, name := range added {
		if checked(name, "") && !testFile().MatchString(name) {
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
			word := firstWord(name)
			groups[word] = append(groups[word], name)
		}
		for _, word := range slices.Sorted(maps.Keys(groups)) {
			members := groups[word]
			if word == "" || word == path.Base(dir) || subjects(members) < kin || !slices.ContainsFunc(fresh, func(name string) bool { return slices.Contains(members, path.Base(name)) }) {
				continue
			}
			at("%s start with %q; move them into %s/%s/ and drop redundant prefixes", strings.Join(members, ", "), word, dir, word)
		}
		if len(siblings) != len(fresh) {
			continue
		}
		base, parent := path.Base(dir), path.Base(path.Dir(dir))
		if vague[strings.ToLower(base)] {
			at("a directory named %s says nothing about what it holds; name it for its subject", base)
		}
		if len(parent) >= kin && base != parent && strings.HasPrefix(strings.ToLower(base), strings.ToLower(parent)) {
			at("%s repeats the name of %s, the directory it is in; name it only for what sets it apart", base, parent)
		}
		if strings.Count("/"+dir+"/", "/internal/") > 1 {
			at("%s puts an internal directory inside another; one is enough", dir)
		}
	}
	return found
}

// platformVariant ends the name of a file that holds one platform's part of a
// subject, as Go and other build systems name them.
var platformVariant = base.LazyRegexp(`_(unix|windows|linux|darwin|freebsd|openbsd|netbsd|dragonfly|solaris|illumos|aix|plan9|android|ios|js|wasip1|wasm|other|posix|nonunix|amd64|arm64|386|arm|riscv64)$`)

// subjects counts the files that are more than another platform's part of the
// same file.
func subjects(names []string) int {
	stems := map[string]bool{}
	for _, name := range names {
		stem := strings.TrimSuffix(name, path.Ext(name))
		for {
			trimmed := platformVariant().ReplaceAllString(stem, "")
			if trimmed == stem {
				break
			}
			stem = trimmed
		}
		stems[stem] = true
	}
	return len(stems)
}

// codeFiles are the names of the files of code in dir, tests and the doc.go
// that only describes a Go package left out.
func codeFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && entry.Name() != "doc.go" && checked(entry.Name(), "") && !testFile().MatchString(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names
}

func firstWord(name string) string {
	stem := strings.TrimSuffix(name, path.Ext(name))
	end := strings.IndexAny(stem, "_-.")
	if end < 0 {
		end = strings.IndexFunc(stem[min(1, len(stem)):], unicode.IsUpper)
		if end >= 0 {
			end++
		}
	}
	if end < 0 {
		return strings.ToLower(stem)
	}
	if end == 0 {
		return ""
	}
	return strings.ToLower(stem[:end])
}
