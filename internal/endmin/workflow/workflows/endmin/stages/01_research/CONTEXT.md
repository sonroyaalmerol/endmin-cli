# Research

**Inputs:** The run's `task.md`, the committed source exposed by the scout, any `recovery-<n>.md` or `overrides.md` named in the kickoff, and material outside the repository named by the task.

Use `discover_worker` with a focused `prompt`; endmin-cli supplies the active Research run and stage. The tool prefers the first model in the configured scout chain, checks included quota before dispatch, and offers eligible replacements in scout-chain order if needed. Read the exact handoff path returned by the tool. At most 8 scout passes per Research pass; failed dispatches count separately and are capped at 3 per stage; after that, hand off (blocked if evidence is insufficient). A new Research pass starts a fresh budget. Prefer fewer, broader passes. Each pass gets a separate artifact. On a failed model request, stop; a replacement selected in the UI applies to a future attempt.

Repository source still goes through `discover_worker`. When the task names files, directories, or external material outside the repository, read them directly with `read_file`, `grep_search`, `glob_files`, or `ls`. Workspace source → discover_worker; outside paths → read/ls; web → web tools. For current or external information, use the web tools and call `web_enable` first if they are not yet available. Cite URLs in `research.md`.

On bug, build or behaviour tasks, run `workflow_check` to capture a baseline and cite the `ev-<n>` records it returns. Use `get_symbols`, `code_symbols`, `code_definition`, `code_callers` and `code_impact` to map structure before reading wide ranges.

On a recovery pass, investigate what the earlier blocker needs: ownership, call order, alternative mechanisms, or a narrower safe goal that still serves the task. Record which earlier approaches are ruled out.

Save `research.md` with evidence, relevant paths and symbols, constraints, and unknowns. Keep it short. No design commitment or project edits. Persistent memory holds durable lessons from earlier runs: read its index with `memory_read` (`target: "index"`, then `target: "topic"`) when the task touches an area it covers. Outcome: `done` when the task is audit-only or needs no change; `fast` when the change is small and concrete (all of: root cause and change known from scout evidence, at most ~3 files, no new public interfaces, schemas, migrations or dependencies, no competing designs, verification is a clear existing check). `fast` skips Design and Plan, and the handoff must then add a `## Plan` heading with the files, exact changes and checks that Execute follows. A fast Execute runs under a circuit breaker on context pressure, tool turns and spend. Yellow asks Execute to summarize its state into `execution.md` and finish or hand off; red blocks code tools and sends the run back to Design (or Plan when `redStage` is `plan`) so the leftover work is planned properly. Defaults are 32k/64k context tokens or 12/24 tool turns, configurable under `fastBreaker` in `workflow-models.json`. Otherwise `advance`; if in doubt, `advance`. Use `blocked` only if the scout cannot run.

## Output

- Headings: Findings, Evidence, Open questions
- Outcomes: advance, fast, done, blocked
