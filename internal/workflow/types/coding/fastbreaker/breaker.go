package fastbreaker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

const (
	EventFastBreaker         = "fast_breaker"
	FastBookkeepingFailedFmt = "The fast path could not save its bookkeeping: %v"

	fastBaselineName     = "fast-baseline.json"
	fastWindowsName      = "fast-windows.json"
	fastStopName         = workflow.FastStopNote
	fastExcerptBytes     = 1500
	fastBriefBytes       = 1200
	fastReportBodyBytes  = 9000
	fastReportBytes      = 12000
	fastImplementReports = 3
	fastBaselineFiles    = 500
	fastTouchedCap       = 200
	fastWindowCap        = 500
	fastSnapshotFiles    = 2000
	fastFingerprintBytes = 4 << 20
	fastHashAlgo         = "sha256"

	fastHistoryName  = "fast-breaker-history.jsonl"
	fastHistoryLines = 200

	fastWindowEdit      = "edit"
	fastWindowShell     = "shell"
	fastWindowImplement = "implement"
	fastWindowReadonly  = "readonly"
	fastWindowIdle      = "idle"

	fastAttribTool   = " (run: tool call)"
	fastAttribReport = " (run: implement report)"
	fastAttribNone   = " (unattributed: possibly an operator edit or a shell command)"
)

var fastWindowOrder = []string{fastWindowEdit, fastWindowShell, fastWindowImplement, fastWindowIdle, fastWindowReadonly}

type FastBreakerData struct {
	Stage        string `json:"stage"`
	Level        string `json:"level"`
	Reason       string `json:"reason"`
	Tokens       int64  `json:"tokens"`
	Context      int64  `json:"context"`
	Turns        int    `json:"turns"`
	Peak         int64  `json:"peakContext,omitempty"`
	YellowTokens int64  `json:"yellowTokens,omitempty"`
	RedTokens    int64  `json:"redTokens,omitempty"`
	YellowTurns  int    `json:"yellowTurns,omitempty"`
	RedTurns     int    `json:"redTurns,omitempty"`
	Target       string `json:"target,omitempty"`
	AutoTuned    bool   `json:"autoTuned,omitempty"`
	TuneSamples  int    `json:"tuneSamples,omitempty"`
	Scope
}

type fastBaseline struct {
	Ref                string            `json:"ref"`
	Untracked          []string          `json:"untracked,omitempty"`
	UntrackedHashes    map[string]string `json:"untrackedHashes,omitempty"`
	UntrackedTruncated bool              `json:"untrackedTruncated,omitempty"`
	HashAlgo           string            `json:"hashAlgo,omitempty"`
	CapturedAt         string            `json:"capturedAt,omitempty"`
}

type fastStatusEntry struct {
	code string
	path string
	orig string
}

type fastWindows struct {
	Fingerprints map[string]string   `json:"fingerprints,omitempty"`
	Stats        map[string]string   `json:"stats,omitempty"`
	Open         string              `json:"open,omitempty"`
	Changed      map[string][]string `json:"changed,omitempty"`
	Truncated    bool                `json:"truncated,omitempty"`
}

type fastSnapshotData struct {
	Fingerprints map[string]string
	Stats        map[string]string
	Truncated    bool
}

type fastAttributor struct {
	touched map[string]bool
	reports []string
	windows map[string][]string
}

type fastSample struct {
	prompt     int64
	completion int64
	window     int64
	context    bool
	turn       bool
}

type fastStep struct {
	block  *workflow.Block
	notify string
	event  *FastBreakerData
	trip   bool
	reason string
}

type Config struct {
	Store        workflow.Store
	AgentDir     string
	Env          []string
	ModelConfig  func() spec.ModelConfig
	Cwd          func() string
	Changes      func(tool string, input map[string]any) bool
	Emit         func(kind string, data any)
	Notify       func(level, msg string)
	LiveMarker   func() (spec.Marker, bool)
	Jump         func(marker spec.Marker, target int, brief *string) error
	SessionID    func() string
	Idle         func() bool
	Transition   func(active bool, label string)
	HandoffReady func(session string)
	TakeReady    func(session string) bool
	SendAuto     func()
	Control      func(tool string) bool
	Allowed      func(tool string) bool
	StageName    func(stage int) string
	GraphOptions func() codegraph.Options
	FailedChecks func(id string) int
	Findings     func(st workflow.State) int
}

type Breaker struct {
	cfg      Config
	windowMu sync.Mutex
}

func New(cfg Config) *Breaker {
	return &Breaker{cfg: cfg}
}

func (b *Breaker) OnUsage(ctx context.Context, marker spec.Marker, ev adapter.UsageEvent) {
	if marker.Stage != workflow.StageExecute {
		return
	}
	prompt := max(ev.PromptTokens, 0)
	completion := max(ev.CompletionTokens, 0)
	if prompt == 0 && completion == 0 {
		return
	}
	base := b.cfg.ModelConfig().FastBreakerConfig()
	if base.Mode == spec.GateOff {
		return
	}
	current, err := b.cfg.Store.ReadState(marker.ID)
	if err != nil || !current.Fast || current.FastTripped {
		return
	}
	b.step(ctx, marker, b.breakerConfig(current), b.observe(marker.ID, current), fastSample{prompt: prompt, completion: completion, window: ev.ContextWindow, context: true}, false)
}

