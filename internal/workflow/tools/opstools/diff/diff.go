// Package diff compares files or read-only command output on targets and shows a unified diff.
package diff

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/sergi/go-diff/diffmatchpatch"
	yaml "go.yaml.in/yaml/v3"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/target"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const Name = "ops_diff"

const (
	leftSide            = "left"
	rightSide           = "right"
	formatRaw           = "raw"
	formatJSON          = "json"
	formatYAML          = "yaml"
	defaultContextLines = 3
	maxContextLines     = 20
	minMaxLines         = 10
	noDifferences       = "no differences"
	noNewlineMarker     = `\ No newline at end of file`
)

const sideSchema = `{"type":"object","additionalProperties":false,"required":["target"],"properties":{` +
	target.Schema + `,` +
	`"path":{"type":"string","description":"File to read on the target; give path or command"},` +
	`"command":{"type":"string","description":"Read-only command on the target whose output is diffed; give path or command"},` +
	`"label":{"type":"string","description":"Name for this side in the diff headers"}}}`

type side struct {
	Target  string `json:"target"`
	Path    string `json:"path"`
	Command string `json:"command"`
	Label   string `json:"label"`
}

type sided struct {
	name string
	side side
}

type sideRead struct {
	text  string
	intro string
	err   error
}

type lineKind byte

const (
	kindContext lineKind = ' '
	kindDelete  lineKind = '-'
	kindInsert  lineKind = '+'
)

type lineChange struct {
	kind      lineKind
	text      string
	oldBefore int
	newBefore int
	noNewline bool
}

type hunkRange struct {
	start int
	end   int
}

var description = prompt.New("tools/opstools/diff/description", "Compare {{lit \"two\"}} files or read-only command outputs, on the same target or {{lit \"two\"}} targets, and show a local unified diff. "+
	"Each side needs a target and exactly one of path or command. Both sides are read in parallel, "+
	"and no remote diff tool is needed on the target. Set format to json or yaml to canonicalize both sides before comparing. "+
	"Returns \"no differences\" when the contents match.")

