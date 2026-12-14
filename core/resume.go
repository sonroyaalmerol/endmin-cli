package core

import (
	"encoding/json"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	endminworkflow "github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

type Entry struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

type Resume struct {
	SessionID    string  `json:"sessionId"`
	Entries      []Entry `json:"entries"`
	Interrupted  bool    `json:"interrupted"`
	WorkflowType string  `json:"workflowType,omitempty"`
}

type Checkpoint struct {
	SessionID     string  `json:"sessionId"`
	WorkflowRunID string  `json:"workflowRunId,omitempty"`
	Stage         int     `json:"stage"`
	Live          bool    `json:"live"`
	Model         string  `json:"model,omitempty"`
	Effort        string  `json:"effort,omitempty"`
	Entries       []Entry `json:"entries,omitempty"`
	WorkflowType  string  `json:"workflowType,omitempty"`
}

func (r *Run) Checkpoint() Checkpoint {
	if r.host == nil {
		return Checkpoint{}
	}
	snapshot := r.host.Snapshot()
	return Checkpoint{
		SessionID:     snapshot.SessionID,
		WorkflowRunID: markerRunID(snapshot.Entries),
		Stage:         snapshot.Stage,
		Live:          snapshot.Live,
		Model:         snapshot.Model,
		Effort:        snapshot.Effort,
		Entries:       fromEntries(snapshot.Entries),
		WorkflowType:  snapshot.WorkflowType,
	}
}

func fromResume(resume *Resume) *workflow.Resume {
	if resume == nil {
		return nil
	}
	return &workflow.Resume{
		SessionID:   resume.SessionID,
		Entries:     toEntries(resume.Entries),
		Interrupted: resume.Interrupted,
	}
}

func toEntries(entries []Entry) []endmin.Entry {
	if entries == nil {
		return nil
	}
	out := make([]endmin.Entry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, endmin.Entry{Type: entry.Type, Data: entry.Data})
	}
	return out
}

func fromEntries(entries []endmin.Entry) []Entry {
	if entries == nil {
		return nil
	}
	out := make([]Entry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, Entry{Type: entry.Type, Data: entry.Data})
	}
	return out
}

func markerRunID(entries []endmin.Entry) string {
	type rawMarker struct {
		ID    *string `json:"id"`
		Stage *int    `json:"stage"`
	}
	for _, entry := range slices.Backward(entries) {
		if entry.Type != endmin.MarkerType {
			continue
		}
		var marker rawMarker
		if err := json.Unmarshal(entry.Data, &marker); err != nil {
			continue
		}
		if marker.ID == nil || !endminworkflow.ValidRunID(*marker.ID) || marker.Stage == nil {
			continue
		}
		return *marker.ID
	}
	return ""
}
