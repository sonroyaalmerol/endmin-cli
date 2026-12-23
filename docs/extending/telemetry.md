# OpenTelemetry traces

Endmin emits OpenTelemetry GenAI spans for runs, stages, model calls and tool calls. Tracing is off unless an OTLP endpoint is configured.

## Configuration

The daemon reads the environment once when it creates `Core`:

| Variable | Effect |
|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | OTLP base endpoint. |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | OTLP traces endpoint, used when set. |
| `OTEL_SDK_DISABLED` | `true` disables tracing even with an endpoint. |
| `OTEL_SERVICE_NAME` | Overrides the resource service name. |
| `OTEL_RESOURCE_ATTRIBUTES` | Adds resource attributes. |

Tracing is a no-op when `OTEL_SDK_DISABLED` is `true`, or when both endpoint variables are empty. A no-op setup returns a shutdown function that does nothing. Otherwise endmin creates an OTLP HTTP exporter and a batch tracer provider. The exporter also reads the standard `OTEL_EXPORTER_OTLP_*` variables for headers, timeout, compression and protocol. The resource sets `service.name` to `endmin` unless overridden.

`Core.Close` shuts down the tracer provider, which flushes queued spans to the endpoint. Callers that embed `Core` can pass their own provider with `WithTracerProvider`; endmin then uses it and does not shut it down.

## Spans

| Span | Attributes | Source |
|---|---|---|
| `invoke_agent <workflow>` | `gen_ai.operation.name=invoke_agent`, `gen_ai.agent.name=<workflow>`, `endmin.run.id=<run id>` | One per run, opened when the run starts and ended when it closes. |
| `endmin.stage <stage>` | `endmin.workflow`, `endmin.stage`, `endmin.role` | Stage workers, coding stages, declarative steps and external driver `driver/start` and `driver/resume`. |
| `chat <model>` | `gen_ai.operation.name=chat`, `gen_ai.provider.name`, `gen_ai.request.model`, `gen_ai.response.model`, `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`, `gen_ai.usage.cache_read.input_tokens`, `gen_ai.usage.cache_creation.input_tokens`, `gen_ai.response.finish_reasons` when present, `endmin.cost.total_usd` when priced | Every recorded model call. Duration covers the call. |
| `execute_tool <tool>` | `gen_ai.operation.name=execute_tool`, `gen_ai.tool.name`, `endmin.tool.status`, `endmin.tool.result_bytes` | Every recorded tool call. |

`chat` model name is the request model, or the response model when the request model is empty. A recorded call error sets error status on the `chat` span. On `execute_tool`, status `error` or `denied` sets error status. Stage spans set error status with the failure message when the stage or driver call returns an error.

Tool spans cover tool calls recorded by the metrics recorder, including in-process API agents, workflow tool loops, bridged tools and declarative step workers. Spans started from a run or stage context carry its trace and parent.

The recorder forwards retry, failover, compaction, cache transition, event and run info records to the base recorder without creating spans. A nil or no-op tracer provider leaves the base recorder unchanged.
