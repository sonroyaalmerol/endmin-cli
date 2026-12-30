package coding

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/access"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
	codegraphtools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/approved"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/commit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/implement"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/inspect"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/kept"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/rules"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/scope"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/vfs"
)

const (
	ToolGetSymbols     = codegraphtools.GetSymbolsTool
	ToolCodeSymbols    = codegraphtools.CodeSymbolsTool
	ToolCodeDefinition = codegraphtools.CodeDefinitionTool
	ToolCodeCallers    = codegraphtools.CodeCallersTool
	ToolCodeCallees    = codegraphtools.CodeCalleesTool
	ToolCodeImpact     = codegraphtools.CodeImpactTool
	ToolCodeDependency = codegraphtools.CodeDependencyTool

	ToolCodeReferences      = codegraphtools.CodeReferencesTool
	ToolCodeImplementations = codegraphtools.CodeImplementationsTool
	ToolCodeDiagnostics     = codegraphtools.CodeDiagnosticsTool
	ToolCodeRename          = codegraphtools.CodeRenameTool

	ToolGetSymbolsLabel     = codegraphtools.GetSymbolsLabel
	ToolCodeSymbolsLabel    = codegraphtools.CodeSymbolsLabel
	ToolCodeDefinitionLabel = codegraphtools.CodeDefinitionLabel
	ToolCodeCallersLabel    = codegraphtools.CodeCallersLabel
	ToolCodeCalleesLabel    = codegraphtools.CodeCalleesLabel
	ToolCodeImpactLabel     = codegraphtools.CodeImpactLabel

	ErrCodeNoStage = codegraphtools.ErrCodeNoStage
	ErrCodeQuery   = codegraphtools.ErrCodeQuery
	ErrCodeSymbol  = codegraphtools.ErrCodeSymbol
	ErrCodeImpact  = codegraphtools.ErrCodeImpact
	ErrCodeDiff    = codegraphtools.ErrCodeDiff
	ErrCodeMissing = codegraphtools.ErrCodeMissing
)

var codeTools = append(codegraphtools.Names(), codegraphtools.SemanticNames()...)

const (
	CommitSetting = commit.SettingKey

	commitHeading     = commit.Heading
	baselineFailedFmt = kept.BaselineFailedFmt
	unplannedNote     = kept.UnplannedNote
	checkedFailedFmt  = "Could not keep what the check saw, so changes since it will be compared with an earlier state: %v"
)

type Striker = kept.Striker

func (e *Engine) semanticTool(ctx context.Context, tool string, raw json.RawMessage) (adapter.ToolResult, error) {
	cwd, err := e.codeCwd()
	if err != nil {
		return adapter.ToolResult{}, err
	}
	return inspect.SemanticTool(ctx, e.semantic, tool, cwd, e.host.AddDirs(), e.codeGraphOptions(), raw)
}

type ImplementWorker = implement.Worker

func NewImplementWorker(deps Deps) *ImplementWorker {
	deps = deps.withDefaults()
	w := implement.NewWorker(implement.WorkerDeps{Host: deps.Host, Runner: deps.Runner, Store: deps.Store, Config: deps.Config, Monitor: deps.Monitor, Memory: deps.Memory, Rules: deps.rules, Client: deps.client, Runnable: deps.runnable, Mount: deps.mount})
	w.SemanticTools = semanticTools(codegraphtools.Semantic{})
	return w
}

func semanticTools(semantic codegraphtools.Semantic) func(string, []string) []toolloop.Tool {
	return func(cwd string, addDirs []string) []toolloop.Tool {
		return inspect.LoopTools(semantic, cwd, addDirs)
	}
}

type skipLedger = implement.SkipLedger

var (
	newSkipLedger       = implement.NewSkipLedger
	implementerTools    = implement.LoopTools
	workerMemoryBlock   = implement.MemoryBlock
	WriteWorkerArtifact = implement.WriteWorkerArtifact
)

const (
	detailArtifactKey   = implement.DetailArtifact
	detailUnsubmitted   = implement.DetailUnsubmitted
	detailRecentTools   = implement.DetailRecentTools
	detailPartialReport = implement.DetailPartialReport
)

func RunImplementer(ctx context.Context, runner adapter.Runner, cfg WorkerConfig, client *llm.Client, in ImplementInput) (ImplementResult, error) {
	if in.Tools == nil {
		in.Tools = implementerTools(in.Cwd, in.Memory, cfg.Env)
	}
	if in.Review == nil {
		in.Review = rules.Review
	}
	return implement.RunImplementer(ctx, runner, cfg, client, in)
}

func (w *DiscoverWorker) memoryBlock(paths []string) string {
	return workerMemoryBlock(w.deps.Memory, paths)
}

func (e *Engine) codeGraphOptions() codegraph.Options {
	return codegraph.Options{Precise: e.cfg.ModelConfig().EvidenceConfig().Precise, Env: e.cfg.Env}
}

func (e *Engine) codeCwd() (string, error) {
	marker, ok := e.LiveMarker()
	return inspect.CodeCwd(e.store, marker.ID, ok)
}

func (e *Engine) codeTool(ctx context.Context, tool string, raw json.RawMessage) (adapter.ToolResult, error) {
	cwd, err := e.codeCwd()
	if err != nil {
		return adapter.ToolResult{}, err
	}
	return inspect.CodeTool(ctx, tool, cwd, e.codeGraphOptions(), raw)
}

func (e *Engine) pendingDiff(ctx context.Context, cwd string) (string, error) {
	return codegraphtools.PendingDiff(ctx, cwd)
}