func (b *Breaker) step(ctx context.Context, marker spec.Marker, cfg spec.FastBreaker, scope Scope, sample fastSample, steer bool) fastStep {
	var out fastStep
	st, err := b.cfg.Store.UpdateState(marker.ID, func(st *workflow.State) {
		if !st.Fast {
			return
		}
		target := fastReturnStage(*st, cfg)
		label := workflow.Stages[target].Label
		if st.FastTripped {
			if steer {
				out.block = fastStoppedBlock(*st, label, b.stopPath(marker.ID))
			}
			return
		}
		if sample.turn {
			st.FastTurns++
		}
		st.FastTokens += sample.prompt + sample.completion
		if sample.context {
			st.FastContext = sample.prompt
			st.PeakContext = max(st.PeakContext, sample.prompt)
		}
		if sample.window > 0 {
			st.FastWindow = sample.window
		}
		level, reason := pressure(*st, cfg, scope)
		details := b.details(marker, *st, cfg, scope, level.String(), reason)
		switch level {
		case workflow.FastRed:
			previous := st.FastReason
			st.FastReason = reason
			out.reason = reason
			if cfg.Mode == spec.FastEnforce {
				st.FastTripped = true
				out.trip = true
				details.Target = workflow.Stages[target].Name
				out.event = &details
				out.notify = fmt.Sprintf(workflow.NotifyFastBreakerFmt, reason, label)
				if steer {
					out.block = fastStoppedBlock(*st, label, b.stopPath(marker.ID))
				}
				return
			}
			if steer && !st.FastRedWarned {
				st.FastRedWarned = true
				out.block = &workflow.Block{Block: true, Reason: fmt.Sprintf(workflow.ErrFastWarnFmt, reason, label)}
			}
			if previous != reason {
				out.event = &details
				out.notify = fmt.Sprintf(workflow.NotifyFastWarnFmt, reason, label)
			}
		case workflow.FastYellow:
			if !st.FastYellow {
				st.FastYellow = true
				out.notify = fmt.Sprintf(workflow.NotifyFastYellowFmt, reason)
			}
			if steer && !st.FastWarned {
				st.FastWarned = true
				out.block = &workflow.Block{Block: true, Reason: fmt.Sprintf(workflow.ErrFastYellowFmt, reason)}
			}
		}
	})
	if err != nil {
		return fastStep{}
	}
	if out.notify != "" {
		b.cfg.Notify(spec.LevelWarning, out.notify)
	}
	if out.event != nil {
		b.cfg.Emit(EventFastBreaker, *out.event)
	}
	if !out.trip {
		return out
	}
	b.recordHistory(marker.ID, workflow.FastOutcomeTripped, st)
	target, _ := fastTarget(cfg)
	reportPath := b.WriteStopReport(ctx, marker, st, target, "", false)
	if reportPath == "" {
		reportPath = b.stopPath(marker.ID)
	}
	brief := fmt.Sprintf(workflow.FastStopBriefFmt, out.reason, reportPath)
	if err := b.cfg.Jump(marker, target, &brief); err != nil {
		return out
	}
	session := b.cfg.SessionID()
	b.cfg.Transition(true, workflow.Stages[target].Label)
	b.cfg.HandoffReady(session)
	if !steer && b.cfg.Idle() && b.cfg.TakeReady(session) {
		b.MarkSent(marker.ID)
		b.cfg.SendAuto()
	}
	return out
}

func (b *Breaker) Complete(marker spec.Marker, st workflow.State, outcome workflow.Outcome) {
	if !st.Fast || marker.Stage != workflow.StageExecute {
		return
	}
	switch outcome {
	case workflow.OutcomeDone:
		b.recordHistory(marker.ID, workflow.FastOutcomeComplete, st)
	case workflow.OutcomeBlocked:
		b.recordHistory(marker.ID, workflow.FastOutcomeBlocked, st)
	}
	reason := fmt.Sprintf("handoff accepted (%s)", outcome)
	b.cfg.Emit(EventFastBreaker, b.details(marker, st, b.breakerConfig(st), b.observe(marker.ID, st), "complete", reason))
}

func (b *Breaker) details(marker spec.Marker, st workflow.State, cfg spec.FastBreaker, scope Scope, level, reason string) FastBreakerData {
	yellowTokens, redTokens := workflow.FastThresholds(cfg, st.FastWindow)
	return FastBreakerData{
		Stage:        b.cfg.StageName(marker.Stage),
		Level:        level,
		Reason:       reason,
		Tokens:       st.FastTokens,
		Context:      st.FastContext,
		Turns:        st.FastTurns,
		Peak:         max(st.PeakContext, st.FastContext),
		YellowTokens: yellowTokens,
		RedTokens:    redTokens,
		YellowTurns:  cfg.YellowTurns,
		RedTurns:     cfg.RedTurns,
		AutoTuned:    st.FastTuneSamples > 0,
		TuneSamples:  st.FastTuneSamples,
		Scope:        scope,
	}
}

