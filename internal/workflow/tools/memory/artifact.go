package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const (
	ErrHidden           = "memory: %s is memory this session may not read."
	ErrReserved         = "memory: %s is saved through its own tool, not committed."
	ErrOutlineOfHeading = "memory: outline covers the whole document; give outline or heading, not both."
	ErrOccurrenceAlone  = "memory: occurrence picks among headings of the same name; give heading too."
	noChanges           = "No differences."
)

type addressed struct {
	URI string `json:"uri"`
}

type selection struct {
	Outline    bool   `json:"outline"`
	Heading    string `json:"heading"`
	Occurrence int    `json:"occurrence"`
	Offset     int    `json:"offset"`
	Limit      int    `json:"limit"`
}

type view struct {
	selection
	rev         int64
	withOutline bool
}

func (s Session) visible(uri artifact.URI) bool {
	scope, isTopic := s.Store.TopicScope(uri)
	return !isTopic || scope == memory.ScopeRepo || scope == memory.ScopeUser && !s.ReadOnly
}

func (s Session) readable(raw string) (artifact.URI, error) {
	uri, err := artifact.ParseURI(raw)
	if err == nil && !s.visible(uri) {
		err = fmt.Errorf(ErrHidden, raw)
	}
	return uri, err
}

func (s Session) show(ctx context.Context, store *artifact.Store, uri artifact.URI, want view) (string, error) {
	if want.Outline && want.Heading != "" {
		return "", errors.New(ErrOutlineOfHeading)
	}
	if want.Occurrence != 0 && want.Heading == "" {
		return "", errors.New(ErrOccurrenceAlone)
	}
	var document artifact.Document
	var section artifact.Section
	var contents artifact.Contents
	var err error
	switch {
	case want.Outline:
		contents, err = store.Outline(ctx, uri, want.rev)
		document.Revision = contents.Revision
	case want.Heading != "":
		section, err = store.ReadSection(ctx, uri, want.rev, want.Heading, want.Occurrence)
		document = section.Document
	default:
		document, err = store.Read(ctx, uri, want.rev)
	}
	if err != nil {
		return "", err
	}
	status := "current"
	if stale, err := document.Stale(s.Root); err != nil {
		status = "unknown: " + err.Error()
	} else if stale {
		status = "stale"
	}
	var out base.TextBuffer
	out.Addf("%s rev %d, glossary %s\n", uri, document.Rev, status)
	if want.Outline {
		lines := outlineLines(contents.Headings)
		out.Addf("%d heading%s\n\n%s", len(lines), base.Plural(len(lines)), window(strings.Join(lines, "\n"), want.Offset, want.Limit))
		return out.String(), nil
	}
	if section.Occurrences > 1 {
		out.Addf("%q occurs %d times: this is occurrence %d, lines %d-%d\n", section.Heading.Title, section.Occurrences, section.Heading.Occurrence, section.Heading.StartLine, section.Heading.EndLine)
	}
	if want.withOutline {
		contents, err = store.Outline(ctx, uri, document.Rev)
		if err != nil {
			return "", err
		}
		for _, line := range outlineLines(contents.Headings) {
			out.Add(line, "\n")
		}
	}
	out.Addf("\n%s", window(string(document.Content), want.Offset, want.Limit))
	return out.String(), nil
}

func outlineLines(headings []artifact.Heading) []string {
	lines := make([]string, 0, len(headings))
	for _, heading := range headings {
		repeated := ""
		if heading.Occurrence > 1 {
			repeated = fmt.Sprintf(", occurrence %d", heading.Occurrence)
		}
		lines = append(lines, fmt.Sprintf("- %s %s (lines %d-%d%s)", strings.Repeat("#", heading.Level), heading.Title, heading.StartLine, heading.EndLine, repeated))
	}
	return lines
}

func window(text string, offset, limit int) string {
	lines := codegraph.SplitLines(text)
	if offset > 1 {
		if offset > len(lines) {
			return ""
		}
		lines = lines[offset-1:]
	}
	if limit <= 0 || limit > maxLines {
		limit = maxLines
	}
	return strings.Join(lines[:min(limit, len(lines))], "\n")
}

func (s Session) read(ctx context.Context, params json.RawMessage) (string, error) {
	var asked struct {
		addressed
		selection
		Rev int64 `json:"rev"`
	}
	if err := toolkit.Decode(params, &asked); err != nil {
		return "", err
	}
	uri, err := s.readable(asked.URI)
	if err != nil {
		return "", err
	}
	return s.show(ctx, s.Store.Artifacts(), uri, view{selection: asked.selection, rev: asked.Rev})
}

func (s Session) diff(ctx context.Context, params json.RawMessage) (string, error) {
	var asked struct {
		addressed
		FromRev int64  `json:"from_rev"`
		ToRev   int64  `json:"to_rev"`
		Other   string `json:"other_uri"`
	}
	if err := toolkit.Decode(params, &asked); err != nil {
		return "", err
	}
	uri, err := s.readable(asked.URI)
	if err != nil {
		return "", err
	}
	store := s.Store.Artifacts()
	if asked.Other != "" {
		other, err := s.readable(asked.Other)
		if err != nil {
			return "", err
		}
		return changes(store.DiffAcross(ctx, uri, asked.FromRev, other, asked.ToRev))
	}
	from := asked.FromRev
	if from == 0 {
		latest, err := store.Read(ctx, uri, asked.ToRev)
		if err != nil {
			return "", err
		}
		from = latest.Rev - 1
	}
	return changes(store.Diff(ctx, uri, from, asked.ToRev))
}

func changes(diff string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	return cmp.Or(diff, noChanges), nil
}

func (s Session) commit(ctx context.Context, params json.RawMessage) (string, error) {
	if s.ReadOnly {
		return "", errors.New(ErrReadOnly)
	}
	var asked struct {
		addressed
		Content     string `json:"content"`
		ExpectedRev int64  `json:"expected_rev"`
	}
	if err := toolkit.Decode(params, &asked); err != nil {
		return "", err
	}
	uri, err := artifact.ParseURI(asked.URI)
	if err != nil {
		return "", err
	}
	if _, isTopic := s.Store.TopicScope(uri); isTopic || workflow.IsHandoffURI(uri) {
		return "", fmt.Errorf(ErrReserved, asked.URI)
	}
	saved, err := s.Store.Artifacts().Commit(ctx, artifact.Change{URI: uri, Content: []byte(asked.Content), ExpectedRev: asked.ExpectedRev, GlossaryRoot: s.Root})
	if err != nil {
		return "", err
	}
	confirmation := fmt.Sprintf("Saved %s rev %d.", uri, saved.Rev)
	if err := s.Store.Recall().Index(ctx, []string{uri.String()}, []string{asked.Content}); err != nil {
		return fmt.Sprintf("%s Warning: it is not indexed for vector search: %v", confirmation, err), nil
	}
	return confirmation, nil
}
