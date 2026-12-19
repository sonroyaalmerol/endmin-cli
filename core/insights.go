package core

import (
	"cmp"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// The host records, beside the model calls, what the harness sees of the
// model's work: each tool call with the model that made it, and what the
// workflow said of it. metrics.BuildInsights reads them back across runs.

// liveScope is the run and stage the session works in at this moment.
func (h *Host) liveScope() metrics.CallScope {
	scope := metrics.CallScope{SessionID: h.SessionID()}
	if marker, ok := h.StageMarker(); ok {
		scope.RunID = marker.ID
		if workflow.ValidStage(marker.Stage) {
			scope.Stage = workflow.Stages[marker.Stage].Name
		}
	}
	return scope
}

// metricsCtx scopes ctx to the session, reading its run and stage at each
// record, and notes the session's environment the first time.
func (h *Host) metricsCtx(ctx context.Context) context.Context {
	scope := h.liveScope()
	h.noteRunInfo(scope)
	return metrics.WithLiveScope(ctx, h.liveScope)
}

func (h *Host) model() (string, string) {
	return h.modelRef(h.sess.desiredModel())
}

// modelRef names a model by its provider and id as the registry resolves it,
// so a bare agy id is filed under antigravity as an API model is under its
// provider.
func (h *Host) modelRef(model string) (string, string) {
	if reg := h.opts.Registry; reg != nil {
		if _, ref, err := reg.Resolve(model); err == nil {
			return ref.Provider, ref.ID
		}
	}
	return metrics.SplitModelRef(model)
}

// recordEvent records what the harness observed of the session model's work.
func (h *Host) recordEvent(kind, subject, detail string) {
	provider, model := h.model()
	h.metrics.RecordEvent(h.metricsCtx(h.driverCtx), metrics.HarnessEvent{
		Kind: kind, Subject: subject, Provider: provider, Model: model, Detail: detail,
	})
}

// recordTool records one tool call of the session's model.
func (h *Host) recordTool(name string, args []byte, failed bool, started time.Time, resultBytes int) {
	provider, model := h.model()
	status := metrics.ToolOK
	if failed {
		status = metrics.ToolError
	}
	h.metrics.RecordToolCall(h.metricsCtx(h.driverCtx), metrics.ToolRecord{
		Name: name, Status: status, Duration: time.Since(started), ResultBytes: int64(resultBytes),
		Provider: provider, Model: model, Skill: toolloop.SkillOf(name, args),
	})
}

// recordWorkflowEvent turns what the workflow type says of a stage into the
// events that rate the model that worked it.
func (h *Host) recordWorkflowEvent(data any) {
	switch d := data.(type) {
	case coding.OutputAcceptedData:
		h.recordEvent(metrics.EventHandoffAccepted, d.Outcome, "")
	case coding.OutputRejectedData:
		h.recordEvent(metrics.EventHandoffRejected, "", strings.Join(d.Violations, "; "))
	case coding.VerdictData:
		h.recordEvent(metrics.EventVerdict, d.Verdict, d.Reason)
	case coding.CheckFinishedData:
		subject := metrics.CheckPassed
		if d.Failed > 0 || d.New > 0 {
			subject = metrics.CheckFailed
		}
		h.recordEvent(metrics.EventCheck, subject, "")
	case coding.ScopeDriftData:
		h.recordEvent(metrics.EventScopeDrift, d.Mode, d.Reason)
	}
}

// nativeCalls times the agent's own tool calls, which never pass the bridge,
// from their first update to their last.
type nativeCalls struct {
	mu      sync.Mutex
	started map[string]time.Time
}

// maxNativeCalls bounds the calls timed at once; a call whose end never came
// is forgotten with the rest.
const maxNativeCalls = 256

// observeNativeCall records a tool call of an agent process, such as Claude
// Code's own Bash, once it ends. API sessions record theirs themselves, and
// the bridge records the calls made to it.
func (h *Host) observeNativeCall(event agent.Event) {
	if event.Type != agent.EventToolCall && event.Type != agent.EventToolCallUpdate {
		return
	}
	call, ok := event.Data.(acp.ToolCallUpdate)
	if !ok || call.ToolCallID == "" || call.Kind == acp.ToolKindThink {
		return
	}
	if _, bridge := bridgeCall(call); bridge || h.apiSession() {
		return
	}
	n := &h.native
	n.mu.Lock()
	if n.started == nil || len(n.started) >= maxNativeCalls {
		n.started = map[string]time.Time{}
	}
	started, seen := n.started[call.ToolCallID]
	if !seen {
		started = time.Now()
		n.started[call.ToolCallID] = started
	}
	done := call.Status == acp.ToolStatusCompleted || call.Status == acp.ToolStatusFailed
	if done {
		delete(n.started, call.ToolCallID)
	}
	n.mu.Unlock()
	if !done {
		return
	}
	name, _ := canonicalCall(call)
	size := len(call.RawOutput)
	for _, c := range call.Content {
		if c.Content != nil {
			size += len(c.Content.Text)
		}
	}
	h.recordTool(cmp.Or(name, call.Title, string(call.Kind)), call.RawInput, call.Status == acp.ToolStatusFailed, started, size)
}

// recordTurnEnd records why a turn of the session's model ended.
func (h *Host) recordTurnEnd(event agent.Event) {
	end, ok := event.Data.(agent.TurnEnd)
	if !ok || end.StopReason == "" {
		return
	}
	h.recordEvent(metrics.EventTurnEnd, string(end.StopReason), "")
}

// noteRunInfo records the environment once for each run and session.
func (h *Host) noteRunInfo(scope metrics.CallScope) {
	for _, unit := range []metrics.CallScope{{RunID: scope.RunID}, {SessionID: scope.SessionID}} {
		key := unit.RunID + "|" + unit.SessionID
		if key == "|" {
			continue
		}
		if _, loaded := h.infoNoted.LoadOrStore(key, true); loaded {
			continue
		}
		ctx := metrics.WithScope(context.WithoutCancel(h.driverCtx), unit)
		h.metrics.RecordRunInfo(ctx, h.runInfo())
	}
}

func (h *Host) runInfo() metrics.RunInfo {
	h.infoOnce.Do(func() {
		h.info = metrics.RunInfo{
			OS:        runtime.GOOS,
			Arch:      runtime.GOARCH,
			Shell:     filepath.Base(os.Getenv("SHELL")),
			Version:   buildVersion(),
			Project:   h.Cwd(),
			Languages: detectLanguages(h.Cwd()),
		}
	})
	runMetadata := h.info
	runMetadata.Workflow = h.driver.TypeName()
	return runMetadata
}

func buildVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.Main.Version
	}
	return ""
}