func (b *Breaker) breakerConfig(st workflow.State) spec.FastBreaker {
	cfg := b.cfg.ModelConfig().FastBreakerConfig()
	if st.FastYellowTokens > 0 {
		cfg.YellowTokens = int(st.FastYellowTokens)
	}
	if st.FastRedTokens > 0 {
		cfg.RedTokens = int(st.FastRedTokens)
	}
	if st.FastYellowTurns > 0 {
		cfg.YellowTurns = st.FastYellowTurns
	}
	if st.FastRedTurns > 0 {
		cfg.RedTurns = st.FastRedTurns
	}
	return cfg
}

func (b *Breaker) historyPath() string {
	return filepath.Join(b.cfg.Store.RunsDir(), fastHistoryName)
}

func (b *Breaker) TunedConfig() (spec.FastBreaker, int) {
	return workflow.TuneFastBreaker(b.cfg.ModelConfig().FastBreakerConfig(), b.cfg.ModelConfig().FastBreakerOverrides(), b.readHistory())
}

func (b *Breaker) readHistory() []workflow.FastHistoryEntry {
	data, err := b.cfg.Store.ReadFile(b.historyPath())
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) > fastHistoryLines {
		lines = lines[len(lines)-fastHistoryLines:]
	}
	out := make([]workflow.FastHistoryEntry, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry workflow.FastHistoryEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func (b *Breaker) recordHistory(id, outcome string, st workflow.State) {
	entry := workflow.FastHistoryEntry{
		Run:         id,
		Outcome:     outcome,
		PeakContext: max(st.PeakContext, st.FastContext),
		Window:      st.FastWindow,
		Turns:       st.FastTurns,
		Tokens:      st.FastTokens,
		At:          time.Now().UTC().Format(time.RFC3339Nano),
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return
	}
	if err := b.cfg.Store.AppendFile(b.historyPath(), append(data, '\n'), 0o600); err != nil {
		b.bookkeepingFailed(err)
	}
}

func (b *Breaker) MarkSent(id string) {
	st, err := b.cfg.Store.ReadState(id)
	if err != nil || !st.Fast || !st.FastTripped || st.FastSent {
		return
	}
	if _, err := b.cfg.Store.UpdateState(id, func(st *workflow.State) { st.FastSent = true }); err != nil {
		b.bookkeepingFailed(err)
	}
}

func (b *Breaker) bookkeepingFailed(err error) {
	b.cfg.Notify(spec.LevelWarning, fmt.Sprintf(FastBookkeepingFailedFmt, err))
}

func (b *Breaker) Block(ctx context.Context, marker spec.Marker, tool string, input map[string]any) *workflow.Block {
	if marker.Stage != workflow.StageExecute {
		return nil
	}
	cfg := b.cfg.ModelConfig().FastBreakerConfig()
	if cfg.Mode == spec.GateOff {
		return nil
	}
	current, err := b.cfg.Store.ReadState(marker.ID)
	if err != nil || !current.Fast {
		return nil
	}
	cfg = b.breakerConfig(current)
	b.recordTouched(marker, tool, input)
	b.windowStep(ctx, marker.ID, fastWindowClass(b, tool, input))
	if b.cfg.Control(tool) {
		return nil
	}
	if current.FastTripped {
		target := fastReturnStage(current, cfg)
		return fastStoppedBlock(current, workflow.Stages[target].Label, b.stopPath(marker.ID))
	}
	if b.cfg.Allowed(tool) {
		return nil
	}
	return b.step(ctx, marker, cfg, b.observe(marker.ID, current), fastSample{turn: true}, true).block
}

func (b *Breaker) ReturnLabel(st workflow.State) string {
	return workflow.Stages[fastReturnStage(st, b.breakerConfig(st))].Label
}

func fastReturnStage(st workflow.State, cfg spec.FastBreaker) int {
	if st.Jump != nil && workflow.ValidStage(*st.Jump) {
		return *st.Jump
	}
	target, _ := fastTarget(cfg)
	return target
}

func fastTarget(cfg spec.FastBreaker) (int, string) {
	target := workflow.StageDesign
	if cfg.RedStage == spec.FastStagePlan {
		target = workflow.StagePlan
	}
	return target, workflow.Stages[target].Label
}

func fastStoppedBlock(st workflow.State, label, reportPath string) *workflow.Block {
	reason := st.FastReason
	if reason == "" {
		reason = "the fast path is over its limits"
	}
	return &workflow.Block{Block: true, Reason: fmt.Sprintf(workflow.ErrFastBreakerFmt, reason, label, reportPath)}
}

func (b *Breaker) stopPath(id string) string {
	return filepath.Join(b.cfg.Store.RunDir(id), fastStopName)
}

func (b *Breaker) baselinePath(id string) string {
	return filepath.Join(b.cfg.Store.RunDir(id), fastBaselineName)
}

func (b *Breaker) CaptureBaseline(ctx context.Context, id string) {
	cwd := b.cfg.Cwd()
	repo, err := snapshots.Open(ctx, b.cfg.AgentDir, cwd, b.cfg.Env)
	if err != nil {
		return
	}
	ref, err := repo.Mark(ctx)
	if err != nil || ref == "" {
		return
	}
	baseline := fastBaseline{Ref: ref, HashAlgo: fastHashAlgo, CapturedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if status, err := b.status(ctx, cwd); err == nil {
		baseline.Untracked = fastUntrackedPaths(status)
	}
	if paths := baseline.Untracked; len(paths) > 0 {
		if len(paths) > fastBaselineFiles {
			paths = paths[:fastBaselineFiles]
			baseline.UntrackedTruncated = true
		}
		baseline.UntrackedHashes = fastHashFiles(cwd, paths)
	}
	data, err := json.Marshal(baseline)
	if err != nil {
		return
	}
	if err := b.cfg.Store.WriteFile(b.baselinePath(id), append(data, '\n'), 0o600); err != nil {
		return
	}
	b.windowInit(ctx, id, cwd)
}

func (b *Breaker) status(ctx context.Context, cwd string) ([]fastStatusEntry, error) {
	status, err := git.Open(cwd, git.WithEnv(b.cfg.Env)).Status(ctx)
	if err != nil {
		return nil, err
	}
	entries := make([]fastStatusEntry, len(status))
	for i, entry := range status {
		entries[i] = fastStatusEntry{code: string([]byte{entry.X, entry.Y}), path: entry.Path, orig: entry.From}
	}
	return entries, nil
}

func fastUntrackedPaths(entries []fastStatusEntry) []string {
	var out []string
	for _, entry := range entries {
		if entry.code == "??" {
			out = append(out, entry.path)
		}
	}
	return out
}

func fastNewUntracked(entries []fastStatusEntry, baseline []string) []string {
	seen := make(map[string]bool, len(baseline))
	for _, path := range baseline {
		seen[path] = true
	}
	var out []string
	for _, path := range fastUntrackedPaths(entries) {
		if !seen[path] {
			out = append(out, path)
		}
	}
	return out
}

func fastRenderPath(path string) string {
	if strings.ContainsFunc(path, unicode.IsControl) {
		return strconv.Quote(path)
	}
	return path
}

func fastRenderEntry(entry fastStatusEntry) string {
	code := strings.TrimSpace(entry.code)
	if entry.orig != "" {
		return code + "\t" + fastRenderPath(entry.orig) + " -> " + fastRenderPath(entry.path)
	}
	return code + "\t" + fastRenderPath(entry.path)
}

func fastRenderEntries(entries []fastStatusEntry) []string {
	out := make([]string, len(entries))
	for i, entry := range entries {
		out[i] = fastRenderEntry(entry)
	}
	return out
}

func fastHashFile(path string) (string, bool) {
	file, err := os.Open(path)
	if err != nil {
		return "", false
	}
	hash := sha256.New()
	_, copyErr := io.Copy(hash, file)
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		return "", false
	}
	return hex.EncodeToString(hash.Sum(nil)), true
}

func fastHashFiles(cwd string, paths []string) map[string]string {
	if len(paths) == 0 {
		return nil
	}
	hashes := make(map[string]string, len(paths))
	for _, path := range paths {
		if hash, ok := fastHashFile(filepath.Join(cwd, filepath.FromSlash(path))); ok {
			hashes[path] = hash
		}
	}
	return hashes
}

func (b *Breaker) windowsPath(id string) string {
	return filepath.Join(b.cfg.Store.RunDir(id), fastWindowsName)
}

func (b *Breaker) readWindows(id string) (fastWindows, error) {
	data, err := b.cfg.Store.ReadFile(b.windowsPath(id))
	if err != nil {
		return fastWindows{}, err
	}
	var window fastWindows
	if err := json.Unmarshal(data, &window); err != nil {
		return fastWindows{}, err
	}
	if window.Open == "" {
		window.Open = fastWindowIdle
	}
	if window.Fingerprints == nil {
		window.Fingerprints = map[string]string{}
	}
	if window.Changed == nil {
		window.Changed = map[string][]string{}
	}
	return window, nil
}

func (b *Breaker) saveWindows(id string, window fastWindows) {
	data, err := json.Marshal(window)
	if err != nil {
		return
	}
	if err := b.cfg.Store.WriteFile(b.windowsPath(id), append(data, '\n'), 0o600); err != nil {
		b.bookkeepingFailed(err)
	}
}

func (b *Breaker) windowInit(ctx context.Context, id, cwd string) {
	b.windowMu.Lock()
	defer b.windowMu.Unlock()
	snapshot, err := b.snapshot(ctx, cwd, fastWindows{})
	if err != nil {
		return
	}
	b.saveWindows(id, fastWindows{Fingerprints: snapshot.Fingerprints, Stats: snapshot.Stats, Truncated: snapshot.Truncated, Open: fastWindowIdle, Changed: map[string][]string{}})
}

func (b *Breaker) windowStep(ctx context.Context, id, class string) {
	b.windowMu.Lock()
	defer b.windowMu.Unlock()
	window, err := b.readWindows(id)
	if err != nil {
		return
	}
	snapshot, err := b.snapshot(ctx, b.cfg.Cwd(), window)
	if err != nil {
		return
	}
	fastWindowApply(&window, snapshot, class)
	b.saveWindows(id, window)
}

func (b *Breaker) WindowSettle(ctx context.Context) {
	marker, live := b.cfg.LiveMarker()
	if !live || marker.Stage != workflow.StageExecute {
		return
	}
	if st, err := b.cfg.Store.ReadState(marker.ID); err != nil || !st.Fast {
		return
	}
	b.windowStep(ctx, marker.ID, fastWindowIdle)
}

func (b *Breaker) snapshot(ctx context.Context, cwd string, previous fastWindows) (fastSnapshotData, error) {
	entries, err := b.status(ctx, cwd)
	if err != nil {
		return fastSnapshotData{}, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].path < entries[j].path })
	snapshot := fastSnapshotData{Fingerprints: map[string]string{}, Stats: map[string]string{}}
	if len(entries) > fastSnapshotFiles {
		entries = entries[:fastSnapshotFiles]
		snapshot.Truncated = true
	}
	for _, entry := range entries {
		path := filepath.Join(cwd, filepath.FromSlash(entry.path))
		info, err := b.cfg.Store.Stat(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				snapshot.Fingerprints[entry.path] = "deleted"
				snapshot.Stats[entry.path] = "deleted"
			}
			continue
		}
		if info.IsDir() {
			continue
		}
		fingerprint, statKey := fastSnapshotFile(path, entry.path, previous, info)
		snapshot.Fingerprints[entry.path] = fingerprint
		snapshot.Stats[entry.path] = statKey
	}
	return snapshot, nil
}

