package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

const EventFastBreaker = "fast_breaker"

const (
	fastBaselineName     = "fast-baseline.json"
	fastStopName         = "fast-stop.md"
	fastGitTimeout       = 10 * time.Second
	fastGitBuffer        = 256 * 1024
	fastExcerptBytes     = 1500
	fastBriefBytes       = 1200
	fastReportBodyBytes  = 9000
	fastReportBytes      = 12000
	fastImplementReports = 3
)

type FastBreakerData struct {
	Stage   string `json:"stage"`
	Level   string `json:"level"`
	Reason  string `json:"reason"`
	Tokens  int64  `json:"tokens"`
	Context int64  `json:"context"`
	Turns   int    `json:"turns"`
	Target  string `json:"target,omitempty"`
}

type fastBaseline struct {
	Ref        string   `json:"ref"`
	Untracked  []string `json:"untracked,omitempty"`
	CapturedAt string   `json:"capturedAt,omitempty"`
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
	if !live || marker.Stage != workflow.StageExecute {
		return
	}
	prompt := max(ev.PromptTokens, 0)
	completion := max(ev.CompletionTokens, 0)
	if prompt == 0 && completion == 0 {
		return
	}
	cfg := e.cfg.Models.FastBreakerConfig()
	if cfg.Mode == modelconfig.GateOff {
		return
	}
	current, err := e.store.ReadState(marker.ID)
	if err != nil || !current.Fast || current.FastTripped {
		return
	}
	e.fastBreakerStep(ctx, marker, cfg, fastSample{prompt: prompt, completion: completion, window: ev.ContextWindow, context: true}, false)
}

func (e *Engine) fastBreakerStep(ctx context.Context, marker ports.Marker, cfg modelconfig.FastBreaker, sample fastSample, steer bool) fastStep {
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
		}
		if sample.window > 0 {
			st.FastWindow = sample.window
		}
		level, reason := workflow.FastPressure(*st, cfg, st.FastWindow)
		details := FastBreakerData{Stage: stageName(marker.Stage), Level: level.String(), Reason: reason, Tokens: st.FastTokens, Context: st.FastContext, Turns: st.FastTurns}
		switch level {
		case workflow.FastRed:
			previous := st.FastReason
			st.FastReason = reason
			out.reason = reason
			if cfg.Mode == modelconfig.FastEnforce {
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
		e.host.Notify(ports.LevelWarning, out.notify)
	}
	if out.event != nil {
		e.emit(EventFastBreaker, *out.event)
	}
	if !out.trip {
		return out
	}
	target, _ := fastTarget(cfg)
	reportPath := e.writeFastStopReport(ctx, marker, st, target, "", false)
	if reportPath == "" {
		reportPath = e.fastStopPath(marker.ID)
	}
	brief := fmt.Sprintf(workflow.FastStopBriefFmt, out.reason, reportPath)
	if err := e.jumpLocked(marker, target, &brief); err != nil {
		return out
	}
	e.setHandoffReady(e.host.SessionID())
	return out
}

func (e *Engine) fastBreakerBlock(ctx context.Context, marker ports.Marker, tool string) *workflow.Block {
	if marker.Stage != workflow.StageExecute {
		return nil
	}
	cfg := e.cfg.Models.FastBreakerConfig()
	if cfg.Mode == modelconfig.GateOff {
		return nil
	}
	current, err := e.store.ReadState(marker.ID)
	if err != nil || !current.Fast {
		return nil
	}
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
	return workflow.Stages[fastReturnStage(st, e.cfg.Models.FastBreakerConfig())].Label
}

func fastReturnStage(st workflow.State, cfg modelconfig.FastBreaker) int {
	if st.Jump != nil && workflow.ValidStage(*st.Jump) {
		return *st.Jump
	}
	target, _ := fastTarget(cfg)
	return target
}

