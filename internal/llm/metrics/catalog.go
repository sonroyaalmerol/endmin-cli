package metrics

// InstrumentKind is the OpenTelemetry instrument an entry of the catalog maps
// to.
type InstrumentKind string

const (
	InstrumentCounter   InstrumentKind = "counter"
	InstrumentHistogram InstrumentKind = "histogram"
	InstrumentGauge     InstrumentKind = "gauge"
)

// Metric names, following the OpenTelemetry GenAI semantic conventions and the
// endmin extension for cost optimization.
const (
	NameTokenUsage         = "gen_ai.client.token.usage"
	NameCost               = "endmin.gen_ai.cost"
	NameCostCacheSavings   = "endmin.gen_ai.cost.cache_savings"
	NameContextFillRatio   = "endmin.gen_ai.context.fill_ratio"
	NameCompactions        = "endmin.gen_ai.compactions"
	NameCompactionTokens   = "endmin.gen_ai.compaction.tokens_saved"
	NameCacheTransitions   = "endmin.gen_ai.cache.transitions"
	NameRetries            = "endmin.gen_ai.retries"
	NameRetryWaitDuration  = "endmin.gen_ai.retry.wait_duration"
	NameFailovers          = "endmin.gen_ai.failovers"
	NameWastedTokens       = "endmin.gen_ai.wasted_tokens"
	NameOperationDuration  = "gen_ai.client.operation.duration"
	NameTimeToFirstToken   = "gen_ai.server.time_to_first_token"
	NameTimePerOutputToken = "gen_ai.server.time_per_output_token"
	NameTurns              = "endmin.gen_ai.turns"
	NameToolCalls          = "endmin.gen_ai.tool_calls"
	NameToolResultBytes    = "endmin.gen_ai.tool_result_bytes"
	NameToolDuration       = "endmin.gen_ai.tool_duration"
	NameSkillReads         = "endmin.gen_ai.skill_reads"
	NameHarnessEvents      = "endmin.harness.events"
	NameRepeatedCalls      = "endmin.harness.repeated_calls"
	NameDiscoveryCalls     = "endmin.harness.discovery_calls"
	NameTimeToFirstEdit    = "endmin.harness.time_to_first_edit"
	NameVerification       = "endmin.harness.verification"
	NameRecoveries         = "endmin.harness.recoveries"
	NameTaskCost           = "endmin.harness.task_cost"
	NameContextBytes       = "endmin.gen_ai.context.bytes"
)

const (
	labelStage   = "endmin.stage"
	labelRole    = "endmin.role"
	labelOutcome = "endmin.outcome"
	unitCall     = "{call}"
)

// MetricDef describes one metric the catalog declares.
type MetricDef struct {
	Name        string         `json:"name"`
	Unit        string         `json:"unit"`
	Description string         `json:"description"`
	Kind        InstrumentKind `json:"kind"`
	LabelKeys   []string       `json:"labelKeys"`
	Buckets     []float64      `json:"buckets,omitempty"`
}

// Sink receives the low-cardinality metric stream, matching the OpenTelemetry
// and Prometheus collectors an adapter would forward to.
type Sink interface {
	IncCounter(name, unit string, delta float64, attrs Attrs)
	ObserveHistogram(name, unit string, value float64, attrs Attrs)
	SetGauge(name, unit string, value float64, attrs Attrs)
}

var (
	latencyBuckets   = []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}
	editDelayBuckets = []float64{5, 15, 30, 60, 120, 300, 600, 1800}
	taskCostBuckets  = []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 10, 50}
	byteBuckets      = []float64{64, 256, 1024, 4096, 16384, 65536, 262144, 1048576}
)