func fastSnapshotFile(path, rel string, previous fastWindows, info fs.FileInfo) (string, string) {
	statKey := fmt.Sprintf("size:%d:%d", info.Size(), info.ModTime().UnixNano())
	if previous.Fingerprints != nil && previous.Stats[rel] == statKey {
		if fingerprint, ok := previous.Fingerprints[rel]; ok && fingerprint != "" {
			return fingerprint, statKey
		}
	}
	if info.Size() > fastFingerprintBytes {
		return statKey, statKey
	}
	if hash, ok := fastHashFile(path); ok {
		return hash, statKey
	}
	return statKey, statKey
}

func fastWindowDiff(previous, next map[string]string, previousTruncated, nextTruncated bool) []string {
	var out []string
	for path, fingerprint := range previous {
		current, ok := next[path]
		if !ok {
			if !nextTruncated {
				out = append(out, path)
			}
			continue
		}
		if current != fingerprint {
			out = append(out, path)
		}
	}
	if !previousTruncated {
		for path := range next {
			if _, ok := previous[path]; !ok {
				out = append(out, path)
			}
		}
	}
	sort.Strings(out)
	return out
}

func fastWindowApply(window *fastWindows, snapshot fastSnapshotData, next string) {
	if window.Fingerprints == nil {
		window.Fingerprints = map[string]string{}
	}
	if window.Changed == nil {
		window.Changed = map[string][]string{}
	}
	class := window.Open
	if class == "" {
		class = fastWindowIdle
	}
	for _, path := range fastWindowDiff(window.Fingerprints, snapshot.Fingerprints, window.Truncated, snapshot.Truncated) {
		classes := window.Changed[path]
		if len(classes) == 0 && len(window.Changed) >= fastWindowCap {
			continue
		}
		if !slices.Contains(classes, class) {
			window.Changed[path] = append(classes, class)
		}
	}
	window.Fingerprints = snapshot.Fingerprints
	window.Stats = snapshot.Stats
	window.Truncated = snapshot.Truncated
	window.Open = next
}

