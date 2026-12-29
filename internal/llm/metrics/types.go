package metrics

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// SplitModelRef splits a "provider/id" model key on its first slash; a key
// without one carries the model only.
func SplitModelRef(ref string) (provider, model string) {
	provider, model, ok := strings.Cut(ref, "/")
	if !ok {
		return "", ref
	}
	return provider, model
}

// Attrs are the bounded labels of a metric series. Run and session ids are
// deliberately absent: they belong in CallScope, not in a metric label set.
type Attrs struct {
	Provider          string
	RequestModel      string
	ResponseModel     string
	Operation         string
	Stage             string
	Role              string
	FinishReason      string
	ServiceTier       string
	TokenType         string
	CostComponent     string
	RetryReason       string
	CompactionTrigger string
	CacheTransition   string
	ToolStatus        string
	ToolName          string
	Skill             string
	EventKind         string
	EventSubject      string
	ToolClass         string
	Outcome           string
	ContextPart       string
}

// Labels returns the non-empty attributes under their canonical OTel GenAI and
// endmin names.
func (a Attrs) Labels() map[string]string {
	out := map[string]string{}
	put := func(key, value string) {
		if value != "" {
			out[key] = value
		}
	}
	put("gen_ai.provider.name", a.Provider)
	put("gen_ai.request.model", a.RequestModel)
	put("gen_ai.response.model", a.ResponseModel)
	put("gen_ai.operation.name", a.Operation)
	put(labelStage, a.Stage)
	put(labelRole, a.Role)
	put("endmin.finish_reason", a.FinishReason)
	put("endmin.service_tier", a.ServiceTier)
	put("gen_ai.token.type", a.TokenType)
	put("endmin.cost.component", a.CostComponent)
	put("endmin.retry_reason", a.RetryReason)
	put("endmin.compaction_trigger", a.CompactionTrigger)
	put("endmin.cache_transition", a.CacheTransition)
	put("endmin.tool_status", a.ToolStatus)
	put("gen_ai.tool.name", a.ToolName)
	put("endmin.skill", a.Skill)
	put("endmin.event.kind", a.EventKind)
	put("endmin.event.subject", a.EventSubject)
	put("endmin.tool_class", a.ToolClass)
	put(labelOutcome, a.Outcome)
	put("endmin.context.part", a.ContextPart)
	return out
}

