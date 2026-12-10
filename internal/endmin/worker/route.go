package worker

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/router"
)

const (
	RouterStageExecute  = "execute"
	RouterStageDiscover = "discover"
	RouterStageReview   = "review"
)

type routeTask struct {
	key      string
	stage    string
	attempts int
	exclude  map[string]bool
	raised   modelconfig.Router
}

func (d Deps) routingEnabled() bool {
	return d.Escalator != nil && d.Config.Models.RouterConfig().Enabled
}

func (d Deps) reviewRoutingEnabled() bool {
	return d.routingEnabled() || d.Escalator != nil && d.Config.Models.RouterConfig().Decider != ""
}

func (d Deps) routeTask(runID, stage, prompt string, keys []string) routeTask {
	cfg := d.Config.Models.RouterConfig()
	task := routeTask{stage: stage, key: router.TaskKey(runID, stage, prompt)}
	task.raised, task.exclude, task.attempts = d.Escalator.Prepare(cfg, task.key, stage, keys)
	return task
}

func (t routeTask) decide(ctx context.Context, d Deps, meter *availability.Meter, prompt string, keys []string) router.Decision {
	deps := router.Deps{
		Cfg:        t.raised,
		Models:     d.Host,
		AgentDir:   d.Store.AgentDir,
		Classifier: d.Classifier,
	}
	if meter != nil {
		deps.Quota = meter.Utilization
	}
	return router.Order(ctx, deps, t.stage, prompt, workerCandidates(t.raised, keys))
}

func (t routeTask) notes(decision router.Decision) []string {
	notes := slices.Clone(decision.Notes)
	if t.attempts == 0 {
		return notes
	}
	note := fmt.Sprintf(RouterRetryFmt, t.attempts, t.raised.FloorFor(t.stage), t.raised.MaxTierFor(t.stage))
	if len(t.exclude) > 0 {
		demoted := make([]string, 0, len(t.exclude))
		for key := range t.exclude {
			demoted = append(demoted, key)
		}
		slices.Sort(demoted)
		note += fmt.Sprintf(RouterDemotedFmt, strings.Join(demoted, ", "))
	}
	return append(notes, note)
}

func (t routeTask) record(d Deps, model string) {
	d.Escalator.Record(t.key, model)
}

func workerCandidates(cfg modelconfig.Router, keys []string) []string {
	if len(cfg.WorkerCandidates) == 0 {
		return keys
	}
	var kept []string
	for _, key := range keys {
		if slices.ContainsFunc(cfg.WorkerCandidates, func(pattern string) bool { return modelconfig.MatchKey(pattern, key) }) {
			kept = append(kept, key)
		}
	}
	if len(kept) == 0 {
		return keys
	}
	return kept
}

func candidateKeys(candidates []availability.Candidate) []string {
	keys := make([]string, 0, len(candidates))
	for _, cand := range candidates {
		keys = append(keys, cand.Key)
	}
	return keys
}

func dropExcluded(candidates []availability.Candidate, excluded []string) []availability.Candidate {
	if len(excluded) == 0 {
		return candidates
	}
	out := make([]availability.Candidate, 0, len(candidates))
	for _, cand := range candidates {
		if !slices.Contains(excluded, cand.Key) {
			out = append(out, cand)
		}
	}
	return out
}

func keepKeys(candidates []availability.Candidate, keys []string) []availability.Candidate {
	var kept []availability.Candidate
	for _, cand := range candidates {
		if slices.Contains(keys, cand.Key) {
			kept = append(kept, cand)
		}
	}
	return kept
}

func orderCandidates(candidates []availability.Candidate, order []string) []availability.Candidate {
	byKey := make(map[string]availability.Candidate, len(candidates))
	for _, cand := range candidates {
		byKey[cand.Key] = cand
	}
	out := make([]availability.Candidate, 0, len(candidates))
	for _, key := range order {
		if cand, ok := byKey[key]; ok {
			out = append(out, cand)
			delete(byKey, key)
		}
	}
	for _, key := range candidateKeys(candidates) {
		if cand, ok := byKey[key]; ok {
			out = append(out, cand)
		}
	}
	return out
}

func firstReady(ctx context.Context, candidates []availability.Candidate, notes []string) (string, []string, error) {
	for _, cand := range candidates {
		avail, err := cand.Availability(ctx)
		if err != nil {
			return "", notes, err
		}
		if avail.Status == availability.StatusReady {
			return cand.Key, notes, nil
		}
		notes = append(notes, fmt.Sprintf("%s: %s", cand.Key, avail.Detail))
	}
	return "", notes, nil
}

func routerSuffix(notes []string) string {
	if len(notes) == 0 {
		return ""
	}
	return fmt.Sprintf(RouterNoteFmt, strings.Join(notes, "; "))
}