func fastWindowClass(b *Breaker, tool string, input map[string]any) string {
	lower := strings.ToLower(tool)
	switch {
	case strings.Contains(lower, "implement"):
		return fastWindowImplement
	case strings.Contains(lower, "bash") || strings.Contains(lower, "shell") || lower == "exec" || lower == "run_command" || lower == toolloop.RunProgramToolName:
		return fastWindowShell
	case b.cfg.Changes(tool, input):
		return fastWindowEdit
	}
	return fastWindowReadonly
}

func fastTouchedPaths(cwd string, input map[string]any) []string {
	var out []string
	add := func(value string) {
		value = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), "@"))
		if value == "" {
			return
		}
		path := value
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		rel, err := filepath.Rel(cwd, filepath.Clean(path))
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return
		}
		out = append(out, filepath.ToSlash(rel))
	}
	for _, key := range []string{"path", "file_path", "filePath", "file"} {
		if value, ok := input[key].(string); ok {
			add(value)
		}
	}
	for _, path := range toolloop.InputEditPaths(input) {
		add(path)
	}
	switch paths := input["paths"].(type) {
	case []string:
		for _, path := range paths {
			add(path)
		}
	case []any:
		for _, value := range paths {
			if path, ok := value.(string); ok {
				add(path)
			}
		}
	}
	return out
}

func (b *Breaker) recordTouched(marker spec.Marker, tool string, input map[string]any) {
	if !b.cfg.Changes(tool, input) || len(input) == 0 {
		return
	}
	paths := fastTouchedPaths(b.cfg.Cwd(), input)
	if len(paths) == 0 {
		return
	}
	if _, err := b.cfg.Store.UpdateState(marker.ID, func(st *workflow.State) {
		for _, path := range paths {
			if len(st.FastTouched) >= fastTouchedCap {
				return
			}
			if !slices.Contains(st.FastTouched, path) {
				st.FastTouched = append(st.FastTouched, path)
			}
		}
	}); err != nil {
		b.bookkeepingFailed(err)
	}
}

