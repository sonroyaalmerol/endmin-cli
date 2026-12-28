package results

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

var (
	stamp    = regexp.MustCompile(`\b\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(?:[.,]\d+)?(?:Z|[-+]\d\d:\d\d)?`)
	variable = regexp.MustCompile(`\b(?:[0-9a-fA-F]{8}-[0-9a-fA-F-]{27}|[0-9a-fA-F]{12,}|\d{4,})\b`)
)

type group struct {
	key, sample         string
	count, before       int
	first, last         int
	firstTime, lastTime string
}

func (p selection) logs(ctx context.Context, items []record) (string, error) {
	if p.Tail || p.Start != nil || p.Field != "" || p.Context != 0 || p.Limit < 1 || p.Limit > maxLines {
		return "", errors.New("log summaries accept query, limit and compare")
	}
	groups := map[string]*group{}
	for _, id := range []string{p.ID, p.Compare} {
		if id == "" {
			continue
		}
		i := slices.IndexFunc(items, func(r record) bool { return r.id == id })
		if i < 0 {
			return "", errUnavailable
		}
		n := 0
		for line := range strings.SplitSeq(items[i].text, "\n") {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			n++
			if !strings.Contains(line, p.Query) || strings.TrimSpace(line) == "" {
				continue
			}
			key := base.OneLine(variable.ReplaceAllString(stamp.ReplaceAllString(line, ""), "#"))
			g := groups[key]
			if g == nil {
				if len(groups) >= 10000 {
					return "", errors.New("too many distinct messages, narrow query")
				}
				g = &group{key: key, sample: base.ClipBytes(line, excerpt)}
				groups[key] = g
			}
			if id != p.ID {
				g.before++
				continue
			}
			at := stamp.FindString(line)
			if g.count == 0 {
				g.first = n
				g.firstTime = at
			}
			g.last = n
			g.lastTime = at
			g.count++
		}
		if id == p.Compare {
			break
		}
	}
	sorted := slices.SortedFunc(maps.Values(groups), func(a, b *group) int {
		return cmp.Or(cmp.Compare(b.count, a.count), cmp.Compare(b.before, a.before), cmp.Compare(a.key, b.key))
	})
	if len(sorted) == 0 {
		return noMatches, nil
	}
	var out base.TextBuffer
	out.Addf("%d patterns in retained lines (timestamps and long IDs normalized)\n", len(sorted))
	for _, g := range sorted[:min(len(sorted), p.Limit)] {
		out.Addf("count=%d ", g.count)
		if p.Compare != "" {
			out.Addf("before=%d ", g.before)
		}
		if g.count > 0 {
			out.Addf("lines=%d..%d ", g.first, g.last)
		}
		if g.firstTime != "" || g.lastTime != "" {
			out.Addf("time=%s..%s ", g.firstTime, g.lastTime)
		}
		out.Add(g.sample, "\n")
	}
	return base.ClipBytes(out.String(), response), nil
}

func (p selection) timeline(ctx context.Context, items []record) (string, error) {
	if p.Logs || p.Compare != "" || p.Tail || p.Start != nil || p.Field != "" || p.Context != 0 || p.Limit < 1 || p.Limit > maxLines || len(p.Timeline) < 1 || len(p.Timeline) > 15 {
		return "", errors.New("timeline accepts 1 to 15 additional ids, from, until, query and limit")
	}
	from, err := time.Parse(time.RFC3339Nano, p.From)
	until, endErr := time.Parse(time.RFC3339Nano, p.Until)
	if err != nil || endErr != nil || !from.Before(until) {
		return "", errors.New("supply RFC3339 from and until with from earlier than until")
	}
	type event struct {
		at       time.Time
		id, text string
		line     int
	}
	var events []event
	var skipped, total int
	seen := map[string]bool{}
	for _, id := range append([]string{p.ID}, p.Timeline...) {
		i := slices.IndexFunc(items, func(r record) bool { return r.id == id })
		if i < 0 {
			return "", errUnavailable
		}
		if seen[id] {
			return "", errors.New("timeline ids must be distinct")
		}
		seen[id] = true
		n := 0
		for line := range strings.Lines(items[i].text) {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			n++
			if !strings.Contains(line, p.Query) {
				continue
			}
			raw := strings.Replace(stamp.FindString(line), " ", "T", 1)
			at, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				skipped++
				continue
			}
			if at.Before(from) || !at.Before(until) {
				continue
			}
			total++
			pos, _ := slices.BinarySearchFunc(events, at, func(e event, t time.Time) int { return e.at.Compare(t) })
			for pos < len(events) && events[pos].at.Equal(at) {
				pos++
			}
			if pos >= p.Limit {
				continue
			}
			events = slices.Insert(events, pos, event{at, id, base.OneLine(base.ClipBytes(line, excerpt)), n})
			events = events[:min(len(events), p.Limit)]
		}
	}
	var out base.TextBuffer
	out.Addf("%d events in retained lines [from, until), %d lines without a zoned timestamp skipped\n", total, skipped)
	for _, e := range events {
		out.Addf("%s %s:%d %s\n", e.at.UTC().Format(time.RFC3339Nano), e.id, e.line, e.text)
	}
	return base.ClipBytes(out.String(), response), nil
}
