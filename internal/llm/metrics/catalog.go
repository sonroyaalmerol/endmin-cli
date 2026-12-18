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
	latencyBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}
	byteBuckets    = []float64{64, 256, 1024, 4096, 16384, 65536, 262144, 1048576}
)

var catalog = []MetricDef{
	{
		Name: NameTokenUsage, Unit: "{token}", Kind: InstrumentCounter,
		Description: "Count of tokens by type: uncached input, cache read, cache write, output, and reasoning (a subset of output).",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "gen_ai.response.model", "gen_ai.operation.name", "endmin.stage", "endmin.role", "gen_ai.token.type"},
	},
	{
		Name: NameCost, Unit: "USD", Kind: InstrumentCounter,
		Description: "Estimated USD cost of model calls, split by cost component.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.cost.component", "endmin.stage", "endmin.role", "endmin.service_tier"},
	},
	{
		Name: NameCostCacheSavings, Unit: "USD", Kind: InstrumentCounter,
		Description: "Estimated USD saved by serving prompt tokens from the prompt cache instead of fresh input.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.stage", "endmin.role"},
	},
	{
		Name: NameContextFillRatio, Unit: "1", Kind: InstrumentHistogram,
		Description: "Share of the model context window filled by a call's prompt.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.stage", "endmin.role"},
		Buckets:     []float64{0.05, 0.1, 0.2, 0.3, 0.5, 0.7, 0.9, 1},
	},
	{
		Name: NameCompactions, Unit: "{compaction}", Kind: InstrumentCounter,
		Description: "Count of conversation history compactions.",
		LabelKeys:   []string{"endmin.compaction_trigger", "endmin.stage", "endmin.role"},
	},
	{
		Name: NameCompactionTokens, Unit: "{token}", Kind: InstrumentCounter,
		Description: "Tokens removed from history by compaction.",
		LabelKeys:   []string{"endmin.compaction_trigger", "endmin.stage", "endmin.role"},
	},
	{
		Name: NameCacheTransitions, Unit: "{transition}", Kind: InstrumentCounter,
		Description: "Count of prompt cache state transitions.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.cache_transition"},
	},
	{
		Name: NameRetries, Unit: "{retry}", Kind: InstrumentCounter,
		Description: "Count of retried model calls.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.retry_reason", "endmin.stage", "endmin.role"},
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
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.retry_reason", "endmin.stage", "endmin.role"},
	},
	{
		Name: NameWastedTokens, Unit: "{token}", Kind: InstrumentCounter,
		Description: "Tokens spent on model calls that failed or were cancelled.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "gen_ai.token.type", "endmin.finish_reason"},
	},
	{
		Name: NameOperationDuration, Unit: "s", Kind: InstrumentHistogram,
		Description: "Duration of a model call.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "gen_ai.operation.name", "endmin.finish_reason", "endmin.stage", "endmin.role"},
		Buckets:     latencyBuckets,
	},
	{
		Name: NameTimeToFirstToken, Unit: "s", Kind: InstrumentHistogram,
		Description: "Time from model request to the first streamed output token.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.stage", "endmin.role"},
		Buckets:     []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30},
	},
	{
		Name: NameTimePerOutputToken, Unit: "s", Kind: InstrumentHistogram,
		Description: "Average time per output token after the first token.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.stage", "endmin.role"},
		Buckets:     []float64{0.005, 0.01, 0.02, 0.05, 0.1, 0.25, 0.5, 1},
	},
	{
		Name: NameTurns, Unit: "{turn}", Kind: InstrumentCounter,
		Description: "Count of agent loop turns.",
		LabelKeys:   []string{"endmin.stage", "endmin.role", "endmin.finish_reason"},
	},
	{
		Name: NameToolCalls, Unit: "{call}", Kind: InstrumentCounter,
		Description: "Count of tool calls made by a model, by tool and outcome.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "gen_ai.tool.name", "endmin.stage", "endmin.role", "endmin.tool_status"},
	},
	{
		Name: NameToolResultBytes, Unit: "By", Kind: InstrumentHistogram,
		Description: "Size in bytes of a tool call result.",
		LabelKeys:   []string{"endmin.stage", "endmin.role", "endmin.tool_status"},
		Buckets:     byteBuckets,
	},
	{
		Name: NameToolDuration, Unit: "s", Kind: InstrumentHistogram,
		Description: "Duration of a tool call.",
		LabelKeys:   []string{"endmin.stage", "endmin.role", "endmin.tool_status"},
		Buckets:     latencyBuckets,
	},
	{
		Name: NameSkillReads, Unit: "{read}", Kind: InstrumentCounter,
		Description: "Count of skills a model read with read_skill.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.skill", "endmin.stage", "endmin.role"},
	},
	{
		Name: NameHarnessEvents, Unit: "{event}", Kind: InstrumentCounter,
		Description: "Count of what the harness observed of a model's work: scope drifts, policy blocks, handoffs accepted and rejected, check results, verdicts, skills run and turn stop reasons.",
		LabelKeys:   []string{"gen_ai.provider.name", "gen_ai.request.model", "endmin.event.kind", "endmin.event.subject", "endmin.stage", "endmin.role"},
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
