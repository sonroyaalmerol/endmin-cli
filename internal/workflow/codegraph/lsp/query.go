package lsp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
)

var (
	ErrFileOperation = errors.New("lsp: the rename creates, moves or deletes files, which is not supported")
	ErrBadEdit       = errors.New("lsp: the server sent an edit that does not fit the file")
)

type Point struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type Range struct {
	Start Point `json:"start"`
	End   Point `json:"end"`
}

type TextEdit struct {
	Range   Range  `json:"range"`
	NewText string `json:"newText"`
}

type FileEdits struct {
	Path  string
	Edits []TextEdit
}

type Position struct {
	Path  string
	Point Point
}

type located struct {
	URI   string `json:"uri"`
	Range Range  `json:"range"`
}

type diagnosticReport struct {
	Items []struct {
		located
		Message string `json:"message"`
	} `json:"items"`
}

type workspaceEdit struct {
	Changes         map[string][]TextEdit `json:"changes"`
	DocumentChanges []struct {
		Kind         string       `json:"kind"`
		TextDocument textDocument `json:"textDocument"`
		Edits        []TextEdit   `json:"edits"`
	} `json:"documentChanges"`
}

type Location struct {
	Path   string
	Line   int
	Column int
}

func (p Position) params() positionParams {
	return positionParams{documentParams{textDocument{URI(p.Path)}}, p.Point}
}

func Columns(text string) int {
	units := 0
	for _, r := range text {
		units += utf16.RuneLen(r)
	}
	return units
}

func (s *Service) References(ctx context.Context, command Command, at Position) ([]Location, error) {
	return s.locations(ctx, command, referencesParams{at.params(), referenceContext{IncludeDeclaration: true}})
}

func (s *Service) Implementations(ctx context.Context, command Command, at Position) ([]Location, error) {
	return s.locations(ctx, command, implementationParams{at.params()})
}

func (s *Service) locations(ctx context.Context, command Command, params payload) ([]Location, error) {
	var found []located
	err := s.with(ctx, command, func(ctx context.Context, c *conn) error {
		reply, err := c.call(ctx, params)
		if err != nil || reply == nil {
			return err
		}
		return json.Unmarshal(reply, &found)
	})
	if err != nil {
		return nil, err
	}
	out := make([]Location, 0, len(found))
	for _, one := range found {
		path, err := fromURI(one.URI)
		if err != nil {
			return nil, err
		}
		out = append(out, Location{Path: path, Line: one.Range.Start.Line + 1, Column: one.Range.Start.Character + 1})
	}
	slices.SortFunc(out, func(a, b Location) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), a.Line-b.Line, a.Column-b.Column)
	})
	return out, nil
}

func (c *conn) diagnostics(ctx context.Context, path string) (diagnosticReport, error) {
	var report diagnosticReport
	if c.pushOnly {
		var pushed struct{ Diagnostics json.RawMessage }
		select {
		case <-ctx.Done():
			return report, ctx.Err()
		case raw := <-c.published[URI(path)]:
			if err := json.Unmarshal(raw, &pushed); err != nil {
				return report, err
			}
			if err := json.Unmarshal(pushed.Diagnostics, &report.Items); err != nil {
				return report, err
			}
		}
	} else {
		reply, err := c.call(ctx, diagnosticParams{documentParams{textDocument{URI(path)}}})
		if err != nil {
			return report, err
		}
		if err := json.Unmarshal(reply, &report); err != nil {
			return report, err
		}
	}
	if report.Items == nil {
		return report, fmt.Errorf("%w: no diagnostic report for %s", ErrUnavailable, path)
	}
	return report, nil
}

func (s *Service) Diagnostics(ctx context.Context, command Command, paths []string) ([]projectcheck.Diagnostic, error) {
	command.Documents = paths
	command.diagnostics = true
	var out []projectcheck.Diagnostic
	err := s.with(ctx, command, func(ctx context.Context, c *conn) error {
		out = nil
		for _, path := range paths {
			report, err := c.diagnostics(ctx, path)
			if err != nil {
				return err
			}
			shown, err := filepath.Rel(command.Root, path)
			if err != nil {
				return err
			}
			for _, item := range report.Items {
				if len(out) == projectcheck.MaxCheckEntries {
					return nil
				}
				out = append(out, projectcheck.Diagnostic{File: filepath.ToSlash(shown), Line: item.Range.Start.Line + 1, Col: item.Range.Start.Character + 1, Msg: item.Message})
			}
		}
		return nil
	})
	return out, err
}

func (s *Service) Rename(ctx context.Context, command Command, at Position, newName string) ([]FileEdits, error) {
	var edit workspaceEdit
	err := s.with(ctx, command, func(ctx context.Context, c *conn) error {
		reply, err := c.call(ctx, renameParams{at.params(), newName})
		if err != nil || reply == nil {
			return err
		}
		return json.Unmarshal(reply, &edit)
	})
	if err != nil {
		return nil, err
	}
	byURI := map[string][]TextEdit{}
	for uri, edits := range edit.Changes {
		byURI[uri] = append(byURI[uri], edits...)
	}
	for _, change := range edit.DocumentChanges {
		if change.Kind != "" {
			return nil, ErrFileOperation
		}
		byURI[change.TextDocument.URI] = append(byURI[change.TextDocument.URI], change.Edits...)
	}
	out := make([]FileEdits, 0, len(byURI))
	for uri, edits := range byURI {
		path, err := fromURI(uri)
		if err != nil {
			return nil, err
		}
		out = append(out, FileEdits{Path: path, Edits: edits})
	}
	slices.SortFunc(out, func(a, b FileEdits) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

func Apply(content string, edits []TextEdit) (string, error) {
	ordered := slices.Clone(edits)
	slices.SortStableFunc(ordered, func(a, b TextEdit) int {
		return cmp.Or(a.Range.Start.Line-b.Range.Start.Line, a.Range.Start.Character-b.Range.Start.Character)
	})
	var out base.TextBuffer
	copied := 0
	for _, one := range ordered {
		start, startOK := offset(content, one.Range.Start)
		end, endOK := offset(content, one.Range.End)
		if !startOK || !endOK || start < copied || end < start {
			return "", ErrBadEdit
		}
		out.Add(content[copied:start])
		out.Add(strings.ReplaceAll(one.NewText, "\r\n", "\n"))
		copied = end
	}
	out.Add(content[copied:])
	return out.String(), nil
}

func offset(content string, at Point) (int, bool) {
	start := 0
	for range at.Line {
		end := strings.IndexByte(content[start:], '\n')
		if end < 0 {
			return 0, false
		}
		start += end + 1
	}
	line, _, _ := strings.Cut(content[start:], "\n")
	units := 0
	for i, r := range line {
		if units >= at.Character {
			return start + i, units == at.Character
		}
		units += utf16.RuneLen(r)
	}
	return start + len(line), units == at.Character
}

func URI(path string) string {
	slashed := filepath.ToSlash(path)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}

func fromURI(uri string) (string, error) {
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme != "file" {
		return "", fmt.Errorf("lsp: %q is not a file", uri)
	}
	path := parsed.Path
	if len(path) > 2 && path[0] == '/' && path[2] == ':' {
		path = path[1:]
	}
	return filepath.FromSlash(path), nil
}
