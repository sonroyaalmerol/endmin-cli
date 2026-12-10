package router

import (
	"cmp"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

const (
	quotaFloor        = 0.0005
	retryAllowance    = 1.05
	unknownQuotaUtil  = 0.5
	unknownQuality    = 0.5
	fallbackReference = 1
	minCost           = 1e-9
	scoreScale        = 100
)

type Candidate struct {
	Key       string
	Info      ports.ModelInfo
	HasInfo   bool
	QuotaUtil float64
	HasQuota  bool
}

type Estimate struct {
	InTokens  int
	OutTokens int
}

type Scored struct {
	Key   string
	Q     float64
	C     float64
	U     float64
	Known bool
	Tier  modelconfig.Tier
}

type ranking struct {
	scored Scored
	priced bool
	window int
}

func ModelName(cfg modelconfig.Router, key string) string {
	if name, ok := cfg.Aliases[key]; ok && name != "" {
		return name
	}
	if _, id, ok := strings.Cut(key, "/"); ok {
		return id
	}
	return key
}

var dateSuffix = regexp.MustCompile(`-(\d{8}|\d{4}-\d{2}-\d{2})$`)
var releaseSuffix = regexp.MustCompile(`-(latest|preview|highspeed)$`)

func nameIndex(snap Snapshot) map[string]string {
	index := make(map[string]string, len(snap.Models))
	for _, name := range slices.Sorted(maps.Keys(snap.Models)) {
		lower := strings.ToLower(name)
		if _, exists := index[lower]; !exists {
			index[lower] = name
		}
	}
	return index
}

func ResolveName(cfg modelconfig.Router, snap Snapshot, key string) (string, bool) {
	return resolveName(cfg, snap, key, nameIndex(snap))
}

func resolveName(cfg modelconfig.Router, snap Snapshot, key string, index map[string]string) (string, bool) {
	names := []string{}
	if alias := cfg.Aliases[key]; alias != "" {
		names = append(names, alias)
	}
	id := key
	if _, rest, ok := strings.Cut(key, "/"); ok {
		id = rest
	}
	names = append(names, id, key[strings.LastIndex(key, "/")+1:])
	for _, name := range names {
		if _, ok := snap.Models[name]; ok {
			return name, true
		}
	}
	for _, name := range names {
		if found, ok := index[strings.ToLower(name)]; ok {
			return found, true
		}
	}
	for _, strip := range []func(string) string{
		func(s string) string { name, _, _ := strings.Cut(s, ":"); return name },
		func(s string) string { return dateSuffix.ReplaceAllString(s, "") },
		func(s string) string { return releaseSuffix.ReplaceAllString(s, "") },
	} {
		for i, name := range names {
			names[i] = strip(strings.ToLower(name))
			if found, ok := index[names[i]]; ok {
				return found, true
			}
		}
	}
	return ModelName(cfg, key), false
}

type ceilingOutcome int

const (
	ceilingNone ceilingOutcome = iota
	ceilingApplied
	ceilingYielded
)

func Rank(cfg modelconfig.Router, snap Snapshot, stage string, dist map[string]float64, cands []Candidate, est Estimate) []Scored {
	out, _, _ := rankCapped(cfg, snap, stage, dist, cands, est)
	return out
}

func rankCapped(cfg modelconfig.Router, snap Snapshot, stage string, dist map[string]float64, cands []Candidate, est Estimate) ([]Scored, ceilingOutcome, []string) {
	index := nameIndex(snap)
	items := make([]ranking, len(cands))
	weights := quotaWeights(cfg, snap, cands, est)
	var priced []float64
	for i, cand := range cands {
		name, _ := resolveName(cfg, snap, cand.Key, index)
		q, known := quality(cfg, snap, cand.Key, name, dist)
		c, ok := cost(cfg, snap, cand, est)
		if w, weighted := weights[cand.Key]; weighted {
			c *= w
		}
		items[i] = ranking{scored: Scored{Key: cand.Key, Q: q, C: c, Known: known, Tier: cfg.Traits(cand.Key).Tier}, priced: ok, window: cand.Info.ContextWindow}
		if ok {
			priced = append(priced, c)
		}
	}
	reference := median(priced)
	if reference <= 0 {
		reference = fallbackReference
	}
	lambda := cfg.LambdaFor(stage)
	for i := range items {
		if !items[i].priced {
			items[i].scored.C = reference
		}
		items[i].scored.U = items[i].scored.Q - lambda*math.Log10(math.Max(items[i].scored.C, minCost)/reference)
	}

	byUtility := func(a, b ranking) int { return cmp.Compare(b.scored.U, a.scored.U) }
	need := max(est.InTokens, 0) + max(est.OutTokens, 0)
	misfit := func(it ranking) int {
		if need <= 0 || it.window == 0 || it.window >= need {
			return 0
		}
		return 1
	}
	var unscored []ranking
	for _, it := range items {
		if !it.scored.Known {
			unscored = append(unscored, it)
		}
	}
	slices.SortStableFunc(unscored, func(a, b ranking) int {
		if byFit := cmp.Compare(misfit(a), misfit(b)); byFit != 0 {
			return byFit
		}
		return byUtility(a, b)
	})
	var unknown []string
	for _, it := range unscored {
		unknown = append(unknown, it.scored.Key)
	}
	kept := items
	if floor := cfg.FloorFor(stage); floor > 0 && len(items) > 0 {
		if passed := slices.DeleteFunc(slices.Clone(items), func(it ranking) bool { return it.scored.Q < floor }); len(passed) > 0 {
			kept = passed
		} else {
			kept = []ranking{bestQuality(items)}
		}
	}
	if need > 0 {
		if fitted := slices.DeleteFunc(slices.Clone(kept), func(it ranking) bool { return it.window > 0 && it.window < need }); len(fitted) > 0 {
			kept = fitted
		}
	}
	outcome := ceilingNone
	if ceiling := cfg.MaxTierFor(stage); ceiling < modelconfig.TierFrontier {
		under := slices.DeleteFunc(slices.Clone(kept), func(it ranking) bool { return it.scored.Tier > ceiling })
		if len(under) == 0 {
			outcome = ceilingYielded
		} else if len(under) < len(kept) {
			kept = under
			outcome = ceilingApplied
		}
	}
	slices.SortStableFunc(kept, func(a, b ranking) int {
		if a.scored.Known != b.scored.Known {
			if a.scored.Known {
				return -1
			}
			return 1
		}
		return byUtility(a, b)
	})
	out := make([]Scored, len(kept))
	for i, it := range kept {
		out[i] = it.scored
	}
	return out, outcome, unknown
}

func Dominated(scored []Scored) []string {
	var out []string
	for i, a := range scored {
		for j, b := range scored {
			if i == j {
				continue
			}
			if b.Q >= a.Q && b.C <= a.C && (b.Q > a.Q || b.C < a.C) {
				out = append(out, a.Key)
				break
			}
		}
	}
	return out
}

func bestQuality(items []ranking) ranking {
	best := 0
	for i := range items {
		if items[i].scored.Q > items[best].scored.Q {
			best = i
		}
	}
	return items[best]
}

func quality(cfg modelconfig.Router, snap Snapshot, key, name string, dist map[string]float64) (float64, bool) {
	total, mass := 0.0, 0.0
	known := false
	for _, label := range slices.Sorted(maps.Keys(dist)) {
		weight := dist[label]
		if weight <= 0 {
			continue
		}
		mass += weight
		score, ok := labelScore(cfg, snap, key, name, label)
		if !ok {
			total += weight * (unknownQuality - cfg.Penalty())
			continue
		}
		known = true
		total += weight * normalized(snap, cfg.Categories[label], score)
	}
	if mass == 0 {
		return unknownQuality - cfg.Penalty(), false
	}
	return total / mass, known
}

func labelScore(cfg modelconfig.Router, snap Snapshot, key, name, label string) (float64, bool) {
	if override, ok := cfg.ScoreOverrides[key][label]; ok {
		return override, true
	}
	categories := cfg.Categories[label]
	if len(categories) == 0 {
		return 0, false
	}
	total, mass := 0.0, 0.0
	for _, category := range slices.Sorted(maps.Keys(categories)) {
		weight := categories[category]
		if weight <= 0 {
			continue
		}
		score, ok := snap.Models[name][category]
		if !ok {
			continue
		}
		total += weight * score
		mass += weight
	}
	if mass == 0 {
		return 0, false
	}
	return total / mass, true
}

func normalized(snap Snapshot, categories map[string]float64, score float64) float64 {
	low := weightedPercentile(snap.P10, categories)
	high := weightedPercentile(snap.P90, categories)
	if math.IsNaN(low) || math.IsNaN(high) || high <= low {
		return clamp01(score / scoreScale)
	}
	return clamp01((score - low) / (high - low))
}

func weightedPercentile(values map[string]float64, categories map[string]float64) float64 {
	total, mass := 0.0, 0.0
	for category, weight := range categories {
		if weight <= 0 {
			continue
		}
		value, ok := values[category]
		if !ok {
			continue
		}
		total += weight * value
		mass += weight
	}
	if mass == 0 {
		return math.NaN()
	}
	return total / mass
}

func cost(cfg modelconfig.Router, snap Snapshot, cand Candidate, est Estimate) (float64, bool) {
	if slices.Contains(cfg.QuotaProviders, availability.ProviderOf(cand.Key)) {
		util := unknownQuotaUtil
		if cand.HasQuota {
			util = clamp01(cand.QuotaUtil)
		}
		return quotaFloor + cfg.ShadowPrice()*util, true
	}
	return listPrice(snap, cand, est)
}

func quotaWeights(cfg modelconfig.Router, snap Snapshot, cands []Candidate, est Estimate) map[string]float64 {
	byModel := make(map[string]float64, len(cands))
	for _, cand := range cands {
		if p, ok := listPrice(snap, cand, est); ok {
			if _, seen := byModel[modelID(cand.Key)]; !seen {
				byModel[modelID(cand.Key)] = p
			}
		}
	}
	listed := make(map[string]float64, len(cands))
	var prices []float64
	for _, cand := range cands {
		if !slices.Contains(cfg.QuotaProviders, availability.ProviderOf(cand.Key)) {
			continue
		}
		p, ok := listPrice(snap, cand, est)
		if !ok {
			p, ok = byModel[modelID(cand.Key)]
		}
		if ok {
			listed[cand.Key] = p
			prices = append(prices, p)
		}
	}
	reference := median(prices)
	if reference <= 0 {
		return nil
	}
	for key, p := range listed {
		listed[key] = p / reference
	}
	return listed
}

func modelID(key string) string {
	id, _, _ := strings.Cut(key[strings.LastIndexByte(key, '/')+1:], ":")
	return dateSuffix.ReplaceAllString(strings.ToLower(id), "")
}

func listPrice(snap Snapshot, cand Candidate, est Estimate) (float64, bool) {
	info, hasInfo := cand.Info, cand.HasInfo && (cand.Info.CostIn > 0 || cand.Info.CostOut > 0)
	if !hasInfo {
		if price, ok := snap.Prices[cand.Key]; ok && (price.In > 0 || price.Out > 0) {
			info, hasInfo = ports.ModelInfo{CostIn: price.In, CostOut: price.Out}, true
		}
	}
	if !hasInfo {
		return 0, false
	}
	tokens := float64(max(est.InTokens, 0))*info.CostIn + float64(max(est.OutTokens, 0))*info.CostOut
	return tokens / 1e6 * retryAllowance, true
}

func median(values []float64) float64 {
	if len(values) == 0 {
		return fallbackReference
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}

func clamp01(v float64) float64 {
	return math.Max(0, math.Min(1, v))
}