func (b *Breaker) baseline(id string) (*fastBaseline, error) {
	data, err := b.cfg.Store.ReadFile(b.baselinePath(id))
	if err != nil {
		return nil, err
	}
	var baseline fastBaseline
	if err := json.Unmarshal(data, &baseline); err != nil {
		return nil, err
	}
	if strings.TrimSpace(baseline.Ref) == "" {
		return nil, errors.New("the baseline has no snapshot")
	}
	return &baseline, nil
}

func (b *Breaker) WriteStopReport(ctx context.Context, marker spec.Marker, st workflow.State, target int, brief string, agent bool) string {
	path := b.stopPath(marker.ID)
	b.windowStep(ctx, marker.ID, fastWindowIdle)
	number := 1
	existing := ""
	if data, err := b.cfg.Store.ReadFile(path); err == nil {
		existing = strings.TrimRight(string(data), "\n")
		number = strings.Count(existing, "# Fast stop ") + 1
	}
	section := b.stopSection(ctx, marker, st, target, brief, agent, number)
	content := section
	if existing != "" {
		content = existing + "\n\n---\n\n" + section
	}
	if err := b.cfg.Store.WriteFile(path, []byte(content), 0o600); err != nil {
		return ""
	}
	return path
}

func (b *Breaker) stopSection(ctx context.Context, marker spec.Marker, st workflow.State, target int, brief string, agent bool, number int) string {
	cfg := b.breakerConfig(st)
	scope := b.observe(marker.ID, st)
	level, _ := pressure(st, cfg, scope)
	yellowTokens, redTokens := workflow.FastThresholds(cfg, st.FastWindow)
	var out base.TextBuffer
	out.Addf("# Fast stop %d\n\n## What happened\n", number)
	if agent {
		out.Addf("- Trigger: the fast Execute model called workflow_control and jumped to %s.\n", workflow.Stages[target].Label)
	} else {
		out.Add("- Trigger: the fast-path breaker forced the jump out of Execute.\n")
	}
	reason := strings.TrimSpace(st.FastReason)
	if reason == "" {
		reason = "the agent jumped before the breaker named a reason"
	}
	out.Addf("- Reason: %s\n", reason)
	out.Addf("- Level: %s; mode: %s\n", level.String(), cfg.Mode)
	if st.FastWindow > 0 {
		out.Addf("- Known context window: %d tokens\n", st.FastWindow)
	} else {
		out.Add("- Known context window: unknown\n")
	}
	out.Addf("- Counters: context %d tokens, %d tool turns, %d tokens spent\n", st.FastContext, st.FastTurns, st.FastTokens)
	out.Addf("- Scope: %d changed files, %d affected packages, %d affected callers\n", scope.ChangedFiles, scope.AffectedPackages, scope.AffectedCallers)
	out.Addf("- Setbacks: %d new check failures, %d failed worker passes, %d reviews with findings\n", scope.FailedChecks, scope.WorkerFailures, scope.ReviewFindings)
	yellow := fmt.Sprintf("context %d tokens", yellowTokens)
	if cfg.YellowTurns > 0 {
		yellow += fmt.Sprintf(", %d turns", cfg.YellowTurns)
	}
	if cfg.SpendBudget > 0 {
		yellow += fmt.Sprintf(", half of the %d-token budget", cfg.SpendBudget)
	}
	out.Addf("- Yellow thresholds: %s\n", yellow)
	red := fmt.Sprintf("context %d tokens", redTokens)
	if cfg.RedTurns > 0 {
		red += fmt.Sprintf(", %d turns", cfg.RedTurns)
	}
	if cfg.SpendBudget > 0 {
		red += fmt.Sprintf(", %d-token budget", cfg.SpendBudget)
	}
	out.Addf("- Red thresholds: %s\n", red)
	if st.FastTuneSamples > 0 {
		out.Addf("- Thresholds auto-tuned from %d completed fast runs.\n", st.FastTuneSamples)
	}
	out.Addf("- Return target: %s\n", workflow.Stages[target].Label)
	if agent {
		if trimmed := strings.TrimSpace(brief); trimmed != "" {
			out.Addf("- Agent brief: %s\n", clipFastText(trimmed, fastBriefBytes))
		} else {
			out.Add("- Agent brief: none given\n")
		}
	}

	out.Add("\n## Fast plan\n")
	out.Addf("- Research handoff: %s\n", b.cfg.Store.ArtifactPath(marker.ID, workflow.StageResearch))
	planPath := b.cfg.Store.ArtifactPath(marker.ID, workflow.StagePlan)
	if _, err := b.cfg.Store.Stat(planPath); err == nil {
		out.Addf("- Seeded plan: %s, copied from the fast Research handoff\n", planPath)
	} else {
		out.Addf("- Seeded plan: %s was not found\n", planPath)
	}

	var work base.TextBuffer
	work.Add("\n## Work already done\n### Implementer reports\n")
	reports := b.implementReports(marker.ID)
	if len(reports) == 0 {
		work.Addf("No implement*.md report found under %s.\n", b.cfg.Store.StageOutput(marker.ID, workflow.StageExecute))
	}
	for _, report := range reports {
		data, err := b.cfg.Store.ReadFile(report)
		if err != nil {
			work.Addf("\n#### %s\nunavailable: %v\n", report, err)
			continue
		}
		work.Addf("\n#### %s\n%s\n", report, clipFastText(string(data), fastExcerptBytes))
	}
	work.Add("\n### Changes since the baseline\n")
	work.Add(b.changes(ctx, marker.ID))
	work.Add("\n### Execute notes\n")
	notesPath := b.cfg.Store.ArtifactPath(marker.ID, workflow.StageExecute)
	if data, err := b.cfg.Store.ReadFile(notesPath); err == nil {
		work.Addf("%s\n\n%s\n", notesPath, clipFastText(string(data), fastExcerptBytes))
	} else {
		work.Addf("No execution.md found at %s.\n", notesPath)
	}
	out.Add(clipFastText(work.String(), fastReportBodyBytes))

	out.Add("\n## What the next stage must do\n")
	out.Add("- For every changed file decide whether to keep it, finish it, or revert it before extending the work.\n")
	out.Add("- Confirm every file marked mixed or unattributed before reverting it; it may be an operator edit.\n")
	out.Add("- Do not assume the fast plan is correct; verify it against the code and the checks it names.\n")
	out.Add("- Design and plan the remaining work instead of continuing the fast pass.\n")
	if target == workflow.StagePlan {
		designPath := b.cfg.Store.ArtifactPath(marker.ID, workflow.StageDesign)
		if _, err := b.cfg.Store.Stat(designPath); err != nil {
			out.Addf("- There is no design.md at %s because the fast path skipped Design; research.md and this report are the design input.\n", designPath)
		}
	}
	return clipFastText(out.String(), fastReportBytes)
}

