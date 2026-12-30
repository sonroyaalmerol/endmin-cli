package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

func (e *Engine) OnSessionStart(ctx context.Context) {
	e.resetRuntimeState()
	e.syncSession()
}

func (e *Engine) OnSessionReplaced(ctx context.Context, previous string) {
	if marker, ok := e.marker(); ok && previous != "" {
		saved, err := e.store.ReadState(marker.ID)
		if err == nil && !saved.Completed && saved.Stage == marker.Stage && saved.SessionID == previous {
			if err := e.rebindSession(marker.ID); err != nil {
				e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
			}
		}
	}
	e.syncSession()
}

func (e *Engine) resetRuntimeState() {
	e.mu.Lock()
	e.handoffReady = ""
	e.baseTools = nil
	e.mu.Unlock()
	e.hooks.Reset()
}

// marker is the stage the session was opened for; false when it is none of
// this workflow's, as after the workflow lost a stage.
func (e *Engine) marker() (spec.Marker, bool) {
	marker, ok := workflow.StageMarker(e.host)
	return marker, ok && marker.Workflow == e.workflow() && e.flow.Valid(marker.Stage)
}

// GatedMarker is the stage whose rules a call follows: that of the session's
// run until the run is over, also when another session took it over.
func (e *Engine) GatedMarker() (spec.Marker, bool) {
	marker, ok := e.marker()
	if !ok {
		return marker, false
	}
	saved, err := e.store.ReadState(marker.ID)
	return marker, err == nil && !saved.Completed
}

// LiveMarker is the stage the session works on; false when it has none, or
// another session took it over.
func (e *Engine) LiveMarker() (spec.Marker, bool) {
	host := e.host
	marker, ok := e.marker()
	if !ok {
		return spec.Marker{}, false
	}
	if _, err := e.store.AssertActive(marker, host.SessionID()); err != nil {
		return marker, false
	}
	return marker, true
}

func (e *Engine) syncSession() (spec.Marker, bool) {
	marker, ok := e.marker()
	if !ok {
		e.captureBaseTools()
		return spec.Marker{}, false
	}
	if live, ok := e.LiveMarker(); ok {
		e.activateStage(live)
		return live, true
	}
	e.releaseStage(marker)
	return spec.Marker{}, false
}

func (e *Engine) captureBaseTools() {
	e.mu.Lock()
	captured := e.baseTools != nil
	e.mu.Unlock()
	if captured {
		return
	}
	active := e.host.Active()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.baseTools == nil {
		e.baseTools = active
	}
}

func (e *Engine) releaseStage(marker spec.Marker) {
	host := e.host
	host.SetStatus(workflow.StatusKey, workflow.StatusClosed(marker.ID))
	available := host.All()
	e.mu.Lock()
	base := e.baseTools
	e.mu.Unlock()
	if base == nil {
		base = available
	}
	next := uniqueTools(slices.Clone(base))
	next = slices.DeleteFunc(next, func(name string) bool {
		return name == ToolHandoff || name == ToolControl || !slices.Contains(available, name)
	})
	if !toolsEqual(next, host.Active()) {
		host.SetActive(next)
	}
}

func (e *Engine) activateStage(marker spec.Marker) {
	host := e.host
	host.SetStatus(workflow.StatusKey, workflow.StatusStage(marker.ID, e.flow.Label(marker.Stage)))
	active := host.Active()
	wanted := e.cfg.Tools(marker.Stage)
	if e.flow.Stages[marker.Stage].Builds {
		e.mu.Lock()
		base := e.baseTools
		e.mu.Unlock()
		if base == nil {
			base = host.All()
		}
		wanted = uniqueTools(append(slices.Clone(base), wanted...))
	}
	available := host.All()
	next := uniqueTools(wanted)
	next = slices.DeleteFunc(next, func(name string) bool { return !slices.Contains(available, name) })
	if !toolsEqual(next, active) {
		host.SetActive(next)
	}
}

