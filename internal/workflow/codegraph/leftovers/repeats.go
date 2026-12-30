package leftovers

import (
	"cmp"
	"hash/maphash"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

const (
	// repeatTokens and repeatLines are the shortest copy worth merging.
	repeatTokens = 70
	repeatLines  = 10
	// repeatSame is the least share of tokens that are the same to the
	// letter. Below it only the shape repeats, as in a run of error checks.
	repeatSame = 0.6
	// repeatPlaces bounds the places one run of tokens is compared with.
	repeatPlaces = 20
	hashBase     = 1099511628211
)

type mote struct {
	shape, exact uint64
	line         int32
	file         int32
}

func repeats(files []file) []Repeat {
	var all []mote
	for at, f := range files {
		if f.test || f.made {
			continue
		}
		var spans []codegraph.Decl
		for _, d := range f.decls {
			if d.Kind != codegraph.DeclType && !d.Test {
				spans = append(spans, d)
			}
		}
		if len(spans) == 0 {
			continue
		}
		slices.SortFunc(spans, func(a, b codegraph.Decl) int { return cmp.Compare(a.Line, b.Line) })
		last := 0
		spans = slices.DeleteFunc(spans, func(d codegraph.Decl) bool {
			nested := d.Line <= last
			last = max(last, d.EndLine)
			return nested
		})
		span := -1
		syntaxOf(f.rel).scan(f.src, func(t token) {
			for span+1 < len(spans) && spans[span+1].Line <= t.line {
				span++
				// A mote like no other ends a copy where a function ends.
				all = append(all, mote{shape: uint64(len(all)) + 16, file: -1})
			}
			if span < 0 || t.line > spans[span].EndLine {
				return
			}
			all = append(all, mote{shape: t.shape(), exact: maphash.Bytes(seed, t.src), line: int32(t.line), file: int32(at)})
		})
	}

	sums := make([]uint64, len(all)+1)
	power := uint64(1)
	for i, m := range all {
		sums[i+1] = sums[i]*hashBase + m.shape
		if i < repeatTokens {
			power *= hashBase
		}
	}
	seen := map[uint64][]int32{}
	covered := map[int]int{}
	var out []Repeat
	for j := 0; j+repeatTokens <= len(all); j++ {
		if all[j].file < 0 || j > 0 && all[j-1].file == all[j].file && all[j-1].line == all[j].line {
			continue
		}
		sum := sums[j+repeatTokens] - sums[j]*power
		for _, start := range seen[sum] {
			i := int(start)
			if j < covered[j-i] {
				continue
			}
			n, same := 0, 0
			for j+n < len(all) && i+n < j && all[i+n].shape == all[j+n].shape {
				if all[i+n].exact == all[j+n].exact {
					same++
				}
				n++
			}
			covered[j-i] = j + n
			a, b := place(files, all[i:i+n]), place(files, all[j:j+n])
			if n < repeatTokens || float64(same) < repeatSame*float64(n) || a.EndLine-a.Line+1 < repeatLines {
				continue
			}
			out = append(out, Repeat{Places: []Place{a, b}, Lines: a.EndLine - a.Line + 1})
		}
		if len(seen[sum]) < repeatPlaces {
			seen[sum] = append(seen[sum], int32(j))
		}
	}
	return merge(out)
}

func place(files []file, run []mote) Place {
	if len(run) == 0 {
		return Place{}
	}
	return Place{File: files[run[0].file].rel, Line: int(run[0].line), EndLine: int(run[len(run)-1].line)}
}

// merge joins the pairs of one piece of code into a single repeat, longest
// first.
func merge(pairs []Repeat) []Repeat {
	slices.SortStableFunc(pairs, func(a, b Repeat) int { return cmp.Compare(b.Lines, a.Lines) })
	var out []Repeat
	for _, pair := range pairs {
		a, b := pair.Places[0], pair.Places[1]
		joined := false
		for i := range out {
			hasA, hasB := out[i].covers(a), out[i].covers(b)
			switch {
			case hasA && hasB:
			case hasA:
				out[i].Places = append(out[i].Places, b)
			case hasB:
				out[i].Places = append(out[i].Places, a)
			default:
				continue
			}
			joined = true
			break
		}
		if !joined {
			out = append(out, pair)
		}
	}
	return out
}

// covers says whether most of p lies in a place of the repeat, as copies of
// one piece of code start and end a few lines apart.
func (r Repeat) covers(p Place) bool {
	return slices.ContainsFunc(r.Places, func(q Place) bool {
		shared := min(p.EndLine, q.EndLine) - max(p.Line, q.Line) + 1
		return q.File == p.File && 2*shared > p.EndLine-p.Line+1
	})
}