func (b *Breaker) implementReports(id string) []string {
	dir := b.cfg.Store.StageOutput(id, workflow.StageExecute)
	entries, err := b.cfg.Store.ReadDir(dir)
	if err != nil {
		return nil
	}
	var since time.Time
	if baseline, err := b.baseline(id); err == nil && baseline.CapturedAt != "" {
		if captured, err := time.Parse(time.RFC3339Nano, baseline.CapturedAt); err == nil {
			since = captured
		}
	}
	type report struct {
		path  string
		mtime time.Time
	}
	var found []report
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "implement") || !strings.HasSuffix(name, ".md") {
			continue
		}
		path := filepath.Join(dir, name)
		item := report{path: path}
		if info, err := b.cfg.Store.Stat(path); err == nil {
			item.mtime = info.ModTime()
		}
		if !since.IsZero() && item.mtime.Before(since) {
			continue
		}
		found = append(found, item)
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].mtime.Equal(found[j].mtime) {
			return found[i].path < found[j].path
		}
		return found[i].mtime.Before(found[j].mtime)
	})
	if len(found) > fastImplementReports {
		found = found[len(found)-fastImplementReports:]
	}
	out := make([]string, len(found))
	for i, item := range found {
		out[i] = item.path
	}
	return out
}

func (b *Breaker) attributor(id string) fastAttributor {
	attrib := fastAttributor{touched: map[string]bool{}}
	if st, err := b.cfg.Store.ReadState(id); err == nil {
		for _, path := range st.FastTouched {
			attrib.touched[path] = true
		}
	}
	for _, path := range b.implementReports(id) {
		if data, err := b.cfg.Store.ReadFile(path); err == nil {
			attrib.reports = append(attrib.reports, string(data))
		}
	}
	if window, err := b.readWindows(id); err == nil {
		attrib.windows = window.Changed
	}
	return attrib
}

func (a fastAttributor) label(path string) string {
	classes := a.windows[path]
	if len(classes) > 0 {
		var runs, quiet []string
		for _, class := range fastWindowOrder {
			if !slices.Contains(classes, class) {
				continue
			}
			switch class {
			case fastWindowEdit, fastWindowShell, fastWindowImplement:
				runs = append(runs, class)
			case fastWindowIdle, fastWindowReadonly:
				quiet = append(quiet, class)
			}
		}
		if a.touched[path] && slices.Contains(classes, fastWindowEdit) && len(quiet) == 0 {
			return fastAttribTool
		}
		switch {
		case len(runs) > 0 && len(quiet) == 0:
			return " (run: " + fastWindowRunLabel(runs) + ")"
		case len(runs) > 0:
			return " (mixed: changed by the run and while " + fastWindowQuietLabel(quiet) + "; confirm before reverting)"
		default:
			return " (unattributed: changed while " + fastWindowQuietLabel(quiet) + "; likely an operator edit)"
		}
	}
	if a.touched[path] {
		return fastAttribTool
	}
	for _, text := range a.reports {
		if strings.Contains(text, path) {
			return fastAttribReport
		}
	}
	return fastAttribNone
}

func fastWindowRunLabel(runs []string) string {
	labels := make([]string, len(runs))
	for i, class := range runs {
		switch class {
		case fastWindowEdit:
			labels[i] = "tool call"
		case fastWindowShell:
			labels[i] = "shell command"
		case fastWindowImplement:
			labels[i] = "implement worker"
		}
	}
	return strings.Join(labels, ", ")
}

func fastWindowQuietLabel(quiet []string) string {
	idle := slices.Contains(quiet, fastWindowIdle)
	readonly := slices.Contains(quiet, fastWindowReadonly)
	switch {
	case idle && readonly:
		return "the agent was idle and only read-only tools ran"
	case idle:
		return "the agent was idle"
	default:
		return "only read-only tools ran"
	}
}

