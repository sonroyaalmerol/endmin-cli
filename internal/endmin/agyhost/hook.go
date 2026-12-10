package agyhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

type HookDeps struct {
	Getenv func(string) string
	Home   string
	Runner worker.Runner
}

type stageStatus int

const (
	stageNone stageStatus = iota
	stageStoreError
	stageLive
)

type hookStage struct {
	status stageStatus
	marker ports.Marker
	state  workflow.State
	file   sessionFile
	path   string
	root   string
	reason string
}

type fileEntries []ports.Entry

func (e fileEntries) CustomEntries(customType string) []json.RawMessage {
	var out []json.RawMessage
	for _, entry := range e {
		if entry.Type == customType {
			out = append(out, entry.Data)
		}
	}
	return out
}

type hookRun struct {
	deps     HookDeps
	stateDir string
	stderr   io.Writer
	store    workflow.Store
	storeErr error
}

func RunHook(ctx context.Context, event string, stdin io.Reader, stdout, stderr io.Writer, deps HookDeps) int {
	if ctx == nil {
		return 1
	}
	name, known := hookEvent(event)
	run := hookRun{deps: deps.withDefaults(), stderr: stderr}
	run.stateDir = StateDir(run.deps.Getenv, run.deps.Home)
	if run.stateDir != "" {
		store, err := workflow.Open(run.stateDir)
		if err != nil {
			run.storeErr = err
		} else {
			run.store = store
			defer run.closeStore()
		}
	}
	if !known {
		run.log(fmt.Sprintf(HookUnknownEventFmt, event, EventPreToolUse, EventSessionStart, EventStop))
		return 0
	}
	data, err := readHookPayload(stdin)
	if err != nil {
		run.log(fmt.Sprintf(HookReadFmt, name, err))
		return 0
	}
	payload, err := parseHookPayload(data)
	if err != nil {
		run.log(fmt.Sprintf(HookPayloadFmt, name, err))
		return 0
	}
	switch name {
	case EventPreToolUse:
		return run.preToolUse(ctx, payload, stdout)
	case EventSessionStart:
		return run.sessionStart(ctx, payload, stdout)
	default:
		return run.stop(ctx, payload, stdout)
	}
}

func (d HookDeps) withDefaults() HookDeps {
	if d.Getenv == nil {
		d.Getenv = os.Getenv
	}
	if d.Home == "" {
		if home, err := os.UserHomeDir(); err == nil {
			d.Home = home
		}
	}
	if d.Runner == nil {
		d.Runner = worker.ExecRunner{}
	}
	return d
}

func (r hookRun) closeStore() {
	if err := r.store.Close(); err != nil {
		r.log(fmt.Sprintf(HookStoreCloseFmt, err))
	}
}

func (r hookRun) log(msg string) {
	if r.stderr != nil {
		if _, err := fmt.Fprintf(r.stderr, HookLogFmt, msg); err != nil {
			return
		}
	}
}

func (r hookRun) loadStage(ctx context.Context, payload hookPayload) hookStage {
	if r.stateDir == "" {
		r.log(fmt.Sprintf(HookNoStateDirFmt, ErrNoStateDir))
		return hookStage{}
	}
	if r.storeErr != nil {
		reason := fmt.Sprintf(HookStoreOpenFmt, r.stateDir, r.storeErr)
		r.log(reason)
		return hookStage{status: stageStoreError, reason: reason}
	}
	root, err := RepoRoot(ctx, payload.Workspace, r.deps.Runner)
	if err != nil {
		r.log(fmt.Sprintf(RepoRootUnavailableFmt, err, payload.Workspace))
		if root == "" {
			root = payload.Workspace
		}
	}
	path := sessionPath(r.stateDir, root)
	st, found, err := loadSessionFile(path)
	if err != nil {
		r.log(fmt.Sprintf(HookSessionFileFmt, path, err))
		return hookStage{}
	}
	if !found {
		return hookStage{}
	}
	marker, ok := workflow.StageMarker(fileEntries(st.Entries))
	if !ok {
		return hookStage{}
	}
	saved, err := r.store.AssertActive(marker, st.SessionID)
	if err != nil {
		if errors.Is(err, workflow.ErrStageClosed) {
			return hookStage{}
		}
		return hookStage{status: stageStoreError, marker: marker, reason: fmt.Sprintf(HookStoreDenyFmt, marker.ID, err, path)}
	}
	return hookStage{status: stageLive, marker: marker, state: saved, file: st, path: path, root: root}
}

func (r hookRun) options() Options {
	return Options{StateDir: r.stateDir, Home: r.deps.Home, Getenv: r.deps.Getenv, Runner: r.deps.Runner, Log: r.stderr}
}

func (r hookRun) preToolUse(ctx context.Context, payload hookPayload, stdout io.Writer) int {
	tool, input, ok := payload.toolCall()
	if !ok {
		r.log(fmt.Sprintf(HookNoToolFmt, EventPreToolUse))
		return 0
	}
	if _, own := ownTool(tool); own {
		return 0
	}
	stage := r.loadStage(ctx, payload)
	switch stage.status {
	case stageNone:
		return 0
	case stageStoreError:
		return r.deny(stdout, stage.reason)
	}
	host, err := newEngine(r.options(), stage.root)
	if err != nil {
		return r.deny(stdout, fmt.Sprintf(HookEngineDenyFmt, err, r.stateDir))
	}
	defer func() {
		if closeErr := host.Engine.Close(); closeErr != nil {
			r.log(fmt.Sprintf(HookStoreCloseFmt, closeErr))
		}
	}()
	block, _ := host.Engine.OnToolCall(ctx, engine.ToolCallEvent{ToolName: canonicalToolName(tool), Input: withToolPath(input)})
	if block != nil && block.Block {
		return r.deny(stdout, block.Reason)
	}
	return 0
}

func (r hookRun) deny(stdout io.Writer, reason string) int {
	if err := writeHookDecision(stdout, DecisionDeny, reason); err != nil {
		r.log(fmt.Sprintf(HookWriteFmt, DecisionDeny, err))
	}
	r.log(fmt.Sprintf(HookDenyLogFmt, reason))
	return 0
}

func (r hookRun) sessionStart(ctx context.Context, payload hookPayload, stdout io.Writer) int {
	stage := r.loadStage(ctx, payload)
	if stage.status != stageLive {
		return 0
	}
	if err := writeHookContext(stdout, fmt.Sprintf(HookContextFmt, workflow.Stages[stage.marker.Stage].Label, stage.marker.ID)); err != nil {
		r.log(fmt.Sprintf(HookWriteFmt, EventSessionStart, err))
	}
	return 0
}

func (r hookRun) stop(ctx context.Context, payload hookPayload, stdout io.Writer) int {
	stage := r.loadStage(ctx, payload)
	if stage.status != stageLive || stage.state.Outcome != "" || payload.Failed {
		return 0
	}
	sess := newSession(stage.path, stage.file, true, func() string { return stage.file.SessionID }, func(error) {})
	if sess.Nudges(stage.file.SessionID) >= workflow.MaxNudges {
		return 0
	}
	if _, err := sess.BumpNudge(stage.file.SessionID); err != nil {
		r.log(fmt.Sprintf(HookNudgeSaveFmt, stage.file.SessionID, err))
	}
	text := workflow.RepairText(stage.marker.Stage, r.store.ArtifactPath(stage.marker.ID, stage.marker.Stage))
	if err := writeHookDecision(stdout, DecisionContinue, text); err != nil {
		r.log(fmt.Sprintf(HookWriteFmt, DecisionContinue, err))
	}
	return 0
}
