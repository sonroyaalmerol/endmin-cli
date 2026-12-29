package metrics

import (
	"cmp"
	"encoding/json"
	"slices"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// Tally adds up the records of one slice of the history: a model, a model in
// a stage, a language. Its ratios are the evidence of what to improve.
type Tally struct {
	Units            int           `json:"units"`
	Calls            int64         `json:"calls"`
	FailedCalls      int64         `json:"failedCalls"`
	Retries          int64         `json:"retries"`
	Failovers        int64         `json:"failovers"`
	PromptTokens     int64         `json:"promptTokens"`
	CompletionTokens int64         `json:"completionTokens"`
	ReasoningTokens  int64         `json:"reasoningTokens"`
	CacheReadTokens  int64         `json:"cacheReadTokens"`
	CostUSD          float64       `json:"costUsd"`
	Duration         time.Duration `json:"duration"`
	TTFT             time.Duration `json:"ttft"`
	TTFTCount        int64         `json:"ttftCount"`
	Compactions      int64         `json:"compactions"`
	ToolCalls        int64         `json:"toolCalls"`
	ToolErrors       int64         `json:"toolErrors"`
	ToolDenied       int64         `json:"toolDenied"`
	SkillReads       int64         `json:"skillReads"`
	ScopeDrifts      int64         `json:"scopeDrifts"`
	PolicyBlocks     int64         `json:"policyBlocks"`
	HandoffsAccepted int64         `json:"handoffsAccepted"`
	HandoffsRejected int64         `json:"handoffsRejected"`
	ChecksPassed     int64         `json:"checksPassed"`
	ChecksFailed     int64         `json:"checksFailed"`
	// LengthStops are turns cut off at the output limit.
	LengthStops int64 `json:"lengthStops"`
	// Turns are the turns whose end was recorded.
	Turns int64 `json:"turns"`
	units map[string]struct{}
	// SkillUnits counts distinct runs or standalone sessions with a successful read.
	SkillUnits int `json:"skillUnits"`
	skillUnits map[string]struct{}

	DuplicateCalls   int64         `json:"duplicateCalls"`
	RecoveryReads    int64         `json:"recoveryReads"`
	DiscoveryCalls   int64         `json:"discoveryCalls"`
	FirstEdits       int64         `json:"firstEdits"`
	FirstEditTime    time.Duration `json:"firstEditTime"`
	FreshHandoffs    int64         `json:"freshHandoffs"`
	UnfreshHandoffs  int64         `json:"unfreshHandoffs"`
	Rework           int64         `json:"rework"`
	Steers           int64         `json:"steers"`
	Recoveries       int64         `json:"recoveries"`
	RecoveriesDone   int64         `json:"recoveriesDone"`
	TasksDone        int64         `json:"tasksDone"`
	SystemBytes      int64         `json:"systemBytes"`
	SchemaBytes      int64         `json:"schemaBytes"`
	DialogueBytes    int64         `json:"dialogueBytes"`
	ToolResultsBytes int64         `json:"toolResultsBytes"`
}

func ratio(part, whole int64) float64 {
	if whole <= 0 {
		return 0
	}
	return float64(part) / float64(whole)
}

func (t Tally) CallFailRate() float64  { return ratio(t.FailedCalls, t.Calls) }
func (t Tally) ToolErrorRate() float64 { return ratio(t.ToolErrors, t.ToolCalls) }
func (t Tally) ToolDenyRate() float64  { return ratio(t.ToolDenied+t.PolicyBlocks, t.ToolCalls) }
func (t Tally) CheckPassRate() float64 { return ratio(t.ChecksPassed, t.ChecksPassed+t.ChecksFailed) }
func (t Tally) LengthStopRate() float64 {
	return ratio(t.LengthStops, t.Turns)
}

// HandoffAcceptRate is the share of stage handoffs the workflow took at once.
func (t Tally) HandoffAcceptRate() float64 {
	return ratio(t.HandoffsAccepted, t.HandoffsAccepted+t.HandoffsRejected)
}

// DriftPer100Tools is how often the scope judge found the model off its stage,
// per hundred tool calls.
func (t Tally) DriftPer100Tools() float64 {
	return 100 * ratio(t.ScopeDrifts, t.ToolCalls)
}

func (t Tally) AvgTTFT() time.Duration {
	if t.TTFTCount == 0 {
		return 0
	}
	return t.TTFT / time.Duration(t.TTFTCount)
}

func (t Tally) TokensPerSecond() float64 {
	if s := t.Duration.Seconds(); s > 0 {
		return float64(t.CompletionTokens) / s
	}
	return 0
}

// CostPerHandoff is what one accepted handoff cost, the price of progress.
func (t Tally) CostPerHandoff() float64 {
	if t.HandoffsAccepted == 0 {
		return 0
	}
	return t.CostUSD / float64(t.HandoffsAccepted)
}

func (t Tally) AvgFirstEdit() time.Duration {
	if t.FirstEdits == 0 {
		return 0
	}
	return t.FirstEditTime / time.Duration(t.FirstEdits)
}

func (t Tally) FreshRate() float64 {
	return ratio(t.FreshHandoffs, t.FreshHandoffs+t.UnfreshHandoffs)
}

func (t Tally) CostPerTask() float64 {
	if t.TasksDone == 0 {
		return 0
	}
	return t.CostUSD / float64(t.TasksDone)
}

// Score is a 0 to 100 summary of how well a model works in this harness: the
// weighted mean of handoff acceptance (3), check passes (2), tool calls
// without error (2), staying in scope (2, zero at 10 drifts per 100 tool
// calls) and calls without failure (1). A part with no samples is left out,
// so a score on a handful of records says little: read it with Units.
func (t Tally) Score() float64 {
	var sum, weight float64
	part := func(w, value float64, sampled bool) {
		if sampled {
			sum += w * value
			weight += w
		}
	}
	part(3, t.HandoffAcceptRate(), t.HandoffsAccepted+t.HandoffsRejected > 0)
	part(2, t.CheckPassRate(), t.ChecksPassed+t.ChecksFailed > 0)
	part(2, 1-t.ToolErrorRate(), t.ToolCalls > 0)
	part(2, 1-min(t.DriftPer100Tools()/10, 1), t.ToolCalls > 0)
	part(1, 1-t.CallFailRate(), t.Calls > 0)
	if weight == 0 {
		return 0
	}
	return 100 * sum / weight
}

func (t *Tally) seen(unit string) {
	if unit == "" {
		return
	}
	if t.units == nil {
		t.units = map[string]struct{}{}
	}
	t.units[unit] = struct{}{}
	t.Units = len(t.units)
}

// ModelRow is one model's tally.
type ModelRow struct {
	Model string `json:"model"`
	Tally
}

// ModelStageRow is one model's tally in one stage.
type ModelStageRow struct {
	Model string `json:"model"`
	Stage string `json:"stage"`
	Tally
}

// CountRow is a count under a key.
type CountRow struct {
	Key   string `json:"key"`
	Count int64  `json:"count"`
}

// ToolModelRow is how one model used one tool.
type ToolModelRow struct {
	Model  string `json:"model"`
	Calls  int64  `json:"calls"`
	Errors int64  `json:"errors"`
	Denied int64  `json:"denied"`
}

func (r ToolModelRow) ErrorRate() float64 { return ratio(r.Errors, r.Calls) }

// ToolRow is one tool across every model.
type ToolRow struct {
	Tool        string         `json:"tool"`
	Calls       int64          `json:"calls"`
	Errors      int64          `json:"errors"`
	Denied      int64          `json:"denied"`
	Duration    time.Duration  `json:"duration"`
	ResultBytes int64          `json:"resultBytes"`
	ByModel     []ToolModelRow `json:"byModel"`
	Reasons     []CountRow     `json:"reasons,omitempty"`
}

func (r ToolRow) ErrorRate() float64 { return ratio(r.Errors, r.Calls) }

// SkillRow is one skill and the models that read it.
type SkillRow struct {
	Skill       string     `json:"skill"`
	Reads       int64      `json:"reads"`
	Failed      int64      `json:"failed"`
	Invocations int64      `json:"invocations"`
	ByModel     []CountRow `json:"byModel"`
}

// EventRow counts one kind and subject of harness event for a model in a
// stage.
type EventRow struct {
	Kind    string `json:"kind"`
	Subject string `json:"subject,omitempty"`
	Model   string `json:"model"`
	Stage   string `json:"stage,omitempty"`
	Count   int64  `json:"count"`
}

// Environment dimensions an EnvRow splits by.
const (
	DimLanguage = "language"
	DimOS       = "os"
	DimProject  = "project"
	DimWorkflow = "workflow"
	DimVersion  = "version"
)

// EnvRow is the tally of the runs and sessions of one environment, such as
// the language Go or the system linux/amd64.
type EnvRow struct {
	Dimension string `json:"dimension"`
	Value     string `json:"value"`
	Tally
}

// Insights is the whole history folded into the tallies that answer which
// model works best, which tools and skills each uses and fails at, where each
// leaves its stage, and how all of it differs by environment.
type Insights struct {
	Since        time.Time       `json:"since,omitzero"`
	Until        time.Time       `json:"until,omitzero"`
	Units        int             `json:"units"`
	Total        Tally           `json:"total"`
	Models       []ModelRow      `json:"models"`
	ModelStages  []ModelStageRow `json:"modelStages"`
	Tools        []ToolRow       `json:"tools"`
	Skills       []SkillRow      `json:"skills"`
	Events       []EventRow      `json:"events"`
	Environments []EnvRow        `json:"environments"`
}

// UnknownLabel stands for a model, stage or environment no record named.
const UnknownLabel = "unknown"

// ModelLabel is a model as insights name it: provider/model.
func ModelLabel(provider, model string) string {
	switch {
	case model == "":
		return UnknownLabel
	case provider == "":
		return model
	default:
		return provider + "/" + model
	}
}

// unitOf is the run, or the session outside a run, a record belongs to.
func unitOf(scope CallScope) string {
	if scope.RunID != "" {
		return "r/" + scope.RunID
	}
	if scope.SessionID != "" {
		return "s/" + scope.SessionID
	}
	return ""
}

type insightBuilder struct {
	out       Insights
	models    map[string]*Tally
	stages    map[[2]string]*Tally
	tools     map[string]*ToolRow
	toolModel map[[2]string]*ToolModelRow
	reasons   map[[2]string]int64
	skills    map[string]*SkillRow
	skillUse  map[[2]string]int64
	events    map[EventRow]int64
	envs      map[[2]string]*Tally
	infos     map[string]RunInfo
	units     map[string]struct{}
	// last is the model of the latest call of each session or worker, for
	// the records that name none, such as those of older versions.
	last map[string]modelRef
}

// BuildInsights folds envelopes, of any number of runs, sessions and
// projects, oldest first, into Insights. Malformed records are skipped.
func BuildInsights(envelopes []Envelope) Insights {
	b := insightBuilder{
		models:    map[string]*Tally{},
		stages:    map[[2]string]*Tally{},
		tools:     map[string]*ToolRow{},
		toolModel: map[[2]string]*ToolModelRow{},
		reasons:   map[[2]string]int64{},
		skills:    map[string]*SkillRow{},
		skillUse:  map[[2]string]int64{},
		events:    map[EventRow]int64{},
		envs:      map[[2]string]*Tally{},
		infos:     map[string]RunInfo{},
		units:     map[string]struct{}{},
		last:      map[string]modelRef{},
	}
	for _, env := range envelopes {
		if env.Kind != kindRunInfo {
			continue
		}
		var runInfo RunInfo
		if unit := unitOf(env.Scope); unit != "" && json.Unmarshal(env.Data, &runInfo) == nil {
			b.infos[unit] = runInfo
		}
	}
	for _, env := range envelopes {
		b.add(env)
	}
	return b.finish()
}

// tallies are the tallies a record of model in scope adds to.
func (b *insightBuilder) tallies(scope CallScope, model string) []*Tally {
	unit := unitOf(scope)
	if unit != "" {
		b.units[unit] = struct{}{}
	}
	stage := cmp.Or(scope.Stage, UnknownLabel)
	out := []*Tally{&b.out.Total, b.get(b.models, model), b.getPair(b.stages, [2]string{model, stage})}
	if info, ok := b.infos[unit]; ok {
		add := func(dim, value string) {
			if value != "" {
				out = append(out, b.getPair(b.envs, [2]string{dim, value}))
			}
		}
		for _, lang := range info.Languages {
			add(DimLanguage, lang)
		}
		if info.OS != "" {
			add(DimOS, info.OS+"/"+info.Arch)
		}
		add(DimProject, info.Project)
		add(DimWorkflow, info.Workflow)
		add(DimVersion, info.Version)
	}
	for _, t := range out {
		t.seen(unit)
	}
	return out
}

func (b *insightBuilder) get(m map[string]*Tally, key string) *Tally {
	t := m[key]
	if t == nil {
		t = &Tally{}
		m[key] = t
	}
	return t
}

func (b *insightBuilder) getPair(m map[[2]string]*Tally, key [2]string) *Tally {
	t := m[key]
	if t == nil {
		t = &Tally{}
		m[key] = t
	}
	return t
}

func (b *insightBuilder) observe(at time.Time) {
	if at.IsZero() {
		return
	}
	if b.out.Since.IsZero() || at.Before(b.out.Since) {
		b.out.Since = at
	}
	if at.After(b.out.Until) {
		b.out.Until = at
	}
}

func (b *insightBuilder) add(env Envelope) {
	scope := env.Scope
	switch env.Kind {
	case "call":
		var r CallRecord
		if json.Unmarshal(env.Data, &r) != nil {
			return
		}
		b.observe(env.Timestamp)
		if r.RequestModel != "" {
			b.last[modelKey(scope)] = modelRef{provider: r.Provider, model: r.RequestModel}
		}
		for _, t := range b.tallies(scope, ModelLabel(r.Provider, r.RequestModel)) {
			t.Calls++
			if r.Error != "" {
				t.FailedCalls++
			}
			t.PromptTokens += max(r.PromptTokens, 0)
			t.CompletionTokens += max(r.CompletionTokens, 0)
			t.ReasoningTokens += max(r.ReasoningTokens, 0)
			t.CacheReadTokens += max(r.CacheReadTokens, 0)
			t.CostUSD += r.Cost.Total
			t.SystemBytes += r.Context.System
			t.SchemaBytes += r.Context.Schemas
			t.DialogueBytes += r.Context.Dialogue
			t.ToolResultsBytes += r.Context.ToolResults
			t.Duration += r.Duration
			if r.TTFT > 0 {
				t.TTFT += r.TTFT
				t.TTFTCount++
			}
		}
	case "retry":
		var r RetryRecord
		if json.Unmarshal(env.Data, &r) != nil {
			return
		}
		for _, t := range b.tallies(scope, ModelLabel(r.Provider, r.RequestModel)) {
			t.Retries++
		}
	case "failover":
		var r FailoverRecord
		if json.Unmarshal(env.Data, &r) != nil {
			return
		}
		for _, t := range b.tallies(scope, ModelLabel(r.FromProvider, r.FromModel)) {
			t.Failovers++
		}
	case "compaction":
		var r CompactionRecord
		if json.Unmarshal(env.Data, &r) != nil {
			return
		}
		if r.Model == "" {
			ref := b.last[modelKey(scope)]
			r.Provider, r.Model = ref.provider, ref.model
		}
		for _, t := range b.tallies(scope, ModelLabel(r.Provider, r.Model)) {
			t.Compactions++
		}
	case "tool":
		var r ToolRecord
		if json.Unmarshal(env.Data, &r) != nil {
			return
		}
		if r.Model == "" {
			ref := b.last[modelKey(scope)]
			r.Provider, r.Model = ref.provider, ref.model
		}
		r.fillSkill()
		b.addTool(scope, r)
	case "event":
		var r HarnessEvent
		if json.Unmarshal(env.Data, &r) != nil {
			return
		}
		if r.Model == "" {
			ref := b.last[modelKey(scope)]
			r.Provider, r.Model = ref.provider, ref.model
		}
		b.addEvent(scope, r)
	}
}

func (b *insightBuilder) addTool(scope CallScope, r ToolRecord) {
	model := ModelLabel(r.Provider, r.Model)
	for _, t := range b.tallies(scope, model) {
		t.ToolCalls++
		switch r.Repeat {
		case RepeatDuplicate:
			t.DuplicateCalls++
		case RepeatRecovery:
			t.RecoveryReads++
		}
		if r.Phase == PhaseBeforeEdit {
			t.DiscoveryCalls++
		}
		if r.FirstEdit {
			t.FirstEdits++
			t.FirstEditTime += r.SinceStart
		}
		switch r.Status {
		case ToolError:
			t.ToolErrors++
		case ToolDenied:
			t.ToolDenied++
		}
		if r.skillRead() {
			t.SkillReads++
			if unit := unitOf(scope); unit != "" {
				if t.skillUnits == nil {
					t.skillUnits = make(map[string]struct{})
				}
				t.skillUnits[unit] = struct{}{}
				t.SkillUnits = len(t.skillUnits)
			}
		}
	}
	name := cmp.Or(r.Name, UnknownLabel)
	row := b.tools[name]
	if row == nil {
		row = &ToolRow{Tool: name}
		b.tools[name] = row
	}
	cell := b.toolModel[[2]string{name, model}]
	if cell == nil {
		cell = &ToolModelRow{Model: model}
		b.toolModel[[2]string{name, model}] = cell
	}
	row.Calls++
	cell.Calls++
	row.Duration += r.Duration
	row.ResultBytes += r.ResultBytes
	if r.Reason != "" {
		b.reasons[[2]string{name, r.Reason}]++
	}
	switch r.Status {
	case ToolError:
		row.Errors++
		cell.Errors++
	case ToolDenied:
		row.Denied++
		cell.Denied++
	}
	if r.Skill != "" {
		skill := b.skill(r.Skill)
		if !r.skillRead() {
			skill.Failed++
			return
		}
		skill.Reads++
		b.skillUse[[2]string{r.Skill, model}]++
	}
}

func (b *insightBuilder) skill(name string) *SkillRow {
	if b.skills[name] == nil {
		b.skills[name] = &SkillRow{Skill: name}
	}
	return b.skills[name]
}

func (b *insightBuilder) addEvent(scope CallScope, r HarnessEvent) {
	if r.Kind == EventSkillInvoked && r.Subject != "" {
		b.skill(r.Subject).Invocations++
	}
	model := ModelLabel(r.Provider, r.Model)
	b.events[EventRow{Kind: r.Kind, Subject: r.Subject, Model: model, Stage: scope.Stage}]++
	for _, t := range b.tallies(scope, model) {
		switch r.Kind {
		case EventScopeDrift:
			t.ScopeDrifts++
		case EventPolicyBlock:
			t.PolicyBlocks++
		case EventHandoffAccepted:
			t.HandoffsAccepted++
			switch r.Verification {
			case VerificationFresh:
				t.FreshHandoffs++
			case VerificationStale, VerificationUnchecked:
				t.UnfreshHandoffs++
			}
		case EventHandoffRejected:
			t.HandoffsRejected++
			t.Rework++
		case EventRecovery:
			t.Rework++
		case EventSteering:
			t.Steers++
		case EventRunFinished:
			done := r.Subject == string(spec.OutcomeDone)
			if done {
				t.TasksDone++
			}
			if r.Recovered {
				t.Recoveries++
				if done {
					t.RecoveriesDone++
				}
			}
		case EventCheck:
			if r.Subject == CheckFailed {
				t.ChecksFailed++
			} else {
				t.ChecksPassed++
			}
		case EventTurnEnd:
			t.Turns++
			if r.Subject == StopMaxTokens {
				t.LengthStops++
			}
		}
	}
}

// StopMaxTokens is the stop reason of a turn cut off at its output limit.
const StopMaxTokens = "max_tokens"

func (b *insightBuilder) finish() Insights {
	out := b.out
	out.Units = len(b.units)
	for model, t := range b.models {
		out.Models = append(out.Models, ModelRow{Model: model, Tally: *t})
	}
	slices.SortFunc(out.Models, func(x, y ModelRow) int {
		return cmp.Or(cmp.Compare(y.Calls+y.ToolCalls, x.Calls+x.ToolCalls), cmp.Compare(x.Model, y.Model))
	})
	for key, t := range b.stages {
		out.ModelStages = append(out.ModelStages, ModelStageRow{Model: key[0], Stage: key[1], Tally: *t})
	}
	slices.SortFunc(out.ModelStages, func(x, y ModelStageRow) int {
		return cmp.Or(cmp.Compare(x.Model, y.Model), cmp.Compare(x.Stage, y.Stage))
	})
	for key, cell := range b.toolModel {
		row := b.tools[key[0]]
		row.ByModel = append(row.ByModel, *cell)
	}
	for key, n := range b.reasons {
		row := b.tools[key[0]]
		row.Reasons = append(row.Reasons, CountRow{Key: key[1], Count: n})
	}
	for _, row := range b.tools {
		sortCounts(row.Reasons)
		slices.SortFunc(row.ByModel, func(x, y ToolModelRow) int {
			return cmp.Or(cmp.Compare(y.Calls, x.Calls), cmp.Compare(x.Model, y.Model))
		})
		out.Tools = append(out.Tools, *row)
	}
	slices.SortFunc(out.Tools, func(x, y ToolRow) int {
		return cmp.Or(cmp.Compare(y.Calls, x.Calls), cmp.Compare(x.Tool, y.Tool))
	})
	for key, n := range b.skillUse {
		row := b.skills[key[0]]
		row.ByModel = append(row.ByModel, CountRow{Key: key[1], Count: n})
	}
	for _, row := range b.skills {
		sortCounts(row.ByModel)
		out.Skills = append(out.Skills, *row)
	}
	slices.SortFunc(out.Skills, func(x, y SkillRow) int {
		return cmp.Or(cmp.Compare(y.Reads, x.Reads), cmp.Compare(y.Invocations, x.Invocations), cmp.Compare(y.Failed, x.Failed), cmp.Compare(x.Skill, y.Skill))
	})
	for row, n := range b.events {
		row.Count = n
		out.Events = append(out.Events, row)
	}
	slices.SortFunc(out.Events, func(x, y EventRow) int {
		return cmp.Or(cmp.Compare(y.Count, x.Count), cmp.Compare(x.Kind, y.Kind), cmp.Compare(x.Subject, y.Subject),
			cmp.Compare(x.Model, y.Model), cmp.Compare(x.Stage, y.Stage))
	})
	for key, t := range b.envs {
		out.Environments = append(out.Environments, EnvRow{Dimension: key[0], Value: key[1], Tally: *t})
	}
	slices.SortFunc(out.Environments, func(x, y EnvRow) int {
		return cmp.Or(cmp.Compare(x.Dimension, y.Dimension), cmp.Compare(y.Units, x.Units), cmp.Compare(x.Value, y.Value))
	})
	return out
}

func sortCounts(rows []CountRow) {
	slices.SortFunc(rows, func(x, y CountRow) int {
		return cmp.Or(cmp.Compare(y.Count, x.Count), cmp.Compare(x.Key, y.Key))
	})
}