var catalog = []MetricDef{
	{
		Name: NameTokenUsage, Unit: "{token}", Kind: InstrumentCounter,
		Description: "Count of tokens by type: uncached input, cache read, cache write, output, and reasoning (a subset of output).",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "gen_ai.response.model", "gen_ai.operation.name", labelStage, labelRole, "gen_ai.token.type"},
	},
	{
		Name: NameCost, Unit: "USD", Kind: InstrumentCounter,
		Description: "Estimated USD cost of model calls, split by cost component.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.cost.component", labelStage, labelRole, "endmin.service_tier"},
	},
	{
		Name: NameCostCacheSavings, Unit: "USD", Kind: InstrumentCounter,
		Description: "Estimated USD saved by serving prompt tokens from the prompt cache instead of fresh input.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", labelStage, labelRole},
	},
	{
		Name: NameContextFillRatio, Unit: "1", Kind: InstrumentHistogram,
		Description: "Share of the model context window filled by a call's prompt.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", labelStage, labelRole},
		Buckets:     []float64{0.05, 0.1, 0.2, 0.3, 0.5, 0.7, 0.9, 1},
	},
	{
		Name: NameCompactions, Unit: "{compaction}", Kind: InstrumentCounter,
		Description: "Count of conversation history compactions.",
		LabelKeys:   []string{"endmin.compaction_trigger", labelStage, labelRole},
	},
	{
		Name: NameCompactionTokens, Unit: "{token}", Kind: InstrumentCounter,
		Description: "Tokens removed from history by compaction.",
		LabelKeys:   []string{"endmin.compaction_trigger", labelStage, labelRole},
	},
	{
		Name: NameCacheTransitions, Unit: "{transition}", Kind: InstrumentCounter,
		Description: "Count of prompt cache state transitions.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.cache_transition"},
	},
	{
		Name: NameRetries, Unit: "{retry}", Kind: InstrumentCounter,
		Description: "Count of retried model calls.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.retry_reason", labelStage, labelRole},
	},
	{
		Name: NameRetryWaitDuration, Unit: "s", Kind: InstrumentHistogram,
		Description: "Time waited before retrying a model call.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.retry_reason"},
		Buckets:     latencyBuckets,
	},
	{
		Name: NameFailovers, Unit: "{failover}", Kind: InstrumentCounter,
		Description: "Count of model failover transitions to a fallback model.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.retry_reason", labelStage, labelRole},
	},
	{
		Name: NameWastedTokens, Unit: "{token}", Kind: InstrumentCounter,
		Description: "Tokens spent on model calls that failed or were cancelled.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "gen_ai.token.type", "endmin.finish_reason"},
	},
	{
		Name: NameOperationDuration, Unit: "s", Kind: InstrumentHistogram,
		Description: "Duration of a model call.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "gen_ai.operation.name", "endmin.finish_reason", labelStage, labelRole},
		Buckets:     latencyBuckets,
	},
	{
		Name: NameTimeToFirstToken, Unit: "s", Kind: InstrumentHistogram,
		Description: "Time from model request to the first streamed output token.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", labelStage, labelRole},
		Buckets:     []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30},
	},
	{
		Name: NameTimePerOutputToken, Unit: "s", Kind: InstrumentHistogram,
		Description: "Average time per output token after the first token.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", labelStage, labelRole},
		Buckets:     []float64{0.005, 0.01, 0.02, 0.05, 0.1, 0.25, 0.5, 1},
	},
	{
		Name: NameTurns, Unit: "{turn}", Kind: InstrumentCounter,
		Description: "Count of agent loop turns.",
		LabelKeys:   []string{labelStage, labelRole, "endmin.finish_reason"},
	},
	{
		Name: NameToolCalls, Unit: unitCall, Kind: InstrumentCounter,
		Description: "Count of tool calls made by a model, by tool and outcome.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "gen_ai.tool.name", labelStage, labelRole, "endmin.tool_status"},
	},
	{
		Name: NameToolResultBytes, Unit: "By", Kind: InstrumentHistogram,
		Description: "Size in bytes of a tool call result.",
		LabelKeys:   []string{labelStage, labelRole, "endmin.tool_status"},
		Buckets:     byteBuckets,
	},
	{
		Name: NameToolDuration, Unit: "s", Kind: InstrumentHistogram,
		Description: "Duration of a tool call.",
		LabelKeys:   []string{labelStage, labelRole, "endmin.tool_status"},
		Buckets:     latencyBuckets,
	},
	{
		Name: NameSkillReads, Unit: "{read}", Kind: InstrumentCounter,
		Description: "Count of skills a model read with read_skill.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.skill", labelStage, labelRole},
	},
	{
		Name: NameHarnessEvents, Unit: "{event}", Kind: InstrumentCounter,
		Description: "Count of what the harness observed of a model's work: scope drifts, policy blocks, handoffs accepted and rejected, check results, verdicts, skills run and turn stop reasons.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.event.kind", "endmin.event.subject", labelStage, labelRole},
	},
	{
		Name: NameRepeatedCalls, Unit: unitCall, Kind: InstrumentCounter,
		Description: "Reads and searches that repeat an earlier one with no edit between, split by whether a compaction dropped the first answer.",
		LabelKeys:   []string{"endmin.tool_class", labelOutcome, labelStage, labelRole},
	},
	{
		Name: NameDiscoveryCalls, Unit: unitCall, Kind: InstrumentCounter,
		Description: "Reads and searches, split by whether the run had edited a file yet.",
		LabelKeys:   []string{"endmin.tool_class", labelOutcome, labelStage, labelRole},
	},
	{
		Name: NameTimeToFirstEdit, Unit: "s", Kind: InstrumentHistogram,
		Description: "Time from the first record of a run or session to its first edit.",
		LabelKeys:   []string{labelStage, labelRole},
		Buckets:     editDelayBuckets,
	},
	{
		Name: NameVerification, Unit: "{handoff}", Kind: InstrumentCounter,
		Description: "Accepted handoffs of edited work by how current its checks were.",
		LabelKeys:   []string{labelOutcome, labelStage, labelRole},
	},
	{
		Name: NameRecoveries, Unit: "{run}", Kind: InstrumentCounter,
		Description: "Finished runs that went through a recovery, by outcome.",
		LabelKeys:   []string{labelOutcome},
	},
	{
		Name: NameTaskCost, Unit: "USD", Kind: InstrumentHistogram,
		Description: "Estimated USD cost of a finished run, by outcome.",
		LabelKeys:   []string{labelOutcome},
		Buckets:     taskCostBuckets,
	},
	{
		Name: NameContextBytes, Unit: "By", Kind: InstrumentCounter,
		Description: "Bytes sent to a model, by part of the context.",
		LabelKeys:   []string{"endmin.context.part", labelStage, labelRole},
	},
}

// Catalog returns every metric the harness declares. The returned slice is a
// copy, so a caller cannot alter the catalog other packages read.
func Catalog() []MetricDef {
	return append([]MetricDef(nil), catalog...)
}

func unitFor(name string) string {
	for _, def := range catalog {
		if def.Name == name {
			return def.Unit
		}
	}
	return ""
}
