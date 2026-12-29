package fstools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/codecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/transaction"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/tooldef"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	EditFileToolName = guard.EditFile

	EditsKey = "edits"
	pathKey  = "path"
)

var editFileText = editFileDescription.With(map[string]any{"HiddenNote": tooldef.HiddenNote})

var editFileDescription = prompt.New("toolloop/edit_file", `Replace exact text in a workspace file and return a unified diff. Prefer this over sed -i, perl -pi and rewriting whole files. Set replaceAll to replace every occurrence; expectedCount asserts how many occurrences must exist. For one edit give path, old and new. To change several places or files in one call, give edits instead, a list of such edits. They apply in order, so an edit sees the ones before it. No file is written unless every edit fits, and when a write fails the files written before it are restored and the error says what became of each. Set preview to check the edits and see the diff without writing any file.{{.HiddenNote}}`, "HiddenNote")

var EditFileArgKeys = []string{pathKey, "old", "new", "replaceAll", "expectedCount", EditsKey, "preview"}

func EditFileRequiredKeys(input map[string]any) []string {
	if _, many := input[EditsKey]; many {
		return []string{EditsKey}
	}
	return []string{pathKey, "old", "new"}
}

type fileEdit struct {
	Path          string  `json:"path"`
	Old           string  `json:"old"`
	New           *string `json:"new"`
	ReplaceAll    bool    `json:"replaceAll,omitempty"`
	ExpectedCount int     `json:"expectedCount,omitempty"`
}

type editFileArgs struct {
	fileEdit
	Edits   []fileEdit `json:"edits,omitempty"`
	Preview bool       `json:"preview,omitempty"`
}

func EditPaths(args json.RawMessage) []string {
	var call struct {
		Edits []struct {
			Path string `json:"path"`
		} `json:"edits"`
	}
	if err := json.Unmarshal(args, &call); err != nil && len(call.Edits) == 0 {
		return nil
	}
	paths := make([]string, len(call.Edits))
	for i, one := range call.Edits {
		paths[i] = one.Path
	}
	return paths
}

func InputEditPaths(input map[string]any) []string {
	edits, given := input[EditsKey]
	if !given {
		return nil
	}
	args, err := json.Marshal(map[string]any{EditsKey: edits})
	if err != nil {
		return nil
	}
	return EditPaths(args)
}

func EditFileTool(w Workspace) tooldef.Tool {
	return tooldef.Tool{
		Name:        EditFileToolName,
		Description: editFileText,
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"preview":{"type":"boolean"},"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"},"replaceAll":{"type":"boolean"},"expectedCount":{"type":"integer","minimum":1},"edits":{"type":"array","minItems":1,"items":{"type":"object","additionalProperties":false,"required":["path","old","new"],"properties":{"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"},"replaceAll":{"type":"boolean"},"expectedCount":{"type":"integer","minimum":1}}}}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed editFileArgs
			if err := tooldef.DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if parsed.Edits == nil && parsed.Preview {
				return editFiles(ctx, w, []fileEdit{parsed.fileEdit}, true)
			}
			if parsed.Edits == nil {
				return editFile(ctx, w, parsed.fileEdit)
			}
			if parsed.fileEdit != (fileEdit{}) {
				return "", errors.New("give either edits or path, old and new, not both")
			}
			if len(parsed.Edits) == 0 {
				return "", errors.New("the list of edits is empty")
			}
			return editFiles(ctx, w, parsed.Edits, parsed.Preview)
		},
	}
}

