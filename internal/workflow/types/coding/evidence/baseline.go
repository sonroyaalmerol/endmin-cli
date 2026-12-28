package evidence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/checks"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

func reusableBaseline(report checks.Report) bool {
	return len(report.Results) > 0 && !slices.ContainsFunc(report.Results, checks.Result.Incomplete)
}

func (r *Recorder) rememberBaseline(cwd, head, commandKey string, report checks.Report) {
	if !reusableBaseline(report) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.baselines == nil {
		r.baselines = map[string]checks.Report{}
	}
	r.baselines[baselineKey(cwd, head, commandKey)] = report
}

func baselineKey(cwd, head, commandKey string) string {
	return cwd + "\x00" + head + "\x00" + commandKey
}

func baselineCommandKey(list []checks.Check) string {
	commands := commandsOf(list)
	slices.Sort(commands)
	sum := sha256.Sum256([]byte("v3\n" + strings.Join(commands, "\n")))
	return hex.EncodeToString(sum[:])[:16]
}

func (r *Recorder) lookupBaseline(runID, cwd, head, commandKey string) (checks.Report, bool) {
	if head == "" {
		return checks.Report{}, false
	}
	key := baselineKey(cwd, head, commandKey)
	r.mu.Lock()
	if r.baselines != nil {
		if report, ok := r.baselines[key]; ok {
			r.mu.Unlock()
			return report, true
		}
	}
	r.mu.Unlock()
	ids := []string{runID}
	if entries, err := r.cfg.Store.ReadDir(r.cfg.Store.RunsDir()); err == nil {
		for _, entry := range entries {
			if entry.IsDir() && entry.Name() != runID {
				ids = append(ids, entry.Name())
			}
		}
	}
	for _, id := range ids {
		if id != runID {
			data, err := r.cfg.Store.ReadFile(filepath.Join(r.cfg.Store.RunDir(id), "cwd.txt"))
			if err != nil || strings.TrimSpace(string(data)) != cwd {
				continue
			}
		}
		if report, ok := r.readBaseline(id, head, commandKey); ok {
			r.rememberBaseline(cwd, head, commandKey, report)
			return report, true
		}
	}
	return checks.Report{}, false
}

func (r *Recorder) readBaseline(id, head, commandKey string) (checks.Report, bool) {
	dir := r.evidenceDir(id)
	entries, err := r.cfg.Store.ReadDir(dir)
	if err != nil {
		return checks.Report{}, false
	}
	var best checks.Report
	found := false
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, "-"+evidenceKindBaseline+evidenceRecordExt) {
			continue
		}
		data, err := r.cfg.Store.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var rec evidenceRecord
		if err := json.Unmarshal(data, &rec); err != nil || rec.Head != head || rec.CommandKey != commandKey || rec.Report == nil || rec.Timed || !reusableBaseline(*rec.Report) {
			continue
		}
		best = *rec.Report
		found = true
	}
	return best, found
}

func (r *Recorder) approveProjectChecks(ctx context.Context, marker spec.Marker, list []checks.Check) (bool, error) {
	if !checks.HasProject(list) {
		return true, nil
	}
	path := filepath.Join(r.evidenceDir(marker.ID), evidenceApprovalName)
	if _, err := r.cfg.Store.Stat(path); err == nil {
		return true, nil
	}
	if marker.Stage != workflow.StageExecute {
		return false, nil
	}
	approved := true
	if r.cfg.HasUI != nil && r.cfg.HasUI() {
		choice, ok := r.cfg.Select(risk.With(ctx, risk.Medium), "Run project checks from .endmin/checks.json?", []string{approvalRunOption, approvalSkipOption})
		approved = ok && choice == approvalRunOption
	}
	if !approved {
		return false, nil
	}
	record, err := json.Marshal(map[string]any{"run": marker.ID, "checks": checks.Names(list), "approved": true})
	if err != nil {
		return false, err
	}
	if err := r.cfg.Store.WriteFile(path, record, 0o600); err != nil {
		return false, err
	}
	return true, nil
}

func (r *Recorder) impactedChecks(ctx context.Context, cwd string, list []checks.Check) []checks.Check {
	if !slices.ContainsFunc(list, func(check checks.Check) bool { return check.Kind == checks.CheckTest }) {
		return list
	}
	diff, err := r.cfg.PendingDiff(ctx, cwd)
	if err != nil || strings.TrimSpace(diff) == "" {
		return list
	}
	graph, err := codegraph.Build(ctx, cwd, r.cfg.CodeGraphOptions())
	if err != nil {
		return list
	}
	return checks.Focus{Root: cwd, Graph: r.cfg.CodeGraphOptions()}.Impacted(ctx, graph, diff, list)
}

func (r *Recorder) diffCoverage(ctx context.Context, cwd, profile string) *checks.DiffCoverageResult {
	diff, err := r.cfg.PendingDiff(ctx, cwd)
	if err != nil || strings.TrimSpace(diff) == "" {
		return nil
	}
	graph, err := codegraph.Build(ctx, cwd, r.cfg.CodeGraphOptions())
	if err != nil {
		return nil
	}
	result := checks.DiffCoverage(profile, diff, graph)
	return &result
}

func commandsOf(list []checks.Check) []string {
	out := make([]string, 0, len(list))
	for _, check := range list {
		command := strings.Join(check.Argv, " ")
		if check.Dir != "" {
			command = fmt.Sprintf("in %q: %s", check.Dir, command)
		}
		out = append(out, command)
	}
	return out
}