// CallRecord is one completed or failed model API call.
type CallRecord struct {
	Provider           string             `json:"provider,omitempty"`
	RequestModel       string             `json:"requestModel,omitempty"`
	ResponseModel      string             `json:"responseModel,omitempty"`
	FinishReason       string             `json:"finishReason,omitempty"`
	ServiceTier        string             `json:"serviceTier,omitempty"`
	Error              string             `json:"error,omitempty"`
	StatusCode         int                `json:"statusCode,omitempty"`
	PromptTokens       int64              `json:"promptTokens,omitempty"`
	CompletionTokens   int64              `json:"completionTokens,omitempty"`
	ReasoningTokens    int64              `json:"reasoningTokens,omitempty"`
	CacheReadTokens    int64              `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens   int64              `json:"cacheWriteTokens,omitempty"`
	CacheWrite5mTokens int64              `json:"cacheWrite5mTokens,omitempty"`
	CacheWrite1hTokens int64              `json:"cacheWrite1hTokens,omitempty"`
	WastedTokens       int64              `json:"wastedTokens,omitempty"`
	ContextWindow      int                `json:"contextWindow,omitempty"`
	ReplyLimit         int                `json:"replyLimit,omitempty"`
	Duration           time.Duration      `json:"duration"`
	TTFT               time.Duration      `json:"ttft,omitempty"`
	Cost               spec.CostBreakdown `json:"cost"`
	WastedCostUSD      float64            `json:"wastedCostUsd,omitempty"`
	Context            ContextBytes       `json:"context,omitzero"`
}

type ContextBytes struct {
	Memory      int64 `json:"memory,omitempty"`
	Working     int64 `json:"working,omitempty"`
	Source      int64 `json:"source,omitempty"`
	Offered     int   `json:"offered,omitempty"`
	System      int64 `json:"system,omitempty"`
	Schemas     int64 `json:"schemas,omitempty"`
	Dialogue    int64 `json:"dialogue,omitempty"`
	ToolResults int64 `json:"toolResults,omitempty"`
}

// RetryRecord is one retry of a model call.
type RetryRecord struct {
	Provider     string        `json:"provider,omitempty"`
	RequestModel string        `json:"requestModel,omitempty"`
	Reason       string        `json:"reason,omitempty"`
	Attempt      int           `json:"attempt"`
	WaitDuration time.Duration `json:"waitDuration,omitempty"`
	StatusCode   int           `json:"statusCode,omitempty"`
}

// FailoverRecord is one switch from a failed model to the next candidate.
type FailoverRecord struct {
	FromProvider string `json:"fromProvider,omitempty"`
	FromModel    string `json:"fromModel,omitempty"`
	ToProvider   string `json:"toProvider,omitempty"`
	ToModel      string `json:"toModel,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

// CompactionRecord is one history compaction and the tokens it saved.
type CompactionRecord struct {
	Trigger        string `json:"trigger,omitempty"`
	TokensBefore   int64  `json:"tokensBefore"`
	TokensAfter    int64  `json:"tokensAfter"`
	TokensSaved    int64  `json:"tokensSaved"`
	MessagesBefore int    `json:"messagesBefore,omitempty"`
	MessagesAfter  int    `json:"messagesAfter,omitempty"`
	// Provider and Model are the model whose context was compacted; empty,
	// the last call of the same session or worker names it.
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

// ToolRecord is one tool call made during a turn. An empty model is filled
// from the last call of the same session or worker.
type ToolRecord struct {
	ReadLines      []LineDigest  `json:"-"`
	SharedBytes    int64         `json:"sharedBytes,omitempty"`
	RecoveredBytes int64         `json:"recoveredBytes,omitempty"`
	Name           string        `json:"name"`
	Status         string        `json:"status,omitempty"`
	Duration       time.Duration `json:"duration"`
	ResultBytes    int64         `json:"resultBytes,omitempty"`
	Provider       string        `json:"provider,omitempty"`
	Model          string        `json:"model,omitempty"`
	// Skill is the skill a read_skill call read.
	Skill      string        `json:"skill,omitempty"`
	Input      uint64        `json:"-"`
	Verifies   bool          `json:"-"`
	Reason     string        `json:"reason,omitempty"`
	Repeat     string        `json:"repeat,omitempty"`
	Phase      string        `json:"phase,omitempty"`
	FirstEdit  bool          `json:"firstEdit,omitempty"`
	SinceStart time.Duration `json:"sinceStart,omitempty"`
}

// Harness event kinds: what the workflow did to or said of the model's work.
const (
	EventUserWait        = "user_wait"
	EventScopeDrift      = "scope_drift"
	EventPolicyBlock     = "policy_block"
	EventHandoffAccepted = "handoff_accepted"
	EventHandoffRejected = "handoff_rejected"
	EventCheck           = "check"
	EventBaselineCheck   = "baseline_check"
	EventRecovery        = "recovery"
	EventSkillInvoked    = "skill_invoked"
	EventTurnEnd         = "turn_end"
	EventSteering        = "steering"
	EventRunFinished     = "run_finished"
	// EventReview is a reviewer's verdict on a change, EventFindings what
	// became of the findings it asked to settle; see ReviewSubject.
	EventReview   = "review"
	EventFindings = "findings"
)

// What a review looks at.
const (
	ReviewPass  = "pass"
	ReviewFinal = "final"
)

// What became of a review's findings by the next review of the same kind.
// Withdrawn ones were approved without an edit, so they asked for nothing
// that was needed.
const (
	FindingsFixed     = "fixed"
	FindingsWithdrawn = "withdrawn"
	FindingsRepeated  = "repeated"
)

// ReviewSubject joins what was reviewed with how it went.
func ReviewSubject(kind, result string) string { return kind + "_" + result }

// Check event subjects.
const (
	CheckPassed = "passed"
	CheckFailed = "failed"
)

// HarnessEvent is one thing the harness observed of a model's work, such as a
// scope drift in a stage or a handoff it refused. Subject is the bounded detail
// that splits a kind: the outcome, the blocked tool, the stop reason.
type HarnessEvent struct {
	Duration     time.Duration `json:"duration,omitempty"`
	Kind         string        `json:"kind"`
	Subject      string        `json:"subject,omitempty"`
	Provider     string        `json:"provider,omitempty"`
	Model        string        `json:"model,omitempty"`
	Detail       string        `json:"-"`
	Verification string        `json:"verification,omitempty"`
	Recovered    bool          `json:"recovered,omitempty"`
	CostUSD      float64       `json:"costUsd,omitempty"`
}

// RunInfo is the environment a run works in, recorded once at its start so
// every other record of the run can be split by it.
type RunInfo struct {
	OS       string `json:"os,omitempty"`
	Arch     string `json:"arch,omitempty"`
	Shell    string `json:"shell,omitempty"`
	Version  string `json:"version,omitempty"`
	Workflow string `json:"workflow,omitempty"`
	// Project is the folder the run works in.
	Project   string   `json:"project,omitempty"`
	Languages []string `json:"languages,omitempty"`
}

// PrimaryLanguage is the language with the most files in the workspace.
func (r RunInfo) PrimaryLanguage() string {
	if len(r.Languages) == 0 {
		return ""
	}
	return r.Languages[0]
}

// CacheTransition is one change in prompt cache state.
type CacheTransition struct {
	Provider         string `json:"provider,omitempty"`
	RequestModel     string `json:"requestModel,omitempty"`
	Kind             string `json:"kind"`
	CacheReadTokens  int64  `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int64  `json:"cacheWriteTokens,omitempty"`
}

// Envelope wraps one record for per-run JSONL persistence.
type Envelope struct {
	Timestamp time.Time       `json:"ts"`
	Kind      string          `json:"kind"`
	Scope     CallScope       `json:"scope,omitempty"`
	Data      json.RawMessage `json:"data"`
}

// HistogramSummary is the aggregate of a histogram series.
type HistogramSummary struct {
	Count uint64  `json:"count"`
	Sum   float64 `json:"sum"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
}

// CounterSeries is one counter series in a snapshot.
type CounterSeries struct {
	Name  string  `json:"name"`
	Unit  string  `json:"unit"`
	Attrs Attrs   `json:"attrs"`
	Value float64 `json:"value"`
}

// HistogramSeries is one histogram series in a snapshot.
type HistogramSeries struct {
	Name    string           `json:"name"`
	Unit    string           `json:"unit"`
	Attrs   Attrs            `json:"attrs"`
	Summary HistogramSummary `json:"summary"`
}

// GaugeSeries is one gauge series in a snapshot.
type GaugeSeries struct {
	Name  string  `json:"name"`
	Unit  string  `json:"unit"`
	Attrs Attrs   `json:"attrs"`
	Value float64 `json:"value"`
}

// ScopeSnapshot holds the totals of one run or session, plus the ratios that
// cost and context optimization are read from.
type ScopeSnapshot struct {
	Calls                 int64              `json:"calls"`
	FailedCalls           int64              `json:"failedCalls"`
	Turns                 int64              `json:"turns"`
	Retries               int64              `json:"retries"`
	Failovers             int64              `json:"failovers"`
	Compactions           int64              `json:"compactions"`
	CompactionTokensSaved int64              `json:"compactionTokensSaved"`
	ToolCalls             int64              `json:"toolCalls"`
	ToolErrors            int64              `json:"toolErrors"`
	ToolDenied            int64              `json:"toolDenied"`
	ToolResultBytes       int64              `json:"toolResultBytes"`
	SkillReads            int64              `json:"skillReads"`
	HarnessEvents         int64              `json:"harnessEvents"`
	CacheColdToWarm       int64              `json:"cacheColdToWarm"`
	CacheWarmHit          int64              `json:"cacheWarmHit"`
	CacheWarmToCold       int64              `json:"cacheWarmToCold"`
	PromptTokens          int64              `json:"promptTokens"`
	UncachedInputTokens   int64              `json:"uncachedInputTokens"`
	CompletionTokens      int64              `json:"completionTokens"`
	ReasoningTokens       int64              `json:"reasoningTokens"`
	CacheReadTokens       int64              `json:"cacheReadTokens"`
	CacheWriteTokens      int64              `json:"cacheWriteTokens"`
	CacheWrite5mTokens    int64              `json:"cacheWrite5mTokens"`
	CacheWrite1hTokens    int64              `json:"cacheWrite1hTokens"`
	WastedTokens          int64              `json:"wastedTokens"`
	Cost                  spec.CostBreakdown `json:"cost"`
	WastedCostUSD         float64            `json:"wastedCostUsd"`
	TotalDuration         time.Duration      `json:"totalDuration"`
	TotalTTFT             time.Duration      `json:"totalTtft"`
	TotalRetryWait        time.Duration      `json:"totalRetryWait"`
	TotalToolDuration     time.Duration      `json:"totalToolDuration"`
	TTFTCount             int64              `json:"ttftCount"`
	PeakContextTokens     int64              `json:"peakContextTokens"`
	AvgContextFillRatio   float64            `json:"avgContextFillRatio"`
	CacheHitRatio         float64            `json:"cacheHitRatio"`
	ReasoningRatio        float64            `json:"reasoningRatio"`
	UncachedInputRatio    float64            `json:"uncachedInputRatio"`
	TokensPerSecond       float64            `json:"tokensPerSecond"`
	contextFillSum        float64
	contextFillCount      int64
}

// MetricsSnapshot is the whole collector state at the moment of the snapshot.
type MetricsSnapshot struct {
	Counters   []CounterSeries   `json:"counters"`
	Histograms []HistogramSeries `json:"histograms"`
	Gauges     []GaugeSeries     `json:"gauges"`
	Totals     ScopeSnapshot     `json:"totals"`
}