func editFile(ctx context.Context, w Workspace, one fileEdit) (string, error) {
	resolved, err := editTarget(ctx, w, one)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return "", w.Nearest(resolved, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	content := borrow.Own(data)
	crlf := edit.UsesCRLF(content)
	if crlf {
		content = strings.ReplaceAll(content, "\r\n", "\n")
	}
	done, err := one.replace(ctx, resolved, content)
	if err != nil {
		if errors.Is(err, edit.ErrClash) {
			edit.From(ctx).Note(resolved, content)
		}
		return "", err
	}
	return writeEdit(ctx, resolved, one.Path, content, done.text, crlf, info.Mode().Perm(), done.hunks, done.note)
}

func editFiles(ctx context.Context, w Workspace, edits []fileEdit, preview bool) (string, error) {
	const refused = "no file was written, as edits[%d] failed: %w"
	resolved := make([]string, len(edits))
	for i, one := range edits {
		var err error
		if resolved[i], err = editTarget(ctx, w, one); err != nil {
			return "", fmt.Errorf(refused, i, err)
		}
	}
	ledger := edit.From(ctx)
	files := make([]*transaction.File, 0, len(edits))
	notes := make(map[string]string, len(edits))
	for i, one := range edits {
		at := slices.IndexFunc(files, func(file *transaction.File) bool { return file.Path == resolved[i] })
		if at < 0 {
			file, err := transaction.Open(resolved[i], one.Path)
			if err != nil {
				return "", fmt.Errorf(refused, i, w.Nearest(resolved[i], err))
			}
			at, files = len(files), append(files, file)
		}
		file := files[at]
		done, err := one.replace(ctx, file.Path, file.After)
		if err != nil {
			switch {
			case !file.Changed() && errors.Is(err, edit.ErrClash):
				ledger.Note(file.Path, file.Before)
			case errors.Is(err, edit.ErrClash):
				err = fmt.Errorf("%s: %w, after the earlier edits of this call; read the file and send all of them again", file.Shown, edit.ErrClash)
			case file.Changed():
				err = fmt.Errorf("%w\nThat is the text as the earlier edits of this call would leave it, not what the file holds", err)
			}
			return "", fmt.Errorf(refused, i, err)
		}
		file.After = done.text
		notes[file.Path] += done.note
	}
	if preview {
		return previewReport(ctx, files, notes), nil
	}
	if err := transaction.Apply(ctx, files); err != nil {
		return "", err
	}
	reports := make([]string, 0, len(files)+1)
	written := 0
	for _, file := range files {
		if !file.Changed() {
			reports = append(reports, file.Shown+": not written, as its edits cancel out")
			continue
		}
		written++
		ledger.Note(file.Path, file.After)
		reports = append(reports, editReport(ctx, file.Shown, file.Before, file.After, nil, notes[file.Path]))
	}
	reports = append(reports, fmt.Sprintf("wrote %d file(s)", written))
	return strings.Join(reports, "\n"), nil
}

func previewReport(ctx context.Context, files []*transaction.File, notes map[string]string) string {
	reports := make([]string, 0, len(files)+1)
	for _, file := range files {
		if file.Changed() {
			reports = append(reports, editReport(ctx, file.Shown, file.Before, file.After, nil, notes[file.Path]))
		}
	}
	return strings.Join(append(reports, "preview only, no file was written"), "\n")
}

func editTarget(ctx context.Context, w Workspace, one fileEdit) (string, error) {
	if one.Path == "" {
		return "", errors.New("the path is empty")
	}
	if one.Old == "" {
		return "", errors.New("the old string is empty")
	}
	if one.New == nil {
		return "", errors.New("the new string is missing; give \"\" to delete the old string")
	}
	if strings.ReplaceAll(one.Old, "\r\n", "\n") == strings.ReplaceAll(*one.New, "\r\n", "\n") {
		return "", metrics.Because(metrics.RefusedArguments, errors.New("the old and new strings are identical, so this edit changes nothing. If the file already says what you want, go on; otherwise give the new text"))
	}
	if _, _, ok := w.MountKey(one.Path); ok {
		return "", fmt.Errorf("%w: %s", tooldef.ErrMountReadOnly, one.Path)
	}
	return w.Resolve(ctx, one.Path)
}

type replaced struct {
	text  string
	hunks []edit.Hunk
	note  string
}

func (one fileEdit) replace(ctx context.Context, resolved, content string) (replaced, error) {
	old := strings.ReplaceAll(one.Old, "\r\n", "\n")
	replacement := strings.ReplaceAll(*one.New, "\r\n", "\n")
	offsets := matchOffsets(content, old)
	if len(offsets) == 0 && !one.ReplaceAll && one.ExpectedCount <= 1 {
		result, err := edit.From(ctx).Reconcile(resolved, one.Path, content, old, replacement)
		if err == nil {
			return replaced{text: result.Text, note: result.Note}, nil
		}
		if !errors.Is(err, edit.ErrUnknown) {
			return replaced{}, err
		}
	}
	if one.ExpectedCount > 0 && len(offsets) != one.ExpectedCount {
		return replaced{}, metrics.Because(metrics.RefusedNoMatch, fmt.Errorf("expected %d occurrence(s) of the old string in %s, found %d", one.ExpectedCount, one.Path, len(offsets)))
	}
	if len(offsets) == 0 {
		if lineNo, line, ok := closestLine(content, old); ok {
			return replaced{}, metrics.Because(metrics.RefusedNoMatch, fmt.Errorf(tooldef.OldStringAbsent+" in %s\nclosest line %d: %s", one.Path, lineNo, line))
		}
		return replaced{}, metrics.Because(metrics.RefusedNoMatch, fmt.Errorf(tooldef.OldStringAbsent+" in %s%s", one.Path, edit.From(ctx).Hint(old)))
	}
	if len(offsets) > 1 && !one.ReplaceAll {
		numbers := make([]string, 0, min(len(offsets), 10))
		for _, offset := range offsets[:min(len(offsets), 10)] {
			numbers = append(numbers, fmt.Sprintf("%d", strings.Count(content[:offset], "\n")+1))
		}
		return replaced{}, fmt.Errorf("the old string occurs %d times in %s at lines %s; add context or set replaceAll", len(offsets), one.Path, strings.Join(numbers, ", "))
	}
	updated, hunks := applyEdits(content, old, replacement, offsets)
	return replaced{updated, hunks, fmt.Sprintf("\nreplaced %d occurrence(s)", len(offsets))}, nil
}

func editReport(ctx context.Context, shown, content, updated string, hunks []edit.Hunk, note string) string {
	if hunks == nil {
		hunks = edit.Lines(content, updated)
	}
	return edit.Unified(shown, content, updated, hunks) + note + codecheck.Note(shown, content, updated) + prosecheck.Note(shown, content, updated) + edit.From(ctx).Check(content, updated)
}

func writeEdit(ctx context.Context, path, shown, content, updated string, crlf bool, mode fs.FileMode, hunks []edit.Hunk, note string) (string, error) {
	out := updated
	if crlf {
		out = strings.ReplaceAll(updated, "\n", "\r\n")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(out); err != nil {
		return "", errors.Join(err, f.Close())
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	edit.From(ctx).Note(path, updated)
	return editReport(ctx, shown, content, updated, hunks, note), nil
}

func matchOffsets(content, old string) []int {
	if old == "" {
		return nil
	}
	offsets := make([]int, 0, 4)
	start := 0
	for {
		index := strings.Index(content[start:], old)
		if index < 0 {
			break
		}
		position := start + index
		offsets = append(offsets, position)
		start = position + len(old)
	}
	return offsets
}

func closestLine(content, old string) (int, string, bool) {
	oldLines := strings.Split(old, "\n")
	needle := strings.Join(strings.Fields(oldLines[0]), "")
	if needle == "" {
		return 0, "", false
	}
	for index, line := range strings.Split(content, "\n") {
		stripped := strings.Join(strings.Fields(line), "")
		if strings.Contains(stripped, needle) {
			return index + 1, strings.TrimSpace(line), true
		}
	}
	return 0, "", false
}

func applyEdits(content, old, replacement string, offsets []int) (string, []edit.Hunk) {
	buffer := make([]byte, 0, len(content))
	changes := make([]edit.Hunk, 0, len(offsets))
	oldCount := 1 + strings.Count(old[:len(old)-1], "\n")
	newCount := oldCount + strings.Count(replacement, "\n") - strings.Count(old, "\n")
	last := 0
	oldLine := 0
	newLine := 0
	for _, offset := range offsets {
		chunk := content[last:offset]
		buffer = append(buffer, chunk...)
		newlines := strings.Count(chunk, "\n")
		oldLine += newlines
		newLine += newlines
		oldStart := oldLine
		newStart := newLine
		changes = append(changes, edit.Hunk{From: oldStart, FromEnd: oldStart + oldCount, To: newStart, ToEnd: newStart + newCount})
		buffer = append(buffer, replacement...)
		newLine += strings.Count(replacement, "\n")
		oldLine += strings.Count(old, "\n")
		last = offset + len(old)
	}
	buffer = append(buffer, content[last:]...)
	return string(buffer), changes
}
