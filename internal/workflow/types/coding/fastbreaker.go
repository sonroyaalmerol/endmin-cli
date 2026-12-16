package coding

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
	"time"
	"unicode"

	"github.com/sonroyaalmerol/endmin-cli/internal/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

const EventFastBreaker = "fast_breaker"

const (
	fastBaselineName     = "fast-baseline.json"
	fastWindowsName      = "fast-windows.json"
	fastStopName         = "fast-stop.md"
	fastGitTimeout       = 10 * time.Second
	fastGitBuffer        = 256 * 1024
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

func (e *Engine) OnUsage(ctx context.Context, ev UsageEvent) {
	marker, live := e.liveMarker()
	if !live {
		return
	}
	e.scopeTurnUsage(marker)
	if marker.Stage != workflow.StageExecute {
		return
	}
	prompt := max(ev.PromptTokens, 0)
	completion := max(ev.CompletionTokens, 0)
	if prompt == 0 && completion == 0 {
		return
	}
	base := e.cfg.Models.FastBreakerConfig()
	if base.Mode == spec.GateOff {
		return
	}
	current, err := e.store.ReadState(marker.ID)
	if err != nil || !current.Fast || current.FastTripped {
		return
	}
	e.fastBreakerStep(ctx, marker, e.fastBreakerConfig(current), fastSample{prompt: prompt, completion: completion, window: ev.ContextWindow, context: true}, false)
}

func (e *Engine) fastBreakerStep(ctx context.Context, marker spec.Marker, cfg spec.FastBreaker, sample fastSample, steer bool) fastStep {
	var out fastStep
	st, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
		if !st.Fast {
			return
		}
		target := fastReturnStage(*st, cfg)
		label := workflow.Stages[target].Label
		if st.FastTripped {
			if steer {
				out.block = fastStoppedBlock(*st, label, e.fastStopPath(marker.ID))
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
		level, reason := workflow.FastPressure(*st, cfg, st.FastWindow)
		details := fastBreakerDetails(marker, *st, cfg, level.String(), reason)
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
					out.block = fastStoppedBlock(*st, label, e.fastStopPath(marker.ID))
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
		e.host.Notify(spec.LevelWarning, out.notify)
	}
	if out.event != nil {
		e.emit(EventFastBreaker, *out.event)
	}
	if !out.trip {
		return out
	}
	e.recordFastHistory(marker.ID, workflow.FastOutcomeTripped, st)
	target, _ := fastTarget(cfg)
	reportPath := e.writeFastStopReport(ctx, marker, st, target, "", false)
	if reportPath == "" {
		reportPath = e.fastStopPath(marker.ID)
	}
	brief := fmt.Sprintf(workflow.FastStopBriefFmt, out.reason, reportPath)
	if err := e.jumpLocked(marker, target, &brief); err != nil {
		return out
	}
	session := e.host.SessionID()
	e.emitTransition(true, workflow.Stages[target].Label)
	e.setHandoffReady(session)
	if !steer && e.host.IsIdle() && e.takeHandoffReady(session) {
		e.markFastSent(marker.ID)
		e.host.SendUserMessage(NextAuto, spec.SendOpts{ExpandTemplates: true})
	}
	return out
}

func (e *Engine) emitFastBreakerComplete(marker spec.Marker, st workflow.State, outcome workflow.Outcome) {
	if !st.Fast || marker.Stage != workflow.StageExecute {
		return
	}
	switch outcome {
	case workflow.OutcomeDone:
		e.recordFastHistory(marker.ID, workflow.FastOutcomeComplete, st)
	case workflow.OutcomeBlocked:
		e.recordFastHistory(marker.ID, workflow.FastOutcomeBlocked, st)
	}
	reason := fmt.Sprintf("handoff accepted (%s)", outcome)
	e.emit(EventFastBreaker, fastBreakerDetails(marker, st, e.fastBreakerConfig(st), "complete", reason))
}

func fastBreakerDetails(marker spec.Marker, st workflow.State, cfg spec.FastBreaker, level, reason string) FastBreakerData {
	yellowTokens, redTokens := workflow.FastThresholds(cfg, st.FastWindow)
	return FastBreakerData{
		Stage:        stageName(marker.Stage),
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
	}
}

func (e *Engine) fastBreakerConfig(st workflow.State) spec.FastBreaker {
	cfg := e.cfg.Models.FastBreakerConfig()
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
	if e.cfg.Models.FastBreakerOverrides().SpendBudget == 0 {
		cfg.SpendBudget = int64(cfg.YellowTokens) * int64(cfg.RedTurns)
	}
	return cfg
}

func (e *Engine) fastHistoryPath() string {
	return filepath.Join(e.store.RunsDir(), fastHistoryName)
}

func (e *Engine) fastTunedConfig() (spec.FastBreaker, int) {
	return workflow.TuneFastBreaker(e.cfg.Models.FastBreakerConfig(), e.cfg.Models.FastBreakerOverrides(), e.readFastHistory())
}

func (e *Engine) readFastHistory() []workflow.FastHistoryEntry {
	data, err := e.store.ReadFile(e.fastHistoryPath())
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

func (e *Engine) recordFastHistory(id, outcome string, st workflow.State) {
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
	if err := e.store.AppendFile(e.fastHistoryPath(), append(data, '\n'), 0o600); err != nil {
		e.fastBookkeepingFailed(err)
	}
}

func (e *Engine) markFastSent(id string) {
	st, err := e.store.ReadState(id)
	if err != nil || !st.Fast || !st.FastTripped || st.FastSent {
		return
	}
	if _, err := e.store.UpdateState(id, func(st *workflow.State) { st.FastSent = true }); err != nil {
		e.fastBookkeepingFailed(err)
	}
}

func (e *Engine) fastBookkeepingFailed(err error) {
	e.host.Notify(spec.LevelWarning, fmt.Sprintf(FastBookkeepingFailedFmt, err))
}

func (e *Engine) fastBreakerBlock(ctx context.Context, marker spec.Marker, tool string, input map[string]any) *workflow.Block {
	if marker.Stage != workflow.StageExecute {
		return nil
	}
	cfg := e.cfg.Models.FastBreakerConfig()
	if cfg.Mode == spec.GateOff {
		return nil
	}
	current, err := e.store.ReadState(marker.ID)
	if err != nil || !current.Fast {
		return nil
	}
	cfg = e.fastBreakerConfig(current)
	e.recordFastTouched(marker, tool, input)
	e.fastWindowStep(ctx, marker.ID, fastWindowClass(tool))
	if fastBreakerControl(tool) {
		return nil
	}
	if current.FastTripped {
		target := fastReturnStage(current, cfg)
		return fastStoppedBlock(current, workflow.Stages[target].Label, e.fastStopPath(marker.ID))
	}
	if fastBreakerAllowed(tool) {
		return nil
	}
	return e.fastBreakerStep(ctx, marker, cfg, fastSample{turn: true}, true).block
}

func (e *Engine) fastReturnLabel(st workflow.State) string {
	return workflow.Stages[fastReturnStage(st, e.fastBreakerConfig(st))].Label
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

func fastBreakerControl(tool string) bool {
	switch tool {
	case ToolWorkflowControl, "mwp_control":
		return true
	}
	return false
}

func fastBreakerAllowed(tool string) bool {
	switch tool {
	case ToolWorkflowHandoff, ToolWorkflowControl, "mwp_handoff", "mwp_control":
		return true
	}
	return false
}

func (e *Engine) fastStopPath(id string) string {
	return filepath.Join(e.store.RunDir(id), fastStopName)
}

func (e *Engine) fastBaselinePath(id string) string {
	return filepath.Join(e.store.RunDir(id), fastBaselineName)
}

func (e *Engine) captureFastBaseline(ctx context.Context, id string) {
	cwd := e.host.Cwd()
	ref := ""
	env, err := e.sideEnv(ctx)
	if err == nil {
		ref, err = e.fastGitWith(ctx, cwd, env, "stash", "create")
	}
	if err != nil || strings.TrimSpace(ref) == "" {
		ref, err = e.fastGit(ctx, cwd, "rev-parse", "HEAD")
	}
	ref = strings.TrimSpace(ref)
	if err != nil || ref == "" {
		return
	}
	baseline := fastBaseline{Ref: ref, HashAlgo: fastHashAlgo, CapturedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if status, err := e.fastGit(ctx, cwd, fastStatusArgs...); err == nil {
		baseline.Untracked = fastUntrackedPaths(fastParseStatusZ(status))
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
	if err := e.store.WriteFile(e.fastBaselinePath(id), append(data, '\n'), 0o600); err != nil {
		return
	}
	e.fastWindowInit(ctx, id, cwd)
}

// sideEnv has git keep the objects it makes out of the project's repository.
func (e *Engine) sideEnv(ctx context.Context) ([]string, error) {
	repo, err := snapshots.Open(ctx, e.agentDir, e.host.Cwd(), e.cfg.Env)
	if err != nil {
		return nil, err
	}
	return repo.SideEnv(ctx, "baseline")
}

func (e *Engine) fastGit(ctx context.Context, cwd string, args ...string) (string, error) {
	return e.fastGitWith(ctx, cwd, nil, args...)
}

func (e *Engine) fastGitWith(ctx context.Context, cwd string, env []string, args ...string) (string, error) {
	full := make([]string, 0, len(args)+2)
	full = append(full, "-c", "core.quotePath=false")
	full = append(full, args...)
	result, err := e.runner.Run(ctx, "git", full, RunOpts{Env: env, Cwd: cwd, Timeout: fastGitTimeout, MaxBuffer: fastGitBuffer}, nil)
	if err != nil {
		return "", err
	}
	if result.Code != 0 {
		if msg := strings.TrimSpace(result.Stderr); msg != "" {
			return "", errors.New(msg)
		}
		return "", fmt.Errorf("git %s exited with code %d", strings.Join(full, " "), result.Code)
	}
	return result.Stdout, nil
}

var fastStatusArgs = []string{"status", "--porcelain=v1", "-z", "--untracked-files=all"}

func fastParseStatusZ(out string) []fastStatusEntry {
	fields := strings.Split(out, "\x00")
	entries := make([]fastStatusEntry, 0, len(fields))
	for i := 0; i < len(fields); i++ {
		field := fields[i]
		if len(field) < 4 || field[2] != ' ' {
			continue
		}
		entry := fastStatusEntry{code: field[:2], path: field[3:]}
		if strings.ContainsAny(entry.code, "RC") && i+1 < len(fields) {
			i++
			entry.orig = fields[i]
		}
		entries = append(entries, entry)
	}
	return entries
}

func fastParseNameStatusZ(out string) []fastStatusEntry {
	fields := strings.Split(out, "\x00")
	entries := make([]fastStatusEntry, 0, len(fields))
	for i := 0; i < len(fields); i++ {
		code := fields[i]
		if code == "" {
			continue
		}
		if i+1 >= len(fields) {
			break
		}
		i++
		entry := fastStatusEntry{code: code, path: fields[i]}
		if code[0] == 'R' || code[0] == 'C' {
			if i+1 >= len(fields) {
				break
			}
			entry.orig = entry.path
			i++
			entry.path = fields[i]
		}
		entries = append(entries, entry)
	}
	return entries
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

func (e *Engine) fastWindowsPath(id string) string {
	return filepath.Join(e.store.RunDir(id), fastWindowsName)
}

func (e *Engine) readFastWindows(id string) (fastWindows, error) {
	data, err := e.store.ReadFile(e.fastWindowsPath(id))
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

func (e *Engine) saveFastWindows(id string, window fastWindows) {
	data, err := json.Marshal(window)
	if err != nil {
		return
	}
	if err := e.store.WriteFile(e.fastWindowsPath(id), append(data, '\n'), 0o600); err != nil {
		e.fastBookkeepingFailed(err)
	}
}

func (e *Engine) fastWindowInit(ctx context.Context, id, cwd string) {
	e.fastWindowMu.Lock()
	defer e.fastWindowMu.Unlock()
	snapshot, err := e.fastSnapshot(ctx, cwd, fastWindows{})
	if err != nil {
		return
	}
	e.saveFastWindows(id, fastWindows{Fingerprints: snapshot.Fingerprints, Stats: snapshot.Stats, Truncated: snapshot.Truncated, Open: fastWindowIdle, Changed: map[string][]string{}})
}

func (e *Engine) fastWindowStep(ctx context.Context, id, class string) {
	e.fastWindowMu.Lock()
	defer e.fastWindowMu.Unlock()
	window, err := e.readFastWindows(id)
	if err != nil {
		return
	}
	snapshot, err := e.fastSnapshot(ctx, e.host.Cwd(), window)
	if err != nil {
		return
	}
	fastWindowApply(&window, snapshot, class)
	e.saveFastWindows(id, window)
}

func (e *Engine) fastWindowSettle(ctx context.Context) {
	marker, live := e.liveMarker()
	if !live || marker.Stage != workflow.StageExecute {
		return
	}
	if st, err := e.store.ReadState(marker.ID); err != nil || !st.Fast {
		return
	}
	e.fastWindowStep(ctx, marker.ID, fastWindowIdle)
}

func (e *Engine) fastSnapshot(ctx context.Context, cwd string, previous fastWindows) (fastSnapshotData, error) {
	status, err := e.fastGit(ctx, cwd, fastStatusArgs...)
	if err != nil {
		return fastSnapshotData{}, err
	}
	entries := fastParseStatusZ(status)
	sort.Slice(entries, func(i, j int) bool { return entries[i].path < entries[j].path })
	snapshot := fastSnapshotData{Fingerprints: map[string]string{}, Stats: map[string]string{}}
	if len(entries) > fastSnapshotFiles {
		entries = entries[:fastSnapshotFiles]
		snapshot.Truncated = true
	}
	for _, entry := range entries {
		path := filepath.Join(cwd, filepath.FromSlash(entry.path))
		info, err := e.store.Stat(path)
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

func fastWindowClass(tool string) string {
	lower := strings.ToLower(tool)
	switch {
	case strings.Contains(lower, "implement"):
		return fastWindowImplement
	case strings.Contains(lower, "bash") || strings.Contains(lower, "shell") || lower == "exec" || lower == "run_command":
		return fastWindowShell
	case fastMutatingTool(tool):
		return fastWindowEdit
	}
	return fastWindowReadonly
}

func fastMutatingTool(tool string) bool {
	lower := strings.ToLower(tool)
	return strings.Contains(lower, "edit") || strings.Contains(lower, "write") || strings.Contains(lower, "patch")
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

func (e *Engine) recordFastTouched(marker spec.Marker, tool string, input map[string]any) {
	if !fastMutatingTool(tool) || len(input) == 0 {
		return
	}
	paths := fastTouchedPaths(e.host.Cwd(), input)
	if len(paths) == 0 {
		return
	}
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
		for _, path := range paths {
			if len(st.FastTouched) >= fastTouchedCap {
				return
			}
			if !slices.Contains(st.FastTouched, path) {
				st.FastTouched = append(st.FastTouched, path)
			}
		}
	}); err != nil {
		e.fastBookkeepingFailed(err)
	}
}

func (e *Engine) fastBaseline(id string) (*fastBaseline, error) {
	data, err := e.store.ReadFile(e.fastBaselinePath(id))
	if err != nil {
		return nil, err
	}
	var baseline fastBaseline
	if err := json.Unmarshal(data, &baseline); err != nil {
		return nil, err
	}
	if strings.TrimSpace(baseline.Ref) == "" {
		return nil, errors.New("the baseline has no git ref")
	}
	return &baseline, nil
}

func (e *Engine) writeFastStopReport(ctx context.Context, marker spec.Marker, st workflow.State, target int, brief string, agent bool) string {
	path := e.fastStopPath(marker.ID)
	e.fastWindowStep(ctx, marker.ID, fastWindowIdle)
	number := 1
	existing := ""
	if data, err := e.store.ReadFile(path); err == nil {
		existing = strings.TrimRight(string(data), "\n")
		number = strings.Count(existing, "# Fast stop ") + 1
	}
	section := e.fastStopSection(ctx, marker, st, target, brief, agent, number)
	content := section
	if existing != "" {
		content = existing + "\n\n---\n\n" + section
	}
	if err := e.store.WriteFile(path, []byte(content), 0o600); err != nil {
		return ""
	}
	return path
}

func (e *Engine) fastStopSection(ctx context.Context, marker spec.Marker, st workflow.State, target int, brief string, agent bool, number int) string {
	cfg := e.fastBreakerConfig(st)
	level, _ := workflow.FastPressure(st, cfg, st.FastWindow)
	yellowTokens, redTokens := workflow.FastThresholds(cfg, st.FastWindow)
	var b textBuffer
	b.addf("# Fast stop %d\n\n## What happened\n", number)
	if agent {
		b.addf("- Trigger: the fast Execute model called workflow_control and jumped to %s.\n", workflow.Stages[target].Label)
	} else {
		b.add("- Trigger: the fast-path breaker forced the jump out of Execute.\n")
	}
	reason := strings.TrimSpace(st.FastReason)
	if reason == "" {
		reason = "the agent jumped before the breaker named a reason"
	}
	b.addf("- Reason: %s\n", reason)
	b.addf("- Level: %s; mode: %s\n", level.String(), cfg.Mode)
	if st.FastWindow > 0 {
		b.addf("- Known context window: %d tokens\n", st.FastWindow)
	} else {
		b.add("- Known context window: unknown\n")
	}
	b.addf("- Counters: context %d tokens, %d tool turns, %d tokens spent\n", st.FastContext, st.FastTurns, st.FastTokens)
	b.addf("- Yellow thresholds: context %d tokens, %d turns, half of the %d-token budget\n", yellowTokens, cfg.YellowTurns, cfg.SpendBudget)
	b.addf("- Red thresholds: context %d tokens, %d turns, %d-token budget\n", redTokens, cfg.RedTurns, cfg.SpendBudget)
	if st.FastTuneSamples > 0 {
		b.addf("- Thresholds auto-tuned from %d completed fast runs.\n", st.FastTuneSamples)
	}
	b.addf("- Return target: %s\n", workflow.Stages[target].Label)
	if agent {
		if trimmed := strings.TrimSpace(brief); trimmed != "" {
			b.addf("- Agent brief: %s\n", clipFastText(trimmed, fastBriefBytes))
		} else {
			b.add("- Agent brief: none given\n")
		}
	}

	b.add("\n## Fast plan\n")
	b.addf("- Research handoff: %s\n", e.store.ArtifactPath(marker.ID, workflow.StageResearch))
	planPath := e.store.ArtifactPath(marker.ID, workflow.StagePlan)
	if _, err := e.store.Stat(planPath); err == nil {
		b.addf("- Seeded plan: %s, copied from the fast Research handoff\n", planPath)
	} else {
		b.addf("- Seeded plan: %s was not found\n", planPath)
	}

	var work textBuffer
	work.add("\n## Work already done\n### Implementer reports\n")
	reports := e.fastImplementReports(marker.ID)
	if len(reports) == 0 {
		work.addf("No implement*.md report found under %s.\n", e.store.StageOutput(marker.ID, workflow.StageExecute))
	}
	for _, report := range reports {
		data, err := e.store.ReadFile(report)
		if err != nil {
			work.addf("\n#### %s\nunavailable: %v\n", report, err)
			continue
		}
		work.addf("\n#### %s\n%s\n", report, clipFastText(string(data), fastExcerptBytes))
	}
	work.add("\n### Changes since the baseline\n")
	work.add(e.fastChanges(ctx, marker.ID))
	work.add("\n### Execute notes\n")
	notesPath := e.store.ArtifactPath(marker.ID, workflow.StageExecute)
	if data, err := e.store.ReadFile(notesPath); err == nil {
		work.addf("%s\n\n%s\n", notesPath, clipFastText(string(data), fastExcerptBytes))
	} else {
		work.addf("No execution.md found at %s.\n", notesPath)
	}
	b.add(clipFastText(work.String(), fastReportBodyBytes))

	b.add("\n## What the next stage must do\n")
	b.add("- For every changed file decide whether to keep it, finish it, or revert it before extending the work.\n")
	b.add("- Confirm every file marked mixed or unattributed before reverting it; it may be an operator edit.\n")
	b.add("- Do not assume the fast plan is correct; verify it against the code and the checks it names.\n")
	b.add("- Design and plan the remaining work instead of continuing the fast pass.\n")
	if target == workflow.StagePlan {
		designPath := e.store.ArtifactPath(marker.ID, workflow.StageDesign)
		if _, err := e.store.Stat(designPath); err != nil {
			b.addf("- There is no design.md at %s because the fast path skipped Design; research.md and this report are the design input.\n", designPath)
		}
	}
	return clipFastText(b.String(), fastReportBytes)
}

func (e *Engine) fastImplementReports(id string) []string {
	dir := e.store.StageOutput(id, workflow.StageExecute)
	entries, err := e.store.ReadDir(dir)
	if err != nil {
		return nil
	}
	var since time.Time
	if baseline, err := e.fastBaseline(id); err == nil && baseline.CapturedAt != "" {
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
		if info, err := e.store.Stat(path); err == nil {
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

func (e *Engine) fastAttributor(id string) fastAttributor {
	attrib := fastAttributor{touched: map[string]bool{}}
	if st, err := e.store.ReadState(id); err == nil {
		for _, path := range st.FastTouched {
			attrib.touched[path] = true
		}
	}
	for _, path := range e.fastImplementReports(id) {
		if data, err := e.store.ReadFile(path); err == nil {
			attrib.reports = append(attrib.reports, string(data))
		}
	}
	if window, err := e.readFastWindows(id); err == nil {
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

func (e *Engine) fastBaselineUntrackedChanges(cwd string, baseline *fastBaseline, attrib fastAttributor) string {
	var b textBuffer
	b.add("Baseline-untracked files changed since the baseline:\n")
	if len(baseline.Untracked) == 0 {
		b.add("none\n")
		return b.String()
	}
	if baseline.HashAlgo != fastHashAlgo {
		b.add("unavailable: no content hashes were recorded for the baseline-untracked files\n")
		b.add("Limitation: baseline content hashes use an unknown algorithm.\n")
		return b.String()
	}
	hashed := make([]string, 0, len(baseline.UntrackedHashes))
	for _, path := range baseline.Untracked {
		if _, ok := baseline.UntrackedHashes[path]; ok {
			hashed = append(hashed, path)
		}
	}
	if len(hashed) == 0 {
		b.add("unavailable: no content hashes were recorded for the baseline-untracked files\n")
		return b.String()
	}
	deleted := map[string]bool{}
	present := make([]string, 0, len(hashed))
	statFailed := 0
	for _, path := range hashed {
		if _, err := e.store.Stat(filepath.Join(cwd, path)); err != nil {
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
		b.add("none\n")
	} else {
		b.add(clipFastText(strings.Join(lines, "\n"), fastExcerptBytes) + "\n")
	}
	if baseline.UntrackedTruncated {
		b.addf("Limitation: only the first %d baseline-untracked files were hashed.\n", fastBaselineFiles)
	}
	if len(hashes) < len(present) || statFailed > 0 {
		b.add("Limitation: content hashes are unavailable for some baseline-untracked files.\n")
	}
	return b.String()
}

func (e *Engine) fastChanges(ctx context.Context, id string) string {
	cwd := e.host.Cwd()
	attrib := e.fastAttributor(id)
	var b textBuffer
	baseline, err := e.fastBaseline(id)
	if err != nil {
		status, statusErr := e.fastGit(ctx, cwd, fastStatusArgs...)
		if statusErr != nil {
			b.addf("No baseline was recorded and the working tree is unavailable: %v\n", statusErr)
			return b.String()
		}
		lines := fastRenderEntries(fastParseStatusZ(status))
		if len(lines) == 0 {
			lines = []string{"none"}
		}
		b.addf("No baseline was recorded; this status may include unrelated pre-existing changes:\n%s\n", clipFastText(strings.Join(lines, "\n"), fastExcerptBytes))
		return b.String()
	}
	b.addf("Baseline: %s\n", baseline.Ref)
	env, err := e.sideEnv(ctx)
	if err != nil {
		b.addf("Changes since the baseline are unavailable: %v\n", err)
		return b.String()
	}
	if stat, err := e.fastGitWith(ctx, cwd, env, "diff", "--stat", baseline.Ref); err != nil {
		b.addf("Diff stat unavailable: %v\n", err)
	} else {
		trimmed := strings.TrimSpace(stat)
		if trimmed == "" {
			b.add("Diff stat: no tracked changes since the baseline\n")
		} else {
			b.addf("Diff stat:\n%s\n", clipFastText(trimmed, fastExcerptBytes))
		}
	}
	if names, err := e.fastGitWith(ctx, cwd, env, "diff", "--name-status", "-z", baseline.Ref); err != nil {
		b.addf("Changed paths unavailable: %v\n", err)
	} else if changed := fastParseNameStatusZ(names); len(changed) == 0 {
		b.add("Changed paths: none since the baseline\n")
	} else {
		lines := make([]string, len(changed))
		for i, entry := range changed {
			lines[i] = fastRenderEntry(entry) + attrib.label(entry.path)
		}
		b.addf("Changed paths:\n%s\n", clipFastText(strings.Join(lines, "\n"), fastExcerptBytes))
	}
	status, err := e.fastGit(ctx, cwd, fastStatusArgs...)
	if err != nil {
		b.addf("Untracked files unavailable: %v\n", err)
		return b.String()
	}
	untracked := fastNewUntracked(fastParseStatusZ(status), baseline.Untracked)
	if len(untracked) == 0 {
		b.add("New untracked files since the baseline: none\n")
	} else {
		lines := make([]string, len(untracked))
		for i, path := range untracked {
			lines[i] = fastRenderPath(path) + attrib.label(path)
		}
		b.addf("New untracked files since the baseline:\n%s\n", clipFastText(strings.Join(lines, "\n"), fastExcerptBytes))
	}
	b.add(e.fastBaselineUntrackedChanges(cwd, baseline, attrib))
	if window, windowErr := e.readFastWindows(id); windowErr == nil && window.Truncated {
		b.addf("Limitation: change-window tracking covered only the first %d dirty paths.\n", fastSnapshotFiles)
	}
	return b.String()
}

func clipFastText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit], "") + "\n...(truncated)\n"
}