// Language detection counts the files of the workspace by extension, so runs
// can be compared by the languages they work in.
const (
	maxLanguageFiles = 20000
	maxLanguages     = 3
	// minLanguageShare is the share of the counted files a language needs.
	minLanguageShare = 0.05
)

var languageExts = map[string]string{
	".go": "Go", ".rs": "Rust", ".zig": "Zig", ".c": "C", ".h": "C", ".cc": "C++", ".cpp": "C++", ".hpp": "C++",
	".py": "Python", ".rb": "Ruby", ".php": "PHP", ".java": "Java", ".kt": "Kotlin", ".scala": "Scala",
	".swift": "Swift", ".m": "Objective-C", ".cs": "C#", ".fs": "F#", ".js": "JavaScript", ".jsx": "JavaScript",
	".mjs": "JavaScript", ".ts": "TypeScript", ".tsx": "TypeScript", ".vue": "Vue", ".svelte": "Svelte",
	".dart": "Dart", ".lua": "Lua", ".ex": "Elixir", ".exs": "Elixir", ".erl": "Erlang", ".hs": "Haskell",
	".ml": "OCaml", ".clj": "Clojure", ".sh": "Shell", ".bash": "Shell", ".zsh": "Shell", ".ps1": "PowerShell",
	".sql": "SQL", ".tf": "Terraform", ".nix": "Nix", ".r": "R", ".jl": "Julia",
}

var skipDirs = map[string]bool{"node_modules": true, "vendor": true, "dist": true, "build": true, "target": true, "third_party": true}

func detectLanguages(root string) []string {
	if root == "" {
		return nil
	}
	counts := map[string]int{}
	total, seen := 0, 0
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || skipDirs[d.Name()]) {
				return filepath.SkipDir
			}
			return nil
		}
		if seen++; seen > maxLanguageFiles {
			return filepath.SkipAll
		}
		if lang, ok := languageExts[strings.ToLower(filepath.Ext(d.Name()))]; ok {
			counts[lang]++
			total++
		}
		return nil
	})
	if walkErr != nil {
		return nil
	}
	langs := make([]string, 0, len(counts))
	for lang, n := range counts {
		if float64(n) >= minLanguageShare*float64(total) {
			langs = append(langs, lang)
		}
	}
	slices.SortFunc(langs, func(a, b string) int { return cmp.Or(cmp.Compare(counts[b], counts[a]), cmp.Compare(a, b)) })
	return langs[:min(len(langs), maxLanguages)]
}