func uniqueTools(names []string) []string {
	seen := make(map[string]bool, len(names))
	out := names[:0]
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func toolsEqual(next, active []string) bool {
	if len(next) != len(active) {
		return false
	}
	return !slices.ContainsFunc(next, func(name string) bool { return !slices.Contains(active, name) })
}

func (e *Engine) startStage(ctx context.Context, marker spec.Marker, carry workflow.State) (bool, error) {
	return e.openStage(ctx, marker, carry, e.host.Current())
}

func (e *Engine) openStage(ctx context.Context, marker spec.Marker, carry workflow.State, primary *spec.Current) (bool, error) {
	e.hooks.Opening(ctx, marker)
	if primary != nil && primary.ID == "" {
		// A run resumed without a session has no model yet to inherit: the
		// stage session picks one as any first session does.
		primary = nil
	}
	data, err := json.Marshal(spec.Marker{ID: marker.ID, Stage: marker.Stage, Workflow: e.workflow(), Primary: primary})
	if err != nil {
		return false, err
	}
	entries := []spec.Entry{{Type: workflow.MarkerType, Data: data}}
	// Only a replacement session for this stage inherits its evidence.
	if carry.SessionID != "" && carry.Stage == marker.Stage {
		for _, raw := range append(carry.Receipts, e.receipts(marker.ID)...) {
			entries = append(entries, spec.Entry{Type: workflow.WorkerReceiptType, Data: raw})
		}
	}
	carry.Receipts = nil
	session := spec.NewSessionSpec{
		Entries: entries,
		Setup: func(sessionID string) error {
			attempt, err := e.nextAttempt(marker.ID)
			if err != nil {
				return err
			}
			carry.SessionID, carry.Stage, carry.Attempt, carry.Workflow = sessionID, marker.Stage, attempt, e.workflow()
			return e.store.SaveState(marker.ID, carry)
		},
		Send: &spec.SendSpec{Text: BeginCommand, Opts: spec.SendOpts{ExpandTemplates: true}},
	}
	cancelled, err := e.host.NewSession(ctx, session)
	if err != nil || cancelled {
		// No new stage session means no turn to take over the loading indicator.
		e.endTransition()
	}
	return cancelled, err
}

// receipts are the worker receipts of run id in the session.
func (e *Engine) receipts(id string) []json.RawMessage {
	return slices.DeleteFunc(e.host.CustomEntries(workflow.WorkerReceiptType), func(raw json.RawMessage) bool {
		var receipt struct {
			RunID string `json:"runId"`
		}
		return json.Unmarshal(raw, &receipt) != nil || receipt.RunID != id
	})
}

func (e *Engine) nextAttempt(id string) (int, error) {
	saved, err := e.store.ReadState(id)
	if err != nil {
		if os.IsNotExist(err) {
			return 1, nil
		}
		return 0, err
	}
	return saved.Attempt + 1, nil
}

func (e *Engine) presetFor(cur *spec.Current) spec.Preset {
	if cur == nil {
		return e.models().PresetFor("", "")
	}
	return e.models().PresetFor(cur.Provider, cur.ID)
}

func (e *Engine) currentPreset() spec.Preset { return e.presetFor(e.host.Current()) }

func (e *Engine) stagePreset(marker spec.Marker) spec.Preset {
	if marker.Primary != nil {
		return e.presetFor(marker.Primary)
	}
	return e.currentPreset()
}

// kickoffExtra is the preset's stage notes plus a pointer to the persistent
// memory the session already carries in its system prompt. The pointer is one
// line: the block itself must not be duplicated into every stage kickoff.
func (e *Engine) kickoffExtra(cur *spec.Current) []string {
	extra := slices.Clone(e.presetFor(cur).KickoffExtra)
	if line := e.memoryKickoffLine(); line != "" {
		extra = append(extra, line)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.overNote != "" {
		extra = append(extra, e.overNote)
	}
	return extra
}

// memoryKickoffLine summarizes the curated rules of both scopes for the kickoff.
func (e *Engine) memoryKickoffLine() string {
	store := e.cfg.Memory
	if store == nil {
		return ""
	}
	snap, err := store.Snapshot()
	if err != nil {
		return ""
	}
	rules := slices.Concat(snap.UserRules, snap.RepoRules)
	if len(rules) == 0 {
		return ""
	}
	names := make([]string, 0, 4)
	for _, rule := range rules {
		if len(names) == 4 {
			break
		}
		names = append(names, rule.Name)
	}
	return fmt.Sprintf(workflow.KickoffMemoryFmt, len(rules), strings.Join(names, ", "))
}
