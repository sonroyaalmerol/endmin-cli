package telemetry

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

	"github.com/sonroyaalmerol/endmin-cli/core/internal/policy"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

type Recorder interface {
	RecordEvent(ctx context.Context, rec metrics.HarnessEvent)
	RecordToolCall(ctx context.Context, rec metrics.ToolRecord)
	RecordRunInfo(ctx context.Context, rec metrics.RunInfo)
}

type Host interface {
	SessionID() string
	StageMarker() (spec.Marker, bool)
	Cwd() string
	DriverContext() context.Context
	WorkflowType() string
	DesiredModel() string
	Registry() *agent.BackendRegistry
	APISession() bool
	Recorder() Recorder
	BridgeTools() policy.Tools
}

type Insights struct {
	host      Host
	native    nativeCalls
	infoNoted sync.Map
	infoOnce  sync.Once
	info      metrics.RunInfo
}

func NewInsights(host Host) *Insights {
	return &Insights{host: host}
}

func (i *Insights) LiveScope() metrics.CallScope {
	scope := metrics.CallScope{SessionID: i.host.SessionID()}
	if marker, ok := i.host.StageMarker(); ok {
		scope.RunID = marker.ID
		if workflow.ValidStage(marker.Stage) {
			scope.Stage = workflow.Stages[marker.Stage].Name
		}
	}
	return scope
}

func (i *Insights) MetricsCtx(ctx context.Context) context.Context {
	scope := i.LiveScope()
	i.noteRunInfo(scope)
	return metrics.WithLiveScope(ctx, i.LiveScope)
}

func (i *Insights) Model() (string, string) {
	return i.ModelRef(i.host.DesiredModel())
}

func (i *Insights) ModelRef(model string) (string, string) {
	if reg := i.host.Registry(); reg != nil {
		if _, ref, err := reg.Resolve(model); err == nil {
			return ref.Provider, ref.ID
		}
	}
	return metrics.SplitModelRef(model)
}

func (i *Insights) RecordEvent(kind, subject, detail string) {
	provider, model := i.Model()
	i.host.Recorder().RecordEvent(i.MetricsCtx(i.host.DriverContext()), metrics.HarnessEvent{
		Kind: kind, Subject: subject, Provider: provider, Model: model, Detail: detail,
	})
}

func (i *Insights) RecordRunFinished(runID, outcome string) {
	provider, model := i.Model()
	ctx := metrics.WithScope(i.MetricsCtx(i.host.DriverContext()), metrics.CallScope{RunID: runID})
	i.host.Recorder().RecordEvent(ctx, metrics.HarnessEvent{Kind: metrics.EventRunFinished, Subject: outcome, Provider: provider, Model: model})
}

func (i *Insights) RecordTool(name string, args []byte, failed bool, started time.Time, resultBytes int) {
	provider, model := i.Model()
	status := metrics.ToolOK
	if failed {
		status = metrics.ToolError
	}
	i.host.Recorder().RecordToolCall(i.MetricsCtx(i.host.DriverContext()), metrics.ToolRecord{
		Name: name, Status: status, Duration: time.Since(started), ResultBytes: int64(resultBytes),
		Provider: provider, Model: model, Skill: toolloop.SkillOf(name, args),
		Input: metrics.InputDigestBytes(args),
	})
}

func (i *Insights) RecordWorkflowEvent(data any) {
	switch d := data.(type) {
	case coding.OutputAcceptedData:
		i.RecordEvent(metrics.EventHandoffAccepted, d.Outcome, "")
	case coding.OutputRejectedData:
		i.RecordEvent(metrics.EventHandoffRejected, "", strings.Join(d.Violations, "; "))
	case coding.ReviewedData:
		i.RecordEvent(metrics.EventReview, metrics.ReviewSubject(d.Kind, d.Verdict), "")
		if d.Findings != "" {
			i.RecordEvent(metrics.EventFindings, metrics.ReviewSubject(d.Kind, d.Findings), "")
		}
	case coding.RecoveryData:
		i.RecordEvent(metrics.EventRecovery, d.Stage, "")
	case coding.CheckFinishedData:
		subject := metrics.CheckPassed
		if d.Passed == 0 || d.Unknown > 0 || d.Failed > 0 || d.New > 0 {
			subject = metrics.CheckFailed
		}
		kind := metrics.EventCheck
		if d.Baseline {
			kind = metrics.EventBaselineCheck
		}
		i.RecordEvent(kind, subject, "")
	case coding.ScopeDriftData:
		i.RecordEvent(metrics.EventScopeDrift, d.Mode, d.Reason)
	}
}

type nativeCalls struct {
	mu      sync.Mutex
	started map[string]time.Time
}

const maxNativeCalls = 256

func (i *Insights) ObserveNativeCall(event agent.Event) {
	if event.Type != agent.EventToolCall && event.Type != agent.EventToolCallUpdate {
		return
	}
	call, ok := event.Data.(acp.ToolCallUpdate)
	if !ok || call.ToolCallID == "" || call.Kind == acp.ToolKindThink {
		return
	}
	if _, bridge := policy.BridgeCall(call, i.host.BridgeTools()); bridge || i.host.APISession() {
		return
	}
	n := &i.native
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
	name, _ := policy.CanonicalCall(call)
	size := len(call.RawOutput)
	for _, c := range call.Content {
		if c.Content != nil {
			size += len(c.Content.Text)
		}
	}
	i.RecordTool(cmp.Or(name, call.Title, string(call.Kind)), call.RawInput, call.Status == acp.ToolStatusFailed, started, size)
}

func (i *Insights) RecordTurnEnd(event agent.Event) {
	end, ok := event.Data.(agent.TurnEnd)
	if !ok || end.StopReason == "" {
		return
	}
	i.RecordEvent(metrics.EventTurnEnd, string(end.StopReason), "")
}

func (i *Insights) noteRunInfo(scope metrics.CallScope) {
	for _, unit := range []metrics.CallScope{{RunID: scope.RunID}, {SessionID: scope.SessionID}} {
		key := unit.RunID + "|" + unit.SessionID
		if key == "|" {
			continue
		}
		if _, loaded := i.infoNoted.LoadOrStore(key, true); loaded {
			continue
		}
		ctx := metrics.WithScope(context.WithoutCancel(i.host.DriverContext()), unit)
		i.host.Recorder().RecordRunInfo(ctx, i.runInfo())
	}
}

func (i *Insights) runInfo() metrics.RunInfo {
	i.infoOnce.Do(func() {
		i.info = metrics.RunInfo{
			OS:        runtime.GOOS,
			Arch:      runtime.GOARCH,
			Shell:     filepath.Base(os.Getenv("SHELL")),
			Version:   buildVersion(),
			Project:   i.host.Cwd(),
			Languages: detectLanguages(i.host.Cwd()),
		}
	})
	runMetadata := i.info
	runMetadata.Workflow = i.host.WorkflowType()
	return runMetadata
}

func buildVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.Main.Version
	}
	return ""
}

const (
	maxLanguageFiles = 20000
	maxLanguages     = 3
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
