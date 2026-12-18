// Package upgrades answers what something could be upgraded to: the newer
// tags of a container image, the newer versions of a Helm chart, and what
// changed in between, from the release notes of its source repository and the
// default values of the chart. It only reads what is public.
package upgrades

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// version is a tag read as a version, such as v1.2.3-alpine3.20.
type version struct {
	text string
	nums []int
	// variant is what follows the numbers, with its own numbers taken out,
	// as alpine3.20 and alpine3.21 are the same variant; extra are those.
	variant string
	extra   []int
	pre     bool
}

var (
	versionRe = regexp.MustCompile(`^v?(\d+(?:\.\d+){0,3})([-+_.]?[A-Za-z].*|[-+_].*)?$`)
	preRe     = regexp.MustCompile(`(?i)(?:^|[-+_.\d])(rc|alpha|beta|dev|preview|pre|nightly|canary|snapshot|edge|unstable|testing|ea|milestone|m)(?:[-_.\d]|$)`)
	// A commit or a build date tells builds apart, not variants.
	hashRe   = regexp.MustCompile(`(?i)(^|[-_.])g?[0-9a-f]{7,40}($|[-_.])`)
	numberRe = regexp.MustCompile(`\d+`)
)

func parse(tag string) (version, bool) {
	m := versionRe.FindStringSubmatch(tag)
	if m == nil {
		return version{}, false
	}
	v := version{text: tag, nums: numbers(m[1]), pre: preRe.MatchString(m[2]), extra: numbers(m[2])}
	v.variant = strings.ToLower(numberRe.ReplaceAllString(m[2], "#"))
	if hashRe.MatchString(m[2]) && strings.ContainsAny(m[2], "0123456789") {
		v.variant = "hash"
	}
	return v, true
}

func numbers(text string) []int {
	var out []int
	for _, digits := range numberRe.FindAllString(text, -1) {
		n, err := strconv.Atoi(digits)
		if err != nil {
			n = int(^uint(0) >> 1) // longer than any version counts
		}
		out = append(out, n)
	}
	return out
}

func compare(a, b version) int {
	if c := slices.Compare(a.nums, b.nums); c != 0 {
		return c
	}
	// 1.2.0-rc1 comes before 1.2.0.
	if a.pre != b.pre {
		if a.pre {
			return -1
		}
		return 1
	}
	return cmp.Or(slices.Compare(a.extra, b.extra), strings.Compare(a.text, b.text))
}

// Newer are the versions to choose from when upgrading, each empty when
// there is none.
type Newer struct {
	// Patch and Minor stay within the minor and the major version of the
	// current one; Latest is the newest of all.
	Patch, Minor, Latest string
	// Count is how many are newer, Between the ones up to Latest, oldest
	// first.
	Count   int
	Between []string
}

// newer finds what is newer than current among tags: of the same variant, so
// that alpine stays alpine, as precise, so that 1.2.3 does not become the
// moving tag 1, and not a pre-release unless current is one.
func newer(current version, tags []string) Newer {
	var found []version
	for _, tag := range tags {
		v, ok := parse(tag)
		if !ok || v.variant != current.variant && !(current.pre && v.variant == "") || len(v.nums) != len(current.nums) || v.pre && !current.pre {
			continue
		}
		// A date among versions is not an upgrade.
		if v.nums[0] >= 1000 && current.nums[0] < 1000 {
			continue
		}
		if compare(v, current) > 0 {
			found = append(found, v)
		}
	}
	slices.SortFunc(found, compare)
	found = slices.CompactFunc(found, func(a, b version) bool { return slices.Equal(a.nums, b.nums) && slices.Equal(a.extra, b.extra) })
	out := Newer{Count: len(found)}
	for _, v := range found {
		out.Between = append(out.Between, v.text)
		out.Latest = v.text
		if v.nums[0] == current.nums[0] {
			out.Minor = v.text
			if len(v.nums) > 1 && v.nums[1] == current.nums[1] {
				out.Patch = v.text
			}
		}
	}
	return out
}

// newest is the newest plain version among tags, for a current one that is
// none, such as latest.
func newest(tags []string) string {
	var best version
	for _, tag := range tags {
		v, ok := parse(tag)
		if !ok || v.pre || v.variant != "" || len(v.nums) < 2 || v.nums[0] >= 1000 {
			continue
		}
		if best.text == "" || compare(v, best) > 0 {
			best = v
		}
	}
	return best.text
}
