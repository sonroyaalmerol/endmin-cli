package codegraph

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/transaction"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	graph "github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph/lsp"
)

const (
	RenamePreview = "preview"
	RenameApply   = "apply"

	RenameSchema = `{"type":"object","additionalProperties":false,"required":["symbol","mode"],"properties":{` + symbolSchema + `,"destination":{"type":"string","minLength":1},"newName":{"type":"string","minLength":1,"maxLength":200},"mode":{"type":"string","enum":["` + RenamePreview + `","` + RenameApply + `"]}}}`

	renameByHandFmt  = "%v. Nothing was written. Edit the declaration and its callers by hand:\n%s"
	RenamePreviewFmt = "%s[%d file(s) would change; call code_rename with mode apply to write them]"
	RenameAppliedFmt = "%s in %d file(s):\n%s"

	maxPreviews    = 8
	maxRenameFiles = 200
	maxDiffShown   = 32 << 10
)

var (
	ErrRenameReadOnly   = errors.New("code_rename apply changes files, which you may not do here; use mode preview, and leave the change to the implementer in the Execute stage")
	ErrRenameUnprepared = errors.New("there is no preview of this rename; call code_rename with mode preview first")
	ErrRenameStale      = errors.New("a file changed since the preview, so nothing was written; preview again")
)

type ByHandError struct {
	Callers string
	cause   error
}

func (e *ByHandError) Error() string { return fmt.Sprintf(renameByHandFmt, e.cause, e.Callers) }
func (e *ByHandError) Unwrap() error { return e.cause }

type renameArgs struct {
	symbolTarget
	NewName     string `json:"newName"`
	Destination string `json:"destination"`
	Mode        string `json:"mode"`
}

func AppliesRename(raw string) bool {
	var args renameArgs
	return json.Unmarshal([]byte(raw), &args) == nil && args.Mode == RenameApply
}

type renamedFile struct {
	path   string
	digest [sha256.Size]byte
	edits  []lsp.TextEdit
}

type preview struct {
	key       string
	files     []renamedFile
	unchanged func() bool
}

type previews struct {
	mu   sync.Mutex
	kept []preview
}

func (p *previews) keep(made preview) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.kept = slices.DeleteFunc(p.kept, func(old preview) bool { return old.key == made.key })
	p.kept = append(p.kept, made)
	p.kept = slices.Delete(p.kept, 0, max(0, len(p.kept)-maxPreviews))
}

func (p *previews) take(key string) (preview, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	at := slices.IndexFunc(p.kept, func(one preview) bool { return one.key == key })
	if at < 0 {
		return preview{}, false
	}
	taken := p.kept[at]
	p.kept = slices.Delete(p.kept, at, at+1)
	return taken, true
}

func (s Semantic) rename(ctx context.Context, cwd string, opts graph.Options, raw json.RawMessage) (string, error) {
	var args renameArgs
	if err := toolloop.DecodeArgs(raw, &args); err != nil {
		return "", err
	}
	if (args.NewName == "") == (args.Destination == "") || strings.ContainsAny(args.NewName+args.Destination, "\r\n\x00") || args.NewName != "" && strings.TrimSpace(args.NewName) == "" {
		return "", errors.New("supply either newName to rename or destination to move")
	}
	key := strings.Join([]string{cwd, args.Symbol, args.Path, fmt.Sprint(args.Line), args.NewName, args.Destination}, "\x00")
	switch args.Mode {
	case RenamePreview:
		return s.previewRename(ctx, cwd, opts, args, key)
	case RenameApply:
		if !s.Writes {
			return "", ErrRenameReadOnly
		}
		summary := "renamed to " + args.NewName
		if args.Destination != "" {
			summary = "moved to " + args.Destination
		}
		return s.applyRename(ctx, cwd, summary, key, raw)
	}
	return "", fmt.Errorf("unknown mode %q; use %s or %s", args.Mode, RenamePreview, RenameApply)
}

