// Package merge compares texts, and carries an edit that was made on an older
// version of a file over to the one there is now.
package merge

import "strings"

// Hunk is a run of lines or words that changed: From..FromEnd became To..ToEnd.
type Hunk struct{ From, FromEnd, To, ToEnd int }

// maxDiff bounds the work of a diff; past it, everything between the first and
// the last difference counts as changed.
const maxDiff = 2000

// Lines compares two files by lines.
func Lines(before, after string) []Hunk {
	a, b := strings.Split(before, "\n"), strings.Split(after, "\n")
	if before == "" {
		a = nil
	}
	return Diff(a, b)
}

// Diff compares two sequences, with the algorithm of Myers.
func Diff(a, b []string) []Hunk {
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	endA, endB := len(a), len(b)
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA, endB = endA-1, endB-1
	}
	x, y := a[start:endA], b[start:endB]
	if len(x) == 0 && len(y) == 0 {
		return nil
	}
	keep := common(x, y)
	if keep == nil {
		return []Hunk{{start, endA, start, endB}}
	}
	var hunks []Hunk
	i, j := 0, 0
	for _, match := range append(keep, [2]int{len(x), len(y)}) {
		if match[0] > i || match[1] > j {
			hunks = append(hunks, Hunk{start + i, start + match[0], start + j, start + match[1]})
		}
		i, j = match[0]+1, match[1]+1
	}
	return hunks
}

// common are the pairs of lines that a and b share in order; nil when they
// differ too much to say.
func common(a, b []string) [][2]int {
	limit := min(len(a)+len(b), maxDiff)
	ends := make([]int, 2*limit+2)
	var trace [][]int
	for d := 0; d <= limit; d++ {
		trace = append(trace, append([]int(nil), ends[limit-d:limit+d+2]...))
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || k != d && ends[limit+k-1] < ends[limit+k+1] {
				x = ends[limit+k+1]
			} else {
				x = ends[limit+k-1] + 1
			}
			y := x - k
			for x < len(a) && y < len(b) && a[x] == b[y] {
				x, y = x+1, y+1
			}
			ends[limit+k] = x
			if x >= len(a) && y >= len(b) {
				return backtrack(trace, len(a), len(b))
			}
		}
	}
	return nil
}

func backtrack(trace [][]int, x, y int) [][2]int {
	pairs := [][2]int{}
	for d := len(trace) - 1; d > 0; d-- {
		ends := trace[d]
		at := func(k int) int { return ends[k+d] }
		k := x - y
		previous := k - 1
		if k == -d || k != d && at(k-1) < at(k+1) {
			previous = k + 1
		}
		toX := at(previous)
		toY := toX - previous
		for x > toX && y > toY {
			x, y = x-1, y-1
			pairs = append(pairs, [2]int{x, y})
		}
		x, y = toX, toY
	}
	for x > 0 && y > 0 {
		x, y = x-1, y-1
		pairs = append(pairs, [2]int{x, y})
	}
	for i, j := 0, len(pairs)-1; i < j; i, j = i+1, j-1 {
		pairs[i], pairs[j] = pairs[j], pairs[i]
	}
	return pairs
}