func (b *Breaker) baselineUntrackedChanges(cwd string, baseline *fastBaseline, attrib fastAttributor) string {
	var out base.TextBuffer
	out.Add("Baseline-untracked files changed since the baseline:\n")
	if len(baseline.Untracked) == 0 {
		out.Add("none\n")
		return out.String()
	}
	if baseline.HashAlgo != fastHashAlgo {
		out.Add("unavailable: no content hashes were recorded for the baseline-untracked files\n")
		out.Add("Limitation: baseline content hashes use an unknown algorithm.\n")
		return out.String()
	}
	hashed := make([]string, 0, len(baseline.UntrackedHashes))
	for _, path := range baseline.Untracked {
		if _, ok := baseline.UntrackedHashes[path]; ok {
			hashed = append(hashed, path)
		}
	}
	if len(hashed) == 0 {
		out.Add("unavailable: no content hashes were recorded for the baseline-untracked files\n")
		return out.String()
	}
	deleted := map[string]bool{}
	present := make([]string, 0, len(hashed))
	statFailed := 0
	for _, path := range hashed {
		if _, err := b.cfg.Store.Stat(filepath.Join(cwd, path)); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				deleted[path] = true
			} else {
				statFailed++
			}
			continue
		}
		present = append(present, path)
	}
	hashes := fastHashFiles(cwd, present)
	var lines []string
	for _, path := range hashed {
		switch {
		case deleted[path]:
			lines = append(lines, "D "+fastRenderPath(path)+attrib.label(path))
		case hashes[path] != "" && hashes[path] != baseline.UntrackedHashes[path]:
			lines = append(lines, "M "+fastRenderPath(path)+attrib.label(path))
		}
	}
	if len(lines) == 0 {
		out.Add("none\n")
	} else {
		out.Add(clipFastText(strings.Join(lines, "\n"), fastExcerptBytes) + "\n")
	}
	if baseline.UntrackedTruncated {
		out.Addf("Limitation: only the first %d baseline-untracked files were hashed.\n", fastBaselineFiles)
	}
	if len(hashes) < len(present) || statFailed > 0 {
		out.Add("Limitation: content hashes are unavailable for some baseline-untracked files.\n")
	}
	return out.String()
}

func (b *Breaker) changes(ctx context.Context, id string) string {
	cwd := b.cfg.Cwd()
	attrib := b.attributor(id)
	var out base.TextBuffer
	baseline, err := b.baseline(id)
	if err != nil {
		status, statusErr := b.status(ctx, cwd)
		if statusErr != nil {
			out.Addf("No baseline was recorded and the working tree is unavailable: %v\n", statusErr)
			return out.String()
		}
		lines := fastRenderEntries(status)
		if len(lines) == 0 {
			lines = []string{"none"}
		}
		out.Addf("No baseline was recorded; this status may include unrelated pre-existing changes:\n%s\n", clipFastText(strings.Join(lines, "\n"), fastExcerptBytes))
		return out.String()
	}
	out.Addf("Baseline: %s\n", baseline.Ref)
	var changes []snapshots.Change
	repo, err := snapshots.Open(ctx, b.cfg.AgentDir, cwd, b.cfg.Env)
	if err == nil {
		changes, err = repo.Since(ctx, baseline.Ref)
	}
	if err != nil {
		out.Addf("Changes since the baseline are unavailable: %v\n", err)
	} else if len(changes) == 0 {
		out.Add("Diff stat: no changes since the baseline\nChanged paths: none since the baseline\n")
	} else {
		stats := make([]git.FileStat, len(changes))
		lines := make([]string, len(changes))
		for i, change := range changes {
			stats[i] = git.FileStat{Path: change.Path, Added: change.Added, Deleted: change.Removed, Binary: change.Binary}
			lines[i] = fastRenderEntry(fastStatusEntry{code: string(change.Status), path: change.Path}) + attrib.label(change.Path)
		}
		out.Addf("Diff stat:\n%s\n", clipFastText(strings.TrimSpace(git.StatText(stats)), fastExcerptBytes))
		out.Addf("Changed paths:\n%s\n", clipFastText(strings.Join(lines, "\n"), fastExcerptBytes))
	}
	status, err := b.status(ctx, cwd)
	if err != nil {
		out.Addf("Untracked files unavailable: %v\n", err)
		return out.String()
	}
	untracked := fastNewUntracked(status, baseline.Untracked)
	if len(untracked) == 0 {
		out.Add("New untracked files since the baseline: none\n")
	} else {
		lines := make([]string, len(untracked))
		for i, path := range untracked {
			lines[i] = fastRenderPath(path) + attrib.label(path)
		}
		out.Addf("New untracked files since the baseline:\n%s\n", clipFastText(strings.Join(lines, "\n"), fastExcerptBytes))
	}
	out.Add(b.baselineUntrackedChanges(cwd, baseline, attrib))
	if window, windowErr := b.readWindows(id); windowErr == nil && window.Truncated {
		out.Addf("Limitation: change-window tracking covered only the first %d dirty paths.\n", fastSnapshotFiles)
	}
	return out.String()
}

func clipFastText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return base.Head(text, limit) + "\n...(truncated)\n"
}