func fastTarget(cfg modelconfig.FastBreaker) (int, string) {
	target := workflow.StageDesign
	if cfg.RedStage == modelconfig.FastStagePlan {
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
	ref, err := e.fastGit(ctx, cwd, "stash", "create")
	if err != nil || strings.TrimSpace(ref) == "" {
		ref, err = e.fastGit(ctx, cwd, "rev-parse", "HEAD")
	}
	ref = strings.TrimSpace(ref)
	if err != nil || ref == "" {
		return
	}
	baseline := fastBaseline{Ref: ref, CapturedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if status, err := e.fastGit(ctx, cwd, "status", "--porcelain", "--untracked-files=all"); err == nil {
		baseline.Untracked = fastUntracked(status)
	}
	data, err := json.Marshal(baseline)
	if err != nil {
		return
	}
	_ = e.store.WriteFile(e.fastBaselinePath(id), append(data, '\n'), 0o600)
}

func (e *Engine) fastGit(ctx context.Context, cwd string, args ...string) (string, error) {
	result, err := e.runner.Run(ctx, "git", args, worker.RunOpts{Cwd: cwd, Timeout: fastGitTimeout, MaxBuffer: fastGitBuffer}, nil)
	if err != nil {
		return "", err
	}
	if result.Code != 0 {
		if msg := strings.TrimSpace(result.Stderr); msg != "" {
			return "", errors.New(msg)
		}
		return "", fmt.Errorf("git %s exited with code %d", strings.Join(args, " "), result.Code)
	}
	return result.Stdout, nil
}

func fastUntracked(status string) []string {
	var out []string
	for line := range strings.SplitSeq(status, "\n") {
		if path, ok := strings.CutPrefix(line, "?? "); ok {
			if path = strings.TrimSpace(path); path != "" {
				out = append(out, path)
			}
		}
	}
	return out
}

func fastNewUntracked(status string, baseline []string) []string {
	seen := make(map[string]bool, len(baseline))
	for _, path := range baseline {
		seen[path] = true
	}
	var out []string
	for _, path := range fastUntracked(status) {
		if !seen[path] {
			out = append(out, path)
		}
	}
	return out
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

func (e *Engine) writeFastStopReport(ctx context.Context, marker ports.Marker, st workflow.State, target int, brief string, agent bool) string {
	path := e.fastStopPath(marker.ID)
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

func (e *Engine) fastStopSection(ctx context.Context, marker ports.Marker, st workflow.State, target int, brief string, agent bool, number int) string {
	cfg := e.cfg.Models.FastBreakerConfig()
	level, _ := workflow.FastPressure(st, cfg, st.FastWindow)
	yellowTokens, redTokens := workflow.FastThresholds(cfg, st.FastWindow)
	var b strings.Builder
	fmt.Fprintf(&b, "# Fast stop %d\n\n## What happened\n", number)
	if agent {
		fmt.Fprintf(&b, "- Trigger: the fast Execute model called workflow_control and jumped to %s.\n", workflow.Stages[target].Label)
	} else {
		b.WriteString("- Trigger: the fast-path breaker forced the jump out of Execute.\n")
	}
	reason := strings.TrimSpace(st.FastReason)
	if reason == "" {
		reason = "the agent jumped before the breaker named a reason"
	}
	fmt.Fprintf(&b, "- Reason: %s\n", reason)
	fmt.Fprintf(&b, "- Level: %s; mode: %s\n", level.String(), cfg.Mode)
	if st.FastWindow > 0 {
		fmt.Fprintf(&b, "- Known context window: %d tokens\n", st.FastWindow)
	} else {
		b.WriteString("- Known context window: unknown\n")
	}
	fmt.Fprintf(&b, "- Counters: context %d tokens, %d tool turns, %d tokens spent\n", st.FastContext, st.FastTurns, st.FastTokens)
	fmt.Fprintf(&b, "- Yellow thresholds: context %d tokens, %d turns, half of the %d-token budget\n", yellowTokens, cfg.YellowTurns, cfg.SpendBudget)
	fmt.Fprintf(&b, "- Red thresholds: context %d tokens, %d turns, %d-token budget\n", redTokens, cfg.RedTurns, cfg.SpendBudget)
	fmt.Fprintf(&b, "- Return target: %s\n", workflow.Stages[target].Label)
	if agent {
		if trimmed := strings.TrimSpace(brief); trimmed != "" {
			fmt.Fprintf(&b, "- Agent brief: %s\n", clipFastText(trimmed, fastBriefBytes))
		} else {
			b.WriteString("- Agent brief: none given\n")
		}
	}

	b.WriteString("\n## Fast plan\n")
	fmt.Fprintf(&b, "- Research handoff: %s\n", e.store.ArtifactPath(marker.ID, workflow.StageResearch))
	planPath := e.store.ArtifactPath(marker.ID, workflow.StagePlan)
	if _, err := e.store.Stat(planPath); err == nil {
		fmt.Fprintf(&b, "- Seeded plan: %s, copied from the fast Research handoff\n", planPath)
	} else {
		fmt.Fprintf(&b, "- Seeded plan: %s was not found\n", planPath)
	}

	var work strings.Builder
	work.WriteString("\n## Work already done\n### Implementer reports\n")
	reports := e.fastImplementReports(marker.ID)
	if len(reports) == 0 {
		fmt.Fprintf(&work, "No implement*.md report found under %s.\n", e.store.StageOutput(marker.ID, workflow.StageExecute))
	}
	for _, report := range reports {
		data, err := e.store.ReadFile(report)
		if err != nil {
			fmt.Fprintf(&work, "\n#### %s\nunavailable: %v\n", report, err)
			continue
		}
		fmt.Fprintf(&work, "\n#### %s\n%s\n", report, clipFastText(string(data), fastExcerptBytes))
	}
	work.WriteString("\n### Changes since the baseline\n")
	work.WriteString("Note: files that were untracked when the baseline was captured are excluded from the diff, so later edits to them are not detectable here.\n")
	work.WriteString(e.fastChanges(ctx, marker.ID))
	work.WriteString("\n### Execute notes\n")
	notesPath := e.store.ArtifactPath(marker.ID, workflow.StageExecute)
	if data, err := e.store.ReadFile(notesPath); err == nil {
		fmt.Fprintf(&work, "%s\n\n%s\n", notesPath, clipFastText(string(data), fastExcerptBytes))
	} else {
		fmt.Fprintf(&work, "No execution.md found at %s.\n", notesPath)
	}
	b.WriteString(clipFastText(work.String(), fastReportBodyBytes))

	b.WriteString("\n## What the next stage must do\n")
	b.WriteString("- For every changed file decide whether to keep it, finish it, or revert it before extending the work.\n")
	b.WriteString("- Do not assume the fast plan is correct; verify it against the code and the checks it names.\n")
	b.WriteString("- Design and plan the remaining work instead of continuing the fast pass.\n")
	if target == workflow.StagePlan {
		designPath := e.store.ArtifactPath(marker.ID, workflow.StageDesign)
		if _, err := e.store.Stat(designPath); err != nil {
			fmt.Fprintf(&b, "- There is no design.md at %s because the fast path skipped Design; research.md and this report are the design input.\n", designPath)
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

func (e *Engine) fastChanges(ctx context.Context, id string) string {
	cwd := e.host.Cwd()
	var b strings.Builder
	baseline, err := e.fastBaseline(id)
	if err != nil {
		status, statusErr := e.fastGit(ctx, cwd, "status", "--porcelain", "--untracked-files=all")
		if statusErr != nil {
			fmt.Fprintf(&b, "No baseline was recorded and the working tree is unavailable: %v\n", statusErr)
			return b.String()
		}
		fmt.Fprintf(&b, "No baseline was recorded; this status may include unrelated pre-existing changes:\n%s\n", clipFastText(strings.TrimSpace(status), fastExcerptBytes))
		return b.String()
	}
	fmt.Fprintf(&b, "Baseline: %s\n", baseline.Ref)
	if stat, err := e.fastGit(ctx, cwd, "diff", "--stat", baseline.Ref); err != nil {
		fmt.Fprintf(&b, "Diff stat unavailable: %v\n", err)
	} else {
		trimmed := strings.TrimSpace(stat)
		if trimmed == "" {
			b.WriteString("Diff stat: no tracked changes since the baseline\n")
		} else {
			fmt.Fprintf(&b, "Diff stat:\n%s\n", clipFastText(trimmed, fastExcerptBytes))
		}
	}
	if names, err := e.fastGit(ctx, cwd, "diff", "--name-status", baseline.Ref); err != nil {
		fmt.Fprintf(&b, "Changed paths unavailable: %v\n", err)
	} else {
		trimmed := strings.TrimSpace(names)
		if trimmed == "" {
			b.WriteString("Changed paths: none since the baseline\n")
		} else {
			fmt.Fprintf(&b, "Changed paths:\n%s\n", clipFastText(trimmed, fastExcerptBytes))
		}
	}
	status, err := e.fastGit(ctx, cwd, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		fmt.Fprintf(&b, "Untracked files unavailable: %v\n", err)
		return b.String()
	}
	untracked := fastNewUntracked(status, baseline.Untracked)
	if len(untracked) == 0 {
		b.WriteString("New untracked files since the baseline: none\n")
	} else {
		fmt.Fprintf(&b, "New untracked files since the baseline:\n%s\n", clipFastText(strings.Join(untracked, "\n"), fastExcerptBytes))
	}
	return b.String()
}

func clipFastText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit], "") + "\n...(truncated)\n"
}