func GetSymbols(ctx context.Context, cwd string, opts codegraph.Options, args json.RawMessage) (string, error) {
	return codegraphtools.GetSymbols(ctx, cwd, opts, args)
}

func (e *Engine) runCwd(id string) (string, error) { return inspect.RunCwd(e.store, id) }

func (e *Engine) changedOrTouched(ctx context.Context, run string) ([]string, error) {
	read := func() ([]string, error) { return e.runFiles(ctx, run) }
	if e.baseline(run) == nil {
		read = func() ([]string, error) { return e.keeper().ChangedFiles(ctx) }
	}
	files, err := read()
	if err != nil {
		return nil, err
	}
	return mergeSorted(files, slices.Collect(maps.Keys(e.touched(run)))), nil
}

func (e *Engine) lookAt(ctx context.Context, run string) (approved.Versions, error) {
	files, err := e.changedOrTouched(ctx, run)
	if err != nil {
		return nil, err
	}
	return approved.Read(e.host.Cwd(), files)
}

func (e *Engine) workflowDelta(ctx context.Context, raw json.RawMessage) (adapter.ToolResult, error) {
	return inspect.Delta{
		Store:        e.store,
		Cwd:          e.host.Cwd(),
		Kept:         e.keeper(),
		GraphOptions: e.codeGraphOptions(),
		LiveRun: func() (string, bool) {
			marker, live := e.LiveMarker()
			return marker.ID, live
		},
		NoStage:   ErrNoActiveStage,
		Changed:   e.changedOrTouched,
		FilesDiff: e.filesDiff,
		Checks:    e.evidence.Verification,
	}.Run(ctx, raw)
}

func (e *Engine) keeper() kept.Keeper { return kept.Keeper{Host: e.host, Store: e.store} }

func (e *Engine) Changed(ctx context.Context, ev adapter.ToolCallEvent, files []string) ([]string, string) {
	marker, gated := e.GatedMarker()
	if !gated || len(files) == 0 || stageAccess.Leaves(access.Call{Stage: marker.Stage, Tool: ev.ToolName, Input: ev.Input}) {
		return nil, ""
	}
	return e.keeper().PutBack(ctx, e.cfg.Strike, scope.CallEntry(ev), files)
}

func (e *Engine) checkPlanned(ctx context.Context, run string) string {
	return e.keeper().CheckPlanned(ctx, e.cfg.Strike, run)
}

func (e *Engine) recordBaseline(ctx context.Context, run string) error {
	return e.keeper().RecordBaseline(ctx, run)
}

func (e *Engine) beginRun(ctx context.Context, run string) error {
	return e.keeper().BeginRun(ctx, run)
}

func (e *Engine) watchPass(ctx context.Context, run string) kept.Pass {
	return e.keeper().Watch(ctx, run)
}

func (e *Engine) touched(run string) map[string]bool { return e.keeper().Touched(run) }

func (e *Engine) baseline(run string) map[string]string { return e.keeper().Baseline(run) }

func (e *Engine) unexplained(marker spec.Marker, outcome workflow.Outcome, markdown string) string {
	return e.keeper().Unexplained(marker, outcome, markdown)
}

func (e *Engine) inRepository(ctx context.Context) bool { return e.committer().InRepository(ctx) }

func (e *Engine) unplanned(run string) []string { return e.keeper().Unplanned(run) }

func section(markdown, heading string) string { return kept.Section(markdown, heading) }

func (e *Engine) committer() commit.Committer {
	return commit.Committer{Host: e.host, Store: e.store, Env: e.cfg.Env, Setting: e.cfg.Setting, Kept: e.keeper(), Unslop: e.unslop}
}

func (e *Engine) commitProblem(ctx context.Context, marker spec.Marker, outcome workflow.Outcome, markdown string) (problem, note string) {
	return e.committer().Problem(ctx, marker, outcome, markdown)
}

func (e *Engine) commitRun(ctx context.Context, marker spec.Marker) { e.committer().Run(ctx, marker) }

func (e *Engine) runFiles(ctx context.Context, run string) ([]string, error) {
	return e.committer().RunFiles(ctx, run)
}

func (e *Engine) ownFiles(ctx context.Context, run string) ([]string, error) {
	return e.committer().OwnFiles(ctx, run)
}

func (e *Engine) builtLeft(ctx context.Context, changed []string) string {
	return e.committer().BuiltLeft(ctx, changed)
}

func (e *Engine) smallChange(ctx context.Context, run string) (int, bool) {
	return e.committer().SmallChange(ctx, run)
}

func (e *Engine) nativeVirtualProblem(marker spec.Marker, tool, path string) string {
	return vfs.NativeProblem(e.store, e.host.Cwd(), marker, tool, path)
}

func (e *Engine) RunFiles() (string, fs.FS) {
	marker, ok := e.LiveMarker()
	if !ok || e.store.FS == nil {
		return "", nil
	}
	return e.store.Workspace(), vfs.StageFiles{Store: e.store, Marker: marker}
}

func (e *Engine) files() vfs.StoreFiles { return vfs.StoreFiles{Store: e.store} }

func (e *Engine) ContainsVirtual(path string) bool { return vfs.Contains(e.store, path) }

func (e *Engine) ReadVirtual(path string) ([]byte, error) {
	marker, ok := e.LiveMarker()
	if !ok {
		return nil, errors.New(ErrNoActiveStage)
	}
	return vfs.Read(e.store, e.host.Cwd(), marker, path)
}