func (s Semantic) previewRename(ctx context.Context, cwd string, opts graph.Options, args renameArgs, key string) (string, error) {
	found, err := s.locate(ctx, cwd, opts, args.symbolTarget)
	if err != nil {
		return "", err
	}
	if args.Destination != "" {
		return s.previewMove(ctx, found, args, key)
	}
	if strings.HasSuffix(found.at.Path, ".go") && !token.IsIdentifier(args.NewName) {
		return "", fmt.Errorf("%q is not a Go identifier", args.NewName)
	}
	unchanged, err := lsp.WatchSources(found.root, found.at.Path)
	if err != nil {
		return "", err
	}
	changes, err := askServer(ctx, s, found, func(command lsp.Command) ([]lsp.FileEdits, error) {
		return s.server.Rename(ctx, command, found.at, args.NewName)
	})
	if errors.Is(err, lsp.ErrUnavailable) {
		callers, staticErr := s.staticDecls(ctx, found.root, opts, args.Symbol, err, directCallers)
		if staticErr != nil {
			return "", staticErr
		}
		return "", &ByHandError{Callers: callers, cause: err}
	}
	if err != nil {
		return "", err
	}
	if len(changes) > maxRenameFiles {
		return "", fmt.Errorf("the rename touches %d files, more than the %d it may", len(changes), maxRenameFiles)
	}
	made := preview{key: key, unchanged: unchanged}
	var diff base.TextBuffer
	for _, change := range changes {
		path, err := s.within(found.root, change.Path)
		if err != nil {
			return "", err
		}
		file, err := transaction.Open(path, shownPath(found.root, path))
		if err != nil {
			return "", err
		}
		after, err := lsp.Apply(file.Before, change.Edits)
		if err != nil {
			return "", fmt.Errorf("%s: %w", file.Shown, err)
		}
		made.files = append(made.files, renamedFile{path: path, digest: sha256.Sum256([]byte(file.Before)), edits: change.Edits})
		diff.Add(edit.Unified(file.Shown, file.Before, after, edit.Lines(file.Before, after)), "\n")
	}
	if len(made.files) == 0 {
		return "", errors.New("the language server found nothing to rename")
	}
	if !made.unchanged() {
		return "", ErrRenameStale
	}
	s.previews.keep(made)
	return fmt.Sprintf(RenamePreviewFmt, base.Head(diff.String(), maxDiffShown), len(made.files)), nil
}

func (s Semantic) applyRename(ctx context.Context, cwd, newName, key string, raw json.RawMessage) (string, error) {
	made, ok := s.previews.take(key)
	if !ok {
		return "", ErrRenameUnprepared
	}
	root, err := s.within(cwd, cwd)
	if err != nil {
		return "", err
	}
	files := make([]*transaction.File, 0, len(made.files))
	var names base.TextBuffer
	for _, planned := range made.files {
		if _, err := s.within(root, planned.path); err != nil {
			return "", err
		}
		file, err := transaction.Open(planned.path, shownPath(root, planned.path))
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrRenameStale, err)
		}
		if sha256.Sum256([]byte(file.Before)) != planned.digest {
			return "", fmt.Errorf("%w: %s", ErrRenameStale, file.Shown)
		}
		if file.After, err = lsp.Apply(file.Before, planned.edits); err != nil {
			return "", fmt.Errorf("%s: %w", file.Shown, err)
		}
		files = append(files, file)
		names.Addf("%s\n", file.Shown)
	}
	if !made.unchanged() {
		return "", ErrRenameStale
	}
	if s.Watch != nil {
		defer s.Watch(ctx, "", raw)()
	}
	if err := transaction.Apply(ctx, files); err != nil {
		return "", err
	}
	ledger := edit.From(ctx)
	for _, file := range files {
		ledger.Note(file.Path, file.After)
	}
	return fmt.Sprintf(RenameAppliedFmt, newName, len(files), names.String()), nil
}