var diffSpec = adapter.Register(adapter.ToolSpec{
	Name:          Name,
	ExecutionMode: adapter.ExecutionParallel,
	Label:         "Diff files or output",
	Description:   description.Text(),
	Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["left","right"],"properties":{` +
		`"left":` + sideSchema + `,` +
		`"right":` + sideSchema + `,` +
		`"format":{"type":"string","enum":["raw","json","yaml"],"description":"Canonicalize both sides before diffing; default raw"},` +
		`"context_lines":{"type":"integer","minimum":0,"maximum":` + strconv.Itoa(maxContextLines) + `,"description":"Lines of context around each change, default ` + strconv.Itoa(defaultContextLines) + `"},` +
		`"max_lines":{"type":"integer","minimum":` + strconv.Itoa(minMaxLines) + `,"maximum":` + strconv.Itoa(toolkit.MaxLinesCeiling) + `,"description":"Diff lines kept, default ` + strconv.Itoa(toolkit.DefaultMaxLines) + `"}}}`),
})

func Tool(runner target.Runner) toolkit.Tool {
	return toolkit.Tool{
		Spec: diffSpec,
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Left         side   `json:"left"`
				Right        side   `json:"right"`
				Format       string `json:"format"`
				ContextLines *int   `json:"context_lines"`
				MaxLines     int    `json:"max_lines"`
			}
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			contextLines := defaultContextLines
			if args.ContextLines != nil {
				contextLines = *args.ContextLines
			}
			if contextLines < 0 || contextLines > maxContextLines {
				return toolkit.Fail("context_lines must be between 0 and %d", maxContextLines), nil
			}
			format := args.Format
			if format == "" {
				format = formatRaw
			}
			if format != formatRaw && format != formatJSON && format != formatYAML {
				return toolkit.Fail("format must be raw, json or yaml"), nil
			}
			sides := []sided{{leftSide, args.Left}, {rightSide, args.Right}}
			for _, item := range sides {
				if err := validateSide(item.name, item.side); err != nil {
					return toolkit.Fail("%v", err), nil
				}
			}
			results := readSides(ctx, runner, sides)
			intro := results[0].intro
			if results[1].intro != intro {
				intro += results[1].intro
			}
			var firstErr error
			for _, result := range results {
				if result.err == nil {
					continue
				}
				if ctx.Err() != nil {
					return adapter.ToolResult{}, ctx.Err()
				}
				if firstErr == nil {
					firstErr = result.err
				}
				if !errors.Is(result.err, context.Canceled) {
					return toolkit.Fail("%s%v", intro, result.err), nil
				}
			}
			if firstErr != nil {
				return toolkit.Fail("%s%v", intro, firstErr), nil
			}
			leftText, rightText := results[0].text, results[1].text
			if format != formatRaw {
				var err error
				leftText, err = canonicalize(leftSide, leftText, format)
				if err != nil {
					return toolkit.Fail("%s%v", intro, err), nil
				}
				rightText, err = canonicalize(rightSide, rightText, format)
				if err != nil {
					return toolkit.Fail("%s%v", intro, err), nil
				}
			}
			if leftText == rightText {
				return toolkit.Text(intro + noDifferences), nil
			}
			body := unified(leftText, rightText, labelOf(args.Left), labelOf(args.Right), contextLines)
			return toolkit.Text(intro + toolkit.Compact(body, args.MaxLines)), nil
		},
	}
}

func validateSide(name string, s side) error {
	if strings.TrimSpace(s.Target) == "" {
		return fmt.Errorf("%s needs a target", name)
	}
	hasPath := strings.TrimSpace(s.Path) != ""
	hasCommand := strings.TrimSpace(s.Command) != ""
	if hasPath == hasCommand {
		return fmt.Errorf("%s needs exactly one of path or command", name)
	}
	return nil
}

func readSides(ctx context.Context, runner target.Runner, sides []sided) [2]sideRead {
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var results [2]sideRead
	for i, item := range sides {
		wg.Add(1)
		go func(i int, item sided) {
			defer wg.Done()
			text, intro, err := runner.ReadSource(readCtx, item.side.Target, item.side.Path, item.side.Command)
			if err != nil {
				cancel()
				err = fmt.Errorf("%s: %w", item.name, err)
			}
			results[i] = sideRead{text: text, intro: intro, err: err}
		}(i, item)
	}
	wg.Wait()
	return results
}

func canonicalize(name, text, format string) (string, error) {
	var (
		canonical string
		err       error
	)
	if format == formatJSON {
		canonical, err = canonicalJSON(text)
	} else {
		canonical, err = canonicalYAML(text)
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return canonical, nil
}

func canonicalJSON(text string) (string, error) {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var documents []string
	for {
		var value any
		err := decoder.Decode(&value)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("invalid JSON: %w", err)
		}
		encoded, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			return "", fmt.Errorf("invalid JSON: %w", err)
		}
		documents = append(documents, string(encoded))
	}
	if len(documents) == 0 {
		return "", nil
	}
	return strings.Join(documents, "\n") + "\n", nil
}

func canonicalYAML(text string) (string, error) {
	decoder := yaml.NewDecoder(strings.NewReader(text))
	var documents []string
	for {
		var document yaml.Node
		err := decoder.Decode(&document)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("invalid YAML: %w", err)
		}
		if len(document.Content) == 0 {
			continue
		}
		canonicalizeNode(&document)
		encoded, err := yaml.Marshal(&document)
		if err != nil {
			return "", fmt.Errorf("invalid YAML: %w", err)
		}
		documents = append(documents, strings.TrimSuffix(string(encoded), "\n"))
	}
	if len(documents) == 0 {
		return "", nil
	}
	return strings.Join(documents, "\n---\n") + "\n", nil
}

func canonicalizeNode(node *yaml.Node) {
	node.HeadComment = ""
	node.LineComment = ""
	node.FootComment = ""
	node.Style = 0
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i < len(node.Content); i += 2 {
			canonicalizeNode(node.Content[i])
			canonicalizeNode(node.Content[i+1])
		}
		sortNodePairs(node.Content)
	case yaml.SequenceNode, yaml.DocumentNode:
		for _, child := range node.Content {
			canonicalizeNode(child)
		}
	}
}

func sortNodePairs(content []*yaml.Node) {
	type pair struct {
		key   *yaml.Node
		value *yaml.Node
	}
	pairs := make([]pair, 0, len(content)/2)
	for i := 0; i < len(content); i += 2 {
		pairs = append(pairs, pair{key: content[i], value: content[i+1]})
	}
	sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].key.Value < pairs[j].key.Value })
	for i, item := range pairs {
		content[i*2] = item.key
		content[i*2+1] = item.value
	}
}

func labelOf(s side) string {
	if strings.TrimSpace(s.Label) != "" {
		return oneLine(s.Label)
	}
	where := s.Path
	if strings.TrimSpace(where) == "" {
		where = s.Command
	}
	return oneLine(s.Target + ":" + where)
}

func oneLine(text string) string {
	return strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(text)
}

func unified(left, right, leftLabel, rightLabel string, contextLines int) string {
	changes := lineChanges(left, right)
	hunks := hunksFor(changes, contextLines)
	if len(hunks) == 0 {
		return ""
	}
	var b base.TextBuffer
	b.Addf("--- %s\n+++ %s\n", leftLabel, rightLabel)
	for _, h := range hunks {
		writeHunk(&b, changes, h)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func lineChanges(left, right string) []lineChange {
	dmp := diffmatchpatch.New()
	leftChars, rightChars, lineArray := dmp.DiffLinesToChars(left, right)
	diffs := dmp.DiffCharsToLines(dmp.DiffMain(leftChars, rightChars, false), lineArray)
	var changes []lineChange
	oldBefore, newBefore := 0, 0
	for _, d := range diffs {
		for _, raw := range splitChunks(d.Text) {
			text := strings.TrimSuffix(raw, "\n")
			noNewline := !strings.HasSuffix(raw, "\n")
			switch d.Type {
			case diffmatchpatch.DiffEqual:
				changes = append(changes, lineChange{kind: kindContext, text: text, noNewline: noNewline, oldBefore: oldBefore, newBefore: newBefore})
				oldBefore++
				newBefore++
			case diffmatchpatch.DiffDelete:
				changes = append(changes, lineChange{kind: kindDelete, text: text, noNewline: noNewline, oldBefore: oldBefore, newBefore: newBefore})
				oldBefore++
			case diffmatchpatch.DiffInsert:
				changes = append(changes, lineChange{kind: kindInsert, text: text, noNewline: noNewline, oldBefore: oldBefore, newBefore: newBefore})
				newBefore++
			}
		}
	}
	return changes
}

func splitChunks(text string) []string {
	if text == "" {
		return nil
	}
	parts := strings.SplitAfter(text, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}

func hunksFor(changes []lineChange, contextLines int) []hunkRange {
	var hunks []hunkRange
	for i, change := range changes {
		if change.kind == kindContext {
			continue
		}
		start := max(0, i-contextLines)
		end := min(len(changes), i+1+contextLines)
		if len(hunks) > 0 && start <= hunks[len(hunks)-1].end {
			hunks[len(hunks)-1].end = max(hunks[len(hunks)-1].end, end)
			continue
		}
		hunks = append(hunks, hunkRange{start: start, end: end})
	}
	return hunks
}

func writeHunk(b *base.TextBuffer, changes []lineChange, h hunkRange) {
	oldCount, newCount := 0, 0
	for _, change := range changes[h.start:h.end] {
		if change.kind != kindInsert {
			oldCount++
		}
		if change.kind != kindDelete {
			newCount++
		}
	}
	first := changes[h.start]
	oldStart := first.oldBefore + 1
	if oldCount == 0 {
		oldStart = first.oldBefore
	}
	newStart := first.newBefore + 1
	if newCount == 0 {
		newStart = first.newBefore
	}
	b.Addf("@@ -%s +%s @@\n", formatRange(oldStart, oldCount), formatRange(newStart, newCount))
	for _, change := range changes[h.start:h.end] {
		b.Add(string(change.kind) + change.text + "\n")
		if change.noNewline {
			b.Add(noNewlineMarker + "\n")
		}
	}
}

func formatRange(start, count int) string {
	if count == 1 {
		return strconv.Itoa(start)
	}
	return strconv.Itoa(start) + "," + strconv.Itoa(count)
}
