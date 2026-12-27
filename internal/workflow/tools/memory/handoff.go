package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const (
	ErrNoHandoffYet           = "No earlier stage handoff exists yet; read the task with read_file."
	ErrUnknownHandoffStageFmt = "unknown stage %q: use research, design, plan or execute"
	ErrNoRun                  = "memory: no workflow stage is active; name run_id."
	ErrRunID                  = "memory: %q is not a run id."
)

func (s Session) handoff(ctx context.Context, params json.RawMessage) (string, error) {
	var asked struct {
		RunID   string `json:"run_id"`
		Stage   string `json:"stage"`
		Heading string `json:"heading"`
		Offset  int    `json:"offset"`
		Limit   int    `json:"limit"`
	}
	if err := toolkit.Decode(params, &asked); err != nil {
		return "", err
	}
	if s.Handoffs == nil {
		return "", errors.New(ErrUnavailable)
	}
	runID, before := asked.RunID, len(workflow.Stages)
	if runID == "" || runID == s.RunID {
		if s.RunID == "" {
			return "", errors.New(ErrNoRun)
		}
		runID, before = s.RunID, s.Stage
	}
	if !workflow.ValidRunID(runID) {
		return "", fmt.Errorf(ErrRunID, runID)
	}
	read := func(stage int) (string, error) {
		return s.show(ctx, s.Handoffs, workflow.HandoffURI(runID, workflow.Stages[stage]), view{heading: asked.Heading, offset: asked.Offset, limit: asked.Limit, outline: true})
	}
	name := strings.ToLower(strings.TrimSpace(asked.Stage))
	if name != "" {
		stage := slices.IndexFunc(workflow.Stages[:], func(spec workflow.StageSpec) bool { return spec.Name == name || spec.Folder == name })
		if stage < 0 {
			return "", fmt.Errorf(ErrUnknownHandoffStageFmt, asked.Stage)
		}
		return read(stage)
	}
	for stage := min(before, len(workflow.Stages)) - 1; stage >= 0; stage-- {
		text, err := read(stage)
		if !errors.Is(err, artifact.ErrNotFound) {
			return text, err
		}
	}
	return "", errors.New(ErrNoHandoffYet)
}
