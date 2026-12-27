package hindsight

import (
	"encoding/json"
	"hash/maphash"
	"os/exec"
	"slices"
	"strings"

	"github.com/valyala/fastjson"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/transaction"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
)

const warningRingSize = 16

type transientKind string

const (
	noTransient        transientKind = ""
	unchangedRead      transientKind = "this read returned the same content as before; use what you already have"
	emptySearch        transientKind = "this search found nothing again; change the pattern or the path"
	staleEdit          transientKind = "this edit missed the file again; read the file before you edit it"
	emptyTestFilter    transientKind = "this test filter matched no test again; check the test name and package"
	unavailableCommand transientKind = "this program is still unavailable; use another one or install it"
	wrongRunner        transientKind = "this runner was rejected again; list the targets with project_check kind list"
)

var (
	seed = maphash.MakeSeed()

	inputParsers fastjson.ParserPool

	outages = []string{"connection refused", "connection reset", "no such host", "i/o timeout", "timed out", "deadline exceeded", "name resolution", "service unavailable", "too many requests"}
)

type outcome struct {
	tool   string
	result string
	failed bool
}

type observation struct {
	tool     string
	input    uint64
	revision uint64
	answer   uint64
}

func (o outcome) transient() transientKind {
	switch {
	case o.failed && (strings.Contains(o.result, exec.ErrNotFound.Error()) || strings.Contains(o.result, base.NotOnPath)):
		return unavailableCommand
	case o.failed && editsFiles(o.tool) && o.missedFile():
		return staleEdit
	case o.failed && o.tool == toolloop.ProjectCheckToolName && projectcheck.IsWrongRunner(o.result):
		return wrongRunner
	case o.matchedNoTest():
		return emptyTestFilter
	case o.failed:
		return noTransient
	case o.tool == toolloop.ReadFileToolName || o.tool == toolloop.ListToolName:
		return unchangedRead
	case o.tool == toolloop.GrepSearchToolName && strings.HasPrefix(o.result, toolloop.NoGrepMatches),
		o.tool == toolloop.GlobFilesToolName && strings.HasPrefix(o.result, toolloop.NoGlobMatches):
		return emptySearch
	}
	return noTransient
}

func (o outcome) temporary() bool {
	switch o.transient() {
	case unavailableCommand, staleEdit, emptyTestFilter:
		return true
	}
	if !o.failed {
		return false
	}
	lowered := strings.ToLower(o.result)
	return slices.ContainsFunc(outages, func(outage string) bool { return strings.Contains(lowered, outage) })
}

func (o outcome) missedFile() bool {
	return strings.Contains(o.result, toolloop.OldStringAbsent) ||
		strings.Contains(o.result, edit.ChangedSinceSeen) ||
		strings.Contains(o.result, transaction.ErrChanged.Error())
}

func (o outcome) matchedNoTest() bool {
	switch o.tool {
	case toolloop.ProjectCheckToolName:
		return strings.Contains(o.result, toolloop.NoTestsRanReport) || strings.Contains(o.result, toolloop.NoTestMatchedReport)
	case toolloop.RunProgramToolName:
		return toolloop.NoTestRan(o.result)
	}
	return false
}

func editsFiles(tool string) bool {
	return tool == toolloop.EditFileToolName || tool == toolloop.EditToolName || tool == toolloop.WriteToolName
}

func (h *history) warn(o outcome, kind transientKind, revision string, args json.RawMessage) []string {
	if kind == noTransient && !slices.ContainsFunc(h.seen, func(seen observation) bool { return seen.tool == o.tool }) {
		return nil
	}
	call := observation{tool: o.tool, input: inputHash(args), revision: maphash.String(seed, revision), answer: maphash.String(seed, string(kind))}
	if kind == unchangedRead {
		call.answer = maphash.String(seed, o.result)
	}
	repeated := false
	if i := slices.IndexFunc(h.seen, func(seen observation) bool { return seen.tool == call.tool && seen.input == call.input }); i >= 0 {
		repeated = h.seen[i].revision == call.revision && h.seen[i].answer == call.answer
		h.seen = slices.Delete(h.seen, i, i+1)
	}
	if kind == noTransient {
		return nil
	}
	h.seen = append(h.seen, call)
	if len(h.seen) > warningRingSize {
		h.seen = slices.Delete(h.seen, 0, 1)
	}
	if !repeated {
		return nil
	}
	return []string{string(kind)}
}

type member struct {
	key   uint64
	value uint64
}

func inputHash(args json.RawMessage) uint64 {
	parser := inputParsers.Get()
	defer inputParsers.Put(parser)
	value, err := parser.ParseBytes(args)
	if err != nil {
		return maphash.Bytes(seed, args)
	}
	return valueHash(value)
}

func valueHash(value *fastjson.Value) uint64 {
	var hash uint64
	switch value.Type() {
	case fastjson.TypeObject:
		value.GetObject().Visit(func(key []byte, child *fastjson.Value) {
			hash += maphash.Comparable(seed, member{key: maphash.Bytes(seed, key), value: valueHash(child)})
		})
	case fastjson.TypeArray:
		for _, child := range value.GetArray() {
			hash = maphash.Comparable(seed, member{key: hash, value: valueHash(child)})
		}
	case fastjson.TypeString:
		hash = maphash.Bytes(seed, value.GetStringBytes())
	default:
		var scalar [32]byte
		hash = maphash.Bytes(seed, value.MarshalTo(scalar[:0]))
	}
	return maphash.Comparable(seed, member{key: uint64(value.Type()), value: hash})
}
