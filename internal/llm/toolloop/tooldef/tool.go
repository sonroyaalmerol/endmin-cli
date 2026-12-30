// Package tooldef holds what every built-in tool is made of and the limits they share.
package tooldef

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

type Tool struct {
	llm.ToolSpec
	Run func(ctx context.Context, args json.RawMessage) (string, error)
	// RunImages, when set, runs the tool for callers that can show the model
	// images, such as read_file on a picture; Run serves the rest.
	RunImages func(ctx context.Context, args json.RawMessage) (string, []llm.Image, error)
	// Parallel is for a tool that only reads: its calls may overlap.
	Parallel bool
	Deferred bool
	Prompt   prompt.Text
}

// Call runs the tool, with the images it returns when it can return some.
func (t Tool) Call(ctx context.Context, args json.RawMessage) (string, []llm.Image, error) {
	args = edit.Fit(args, t.Parameters)
	if t.RunImages != nil {
		return t.RunImages(ctx, args)
	}
	text, err := t.Run(ctx, args)
	return text, nil, err
}

// argOptions decode tool arguments as encoding/json does, refusing fields
// the tool does not have. They are joined once: joining allocates.
var argOptions = jsonv2.JoinOptions(json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false), jsonv2.RejectUnknownMembers(true))

func DecodeArgs(args json.RawMessage, target any) error {
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	if err := jsonv2.Unmarshal(trimmed, target, argOptions); err != nil {
		var field *jsonv2.SemanticError
		if errors.Is(err, jsonv2.ErrUnknownName) && errors.As(err, &field) && field.GoType != nil && field.GoType.Kind() == reflect.Struct {
			names := argumentNames(field.GoType)
			if len(names) > 0 {
				return metrics.Because(metrics.RefusedArguments, fmt.Errorf("the tool arguments are not valid: unknown field %q, valid fields: %s", field.JSONPointer.LastToken(), strings.Join(names, ", ")))
			}
		}
		return metrics.Because(metrics.RefusedArguments, fmt.Errorf("the tool arguments are not valid: %w", err))
	}
	return nil
}

func argumentNames(t reflect.Type) []string {
	var names []string
	for _, f := range reflect.VisibleFields(t) {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !f.IsExported() || name == "-" || f.Anonymous && name == "" {
			continue
		}
		names = append(names, cmp.Or(name, f.Name))
	}
	return names
}

const (
	OldStringAbsent = "the old string does not occur"
	// HiddenNote tells a model how to use what it cannot see.
	HiddenNote = " Text such as {{secret:name}} stands for a value hidden from you. Copy it exactly as you see it, and the value is put in its place."

	MaxCaptureBytes    = 16 << 20
	CaptureDroppedNote = "[Output past 16 MiB was not kept. Write it to a file and read or search that.]"

	DefaultCommandTimeout = 2 * time.Minute
	MaxCommandTimeout     = 10 * time.Minute
)

const cappedNote = "\n[The longest limit here is %s, less than the timeoutMs asked for, so the same command will end the same way. Narrow it, or start it as a background job if you have that tool.]"

// CappedNote tells a model whose command ran out of time that it had less
// than it asked for; it is empty for every other end.
func CappedNote(askedMS int, limit time.Duration, ended error) string {
	if !errors.Is(ended, context.DeadlineExceeded) || time.Duration(askedMS)*time.Millisecond <= limit {
		return ""
	}
	return fmt.Sprintf(cappedNote, limit)
}

var ErrMountReadOnly = errors.New("toolloop: the workflow store is read-only for this tool")
