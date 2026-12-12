# endmin-cli

A headless Go core for running Antigravity's `agy` CLI inside an agent harness. Frontends drive it through an embeddable library API or a JSON-RPC stdio server; the core itself has no UI.

## Architecture

The harness owns one long-lived primary agent per session and speaks ACP (JSON-RPC 2.0 over newline-delimited stdio) to it; by default that agent is an `agy acp` process. ACP sessions map to Endmin workflow stages, so permission requests, tool calls, cancellation and per-stage mode/model selection stay under harness control.

- `acp` — ACP transport, types, client handlers and process hosting. Standard library only.
- `agent` — per-session runtime: prompt lifecycle, event bus, permission policy chain, file access confinement.
- `workflow` — binding for the in-tree workflow engine: stage settings, stage policy, run lifecycle.
- `internal/agyagent` — renders and installs the harness-owned `endmin` custom agent, builds the isolated `--gemini-dir` with the `antigravity-cli` symlink, and detects the silent fallback in the agy log.
- `internal/apiagent` — in-process ACP agent for the `api` driver: serves OpenAI-compatible providers as the primary model and proxies ACP tool calls to MCP servers.
- `internal/endmin` — the workflow engine itself: `pipeline` (stage kernel), `engine` (tools, commands, transitions, handoff gate), `router` (model routing and the stage-output judge), `worker` (discovery, implementation, review), `llm` (in-process OpenAI-compatible worker), `workflow` (run store and contracts), `modelconfig`, `availability`, `inventory`, `skills`, `ports`, `assets` and the `endmin` facade.
- `internal/{atomicfile,filelock,mcp,workflowdb}` — small shared primitives used by the engine. `workflowdb` is the embedded store behind the workflow workspace.
- `core` — public embeddable API (runs, events, steering, follow-ups, permissions, extensions).
- `rpc` — JSON-RPC stdio server modelled on Pi's RPC mode.
- `cmd/endmin-cli` — thin binary that serves the RPC API.

## Drivers

The primary model comes from a driver. `agy` is the default and first-class path; `acp` and `api` reuse the same agent runtime, workflow host, stage policy, MCP bridge and tool guard.

- `agy` runs `agy acp`, installs the harness-owned `endmin` custom agent, verifies the binary version and watches for agent fallback.
- `acp` runs any ACP agent command with its arguments passed through unchanged. Select it with `--driver acp --driver-command "other-agent --stdio"`, or set `ENDMIN_DRIVER=acp` and `ENDMIN_DRIVER_COMMAND`.
- `api` runs an in-process ACP agent (`internal/apiagent`) over the OpenAI-compatible providers in `workflow-models.json`, without an agy CLI. Model ids are `provider/model`; the list comes from the `APIDriver` options, else `primary`, else `--model`. The default is `--model`, else the first listed model. Keys resolve exactly as for workers: the provider `apiKeyEnv`, then `<PROVIDER>_API_KEY`, then `<agentDir>/keys/<provider>`.

Selection order: `--driver` > `ENDMIN_DRIVER` > `driver` in `<agentDir>/workflow-models.json` > `agy`.

The custom agent profile, agy fallback detection, the native-agy-tool guard and the agy version check apply only to the `agy` driver. Stage modes, effort, the MCP bridge, the stage policy and the general tool guard apply to all three.

## Dependency direction

Third-party modules are allowed and pinned in `go.mod` and `go.sum`: `gotreesitter` powers the tree-sitter index for non-Go source in `internal/endmin/codegraph`, with heuristic call edges and a regex fallback for languages without a grammar, while `internal/endmin/pipeline` stays a leaf with no non-stdlib imports. The workflow engine that used to be an external module now lives in `internal/endmin`, so the port is one-way in the sense that only `workflow` imports the facade while `acp`, `agent`, `core` and `rpc` do not.

The workflow workspace is virtual: run files and stage contracts are keys in an embedded store, not files on disk. `workflow.Open(<agentDir>)` opens `<agentDir>/workflow-store.db` and exposes it as `workflow.Store.FS`, a standard-library `vfs.FS` over `internal/workflowdb`. Keys such as `runs/run-abc123/task.md` and `stages/01_research/CONTEXT.md` are presented to the engine and to models as a filesystem rooted at `<agentDir>/workflows/workflow`. The contracts and the `agy` bundle are embedded from `internal/endmin/assets`, and the contracts are served read-only as an overlay.

## Workflow store

`internal/workflowdb` is an append-only log with CRC32C-framed put, delete and commit records, an in-memory `bucket/key` index with `ReadAt` reads and a 256-entry LRU, a writer lock, and compaction into a snapshot when dead bytes exceed half the file past 4 MiB. Opening truncates any tail after the last valid commit, and two handles on the same path see each other's commits.

`internal/endmin/vfs` maps that store to an `fs.FS` rooted at `<agentDir>/workflows/workflow`. Values carry their mode and modification time, and directories are implied by key prefixes. Stage contracts are a read-only overlay from `internal/endmin/assets`; the knowledge map is synthesized from the knowledge buckets. There is no on-disk projection of the workspace: the state lives in `<agentDir>/workflow-store.db`.

- `<agentDir>/workflow-locks` holds the per-run advance and state locks. Worker activity logs stay on disk under `<agentDir>/workflow-logs`.
- `endmin-cli workflow ls <vpath>` and `endmin-cli workflow cat <vpath>` inspect the virtual filesystem. A `<vpath>` is either an absolute path under `<agentDir>/workflows/workflow` or a workspace-relative key such as `runs/run-abc123/task.md`.
- `endmin-cli workflow export <run-id> <dir>` (or `--all`) writes the stored files byte-for-byte with their modes to `<dir>/runs/<id>/...` and refuses to overwrite existing files. Only persisted files are exported by default; `--knowledge` also writes the synthesized knowledge overlay.
- All three commands accept `--agent-dir <path>` and otherwise use `ENDMIN_DIR` or `~/.endmin-cli`, matching the server.

## Workflow pipeline

`internal/endmin/pipeline` is the kernel. A stage is an input string and one schema-validated output; the kernel knows nothing about models, sessions or transports and imports only the standard library.

- `pipeline.Output` carries the stage, the outcome and the markdown; `pipeline.Schema` names the output file, the byte cap, the required `##` headings and the allowed outcomes; `pipeline.Schema.Validate` is pure and returns `pipeline.Violation` values in a stable order (`empty`, `utf8`, `oversize`, `missing_heading`, `empty_section`, `outcome`, `transcript`).
- Verdicts are a closed set: `accept`, `revise`, `recover`, `halt`. Graphs route on the verdict and, for `accept`, on the stored outcome: `MainGraph` runs research → design → plan → execute, while the discover, implement and review schemas validate the worker handoffs. `revise` repeats the stage and is capped at 2 revisions; `recover` restarts research; `halt` ends the run.
- `pipeline.Run` owns the run's virtual directory through its `Files` seam: `OSFiles` writes to disk, and the engine supplies the store-backed `vfs.FS`. `Accept` validates an output and writes it to `<run>/NN_stage/output/<file>` with an `<file>.outcome` sidecar; `Load` re-validates; `Advance` refuses to move unless the previous output is present and still valid.

| Stage | Output file | Required headings | Outcomes |
|---|---|---|---|
| `research` | `01_research/output/research.md` | Findings, Evidence, Open questions | advance, done, blocked |
| `design` | `02_design/output/design.md` | Approach, Alternatives, Risks, Acceptance criteria | advance, blocked |
| `plan` | `03_plan/output/plan.md` | Steps, Verification, Risks | advance, blocked |
| `execute` | `04_execute/output/execution.md` | Changes, Checks, Deviations, Remaining risks | done, blocked |
| `discover` | `01_research/output/findings.md` | Findings, Paths | advance, blocked |
| `implement` | `04_execute/output/report.md` | Changes, Checks | done, blocked |
| `review` | `04_execute/output/review.md` | Verdict, Findings | approve, changes, blocked |
| `brief` | `00_brief/output/brief.md` | none | advance |

Every output is capped at 16 KiB, must be valid UTF-8 and must not be a tool transcript in place of prose.

## Executors

The kernel does not run models; three executors do.

- **agy over ACP (primary driver).** The primary model answers each stage prompt and finishes it with the `workflow_handoff` tool, whose `outcome` enum is built per call from the active stage's schema. The engine validates the handoff with `pipeline.Run.Accept`. A rejection returns a tool error with one line per violation and keeps the turn alive; after 5 in-turn rejections the handoff fails with `ErrHandoffBudget`. A valid handoff terminates the turn, and the engine applies the transition. A stage that ends without a valid handoff is re-opened with a fixed repair message naming the output file, its required headings and the allowed outcomes. The repair count is stored as a custom entry so it survives restarts; after 2 repairs the engine writes a synthetic `blocked` output and hands the run back to research, and a failed recovery research halts. Every transition (`/workflow-next`, an outcome advance, `workflow_start` on a later stage, a forward `workflow_control` jump) goes through `Run.Advance`; a forward jump first stores its brief as a `brief` output.
- **agy CLI subprocess workers.** Discovery, review and implementation can run as `agy --print --output-format stream-json` subprocesses through `worker.ExecRunner`. The prompt carries the stage contract: the markdown must hold the schema's sections and end with a final `OUTCOME: <outcome>` line. The stdout is parsed and validated against the same schema, with 2 repairs before the worker reports failure. Antigravity implementers (`antigravity/…`) always take this path; review in `--mode plan --sandbox` takes it when the selected model is not an in-process worker model.
- **In-process OpenAI-compatible workers (`internal/endmin/llm`).** Discovery, review and non-antigravity implementation run here. `llm.Client` posts to `{base}/chat/completions` with tools, `tool_choice` and `response_format`; the body cap is 8 MiB, 429 and 5xx retry 3 times with backoff, 401 and 403 fail at once with `ErrAuth`. `llm.Loop` runs the tool loop with typed file tools (`read_file`, `ls`, `glob_files`, `grep_search`, `edit_file`, `write`, `bash`, default 50 turns) with paths confined by `internal/pathguard`, bash in its own process group killed on cancel or timeout, and 64 KiB of tool text. The `read_file`, `ls`, `glob_files` and `grep_search` tools can be mounted on the workflow workspace, so these workers see run files as ordinary paths while `edit_file`, `write` and `bash` cannot touch them. `glob_files` and `grep_search` honour `.gitignore` and `.git/info/exclude` with case-sensitive matching, always skip `.git`, and read no global excludes file. The gate is fail-closed: `write`, `edit_file` and `bash` are refused unless a `Gate` accepts the call, and a rejected call goes back to the model instead of aborting the loop. The loop ends with the `submit_output` tool, which is validated by `Schema.Validate` and repaired up to 2 times. The scout adds `scout_files`, `scout_search`, `scout_read` and `scout_skill` over `git`.

`ExecRunner` also runs git, `agy usage` and the `agy` worker subprocesses.

## Classifier

`internal/endmin/router/judge.go` judges a saved stage output against the task. It takes the cheapest ranked model that is available and asks the host completion path for a strict `json_schema` `{verdict, reason ≤ 280}`. When the provider lacks structured output — a 400, 404 or 422 that mentions `response_format`, `json_schema` or tools — it retries once with a forced `submit_verdict` tool call, and it repairs an invalid reply up to 2 times. With no available model, or with the repairs exhausted, it returns `accept` with the reason `classifier unavailable` so a broken classifier can never block the run. Operator jumps skip the judge.

`revise` appends the judge's reason to the run notes and re-opens the same stage; `recover` routes to research; `halt` ends the run with a warning.

## Knowledge map

After a Research, Discover or scout handoff is accepted, the engine indexes the run's markdown into `internal/endmin/knowledge`.

- Chunks are split by `##`/`###` headings and then by top-level bullets, about 800 bytes each with a heading breadcrumb. Entities are file citations (`path:line`), backticked identifiers and `Pkg.Symbol` pairs, keyed `kind:name`. Edges connect chunks to entities, co-mentioned entities, and file citations to symbols.
- Vectors come from the default `HashedTFIDF` embedder: 512 dimensions, unigrams and bigrams, FNV-1a with a sign bit, sublinear term frequency, project-level IDF and L2 normalisation. No model or network call is involved.
- `workflow_knowledge_search` runs brute-force cosine over the current run (`scope: "run"`, the default) or over every run with the same `cwd.txt` (`scope: "project"`). Hits carry the run, stage, file, heading and text.
- The map is exposed as a virtual overlay at `runs/<id>/knowledge/index.md`, `entities/<slug>.md` and `chunks/<n>.md`. From Design onward the kickoff points the model at it.
- Success emits `knowledge_indexed{run, chunks, entities}`; a failure emits `knowledge_failed{run, error}` and never blocks the handoff.
- Evidence summaries under `runs/<id>/evidence/*.md` are indexed too, with the stage `evidence`. Each record carries `ev-<n>`, the tree state, the commands, the pass/fail counts, failing tests and `path:line` diagnostics, so `workflow_knowledge_search` can cite `ev-<n>` directly.

## Evidence

`workflow_check` turns the repository's own tooling into ground truth. It is activated in every stage and never accepts free-form commands.

- Auto-detection reads `go.mod` (`go build ./...`, `go vet ./...`, `go test -json -count=1 ./...`), `package.json` scripts (`build`, `test`, `lint`, `typecheck` via `npm run`), `Cargo.toml` (`cargo build`, `cargo test`), and `Makefile` or `Taskfile.yml` targets named `build`, `test` or `lint`.
- `<cwd>/.endmin/checks.json` replaces the detected set with an array of `{name, argv[], kind: "build"|"test"|"lint"|"trace", timeoutMs}`. An invalid file is reported instead of run. Project checks need one operator approval per run and are refused outside Execute when no UI can ask.
- `scope: "impacted"` narrows Go tests to the test functions reached by the pending `git diff HEAD` through the static code graph; `scope: "all"` runs everything. `coverage: true` appends a Go coverage profile to test checks.
- Outside Execute the checks run in a detached `git worktree` at HEAD under `<agentDir>/workflow-worktrees/`, so the working tree is never modified. The result is cached by working directory and HEAD, and reused across stages and runs.
- In Execute the checks run in the working tree and are compared with the cached baseline: `new`, `pre-existing`, `fixed` and `flaky` failures. A confirmed `new` Go test failure is re-run once with `-run '^Name$'` before it is reported.
- Every run is stored as `runs/<id>/evidence/<seq>-<kind>.json` (256 KiB cap) plus `<seq>-<kind>.md` (4 KiB summary) with kind `baseline`, `check` or `trace`. `workflow_evidence {id?}` lists the records or returns one by `ev-<n>`.
- Events: `check_started{run, stage, checks, scope}` and `check_finished{id, passed, failed, new, fixed, flaky}`. `evidence_report{stage, unverified?, reasons?}` carries citation and gate findings.
- The `evidence` block in `workflow-models.json` controls the layer: `enabled` (default `true`), `gate` (`strict`, `warn` or `off`; default `warn`), `coverage` (default coverage for `workflow_check`), `precise` (`go/types` method edges in the code graph), `maxCheckMs` (per-check cap) and `preExecuteChecks` (default `true`). With `gate: "strict"` an Execute `done` handoff is rejected before it is persisted unless the latest `scope: "all"` check matches the current tree and every confirmed `new` failure is named under `## Deviations`; `warn` emits `evidence_report` and accepts; `off` skips the gate. A missing Git repository skips the gate with a reason. The same check turns `path:line` and `Pkg.Symbol` citations into `evidence_report.unverified` without rewriting the handoff.
- The reviewer prompt carries a bounded `## Evidence` block: the diff impact, the latest check delta and the uncovered changed declarations.

## Worker configuration

Non-driver models come from `<agentDir>/workflow-models.json`. The `roles` object holds one `provider/model` chain per worker role: `primary`, `scout`, `reviewer`, `implementer` and `compactor`. The reviewer, implementer and primary chains may contain `antigravity/<id>` entries; scout and compactor may not. The file also holds `preferences`, `maxTokens`, `contextWindows`, `presets`, `excludeProviders`, `router`, `skills`, `evidence`, `shellGuard` and `fastBreaker`. Chain entries may be glob patterns such as `provider/*` or `antigravity/gemini-*`. Roles are not stages: scout runs discover, reviewer runs review, and implementer runs execute/implement. Scouts run locally in the workspace. The `driver` field selects `agy`, `acp` or `api`, and the primary chain lists the `provider/model` ids the `api` driver uses. `contextWindows` maps `provider/id` to a token count for the `api` driver's usage reporting. The `providers` map overrides or adds a provider:

| Field | Meaning |
|---|---|
| `baseURL` | OpenAI-compatible root, no trailing path beyond `/v1`-style version |
| `apiKeyEnv` | Environment variable holding the key |
| `jsonSchema` | The provider supports `response_format` json_schema |
| `tools` | The provider supports tool calls |

Built-in base URLs: `openai` → `https://api.openai.com/v1`, `zai` → `https://api.z.ai/api/paas/v4`, `ollama-cloud` → `https://ollama.com/v1`, `opencode-go` → `https://opencode.ai/inference/go/v1`, `deepseek` → `https://api.deepseek.com/v1`, `openrouter` → `https://openrouter.ai/api/v1`.

A key is resolved in this order: the provider's `apiKeyEnv`, then `<PROVIDER>_API_KEY` (upper-cased, non-alphanumerics replaced with `_`), then `<agentDir>/keys/<provider>`, which must be a regular file with mode 0600.

The `shellGuard` block controls the `bash` shell guard for in-process workers and the bridge. `mode` is `off`, `warn` (the default) or `strict`: `off` skips detection, `warn` prepends one `[shell-guard]` notice per flagged command segment to the output and still runs the command, and `strict` refuses the command without starting it. At most three notices are reported, and each names the typed tool to use instead (`read_file`, `write`, `grep_search`, `glob_files` or `edit_file`). The guard follows nested `bash -c`/`sh -c`, `eval`, `xargs` and `timeout`/`nice`/`stdbuf` wrappers up to a bounded depth. Aliases and shell functions are not inspected, so a command hidden behind them passes the guard. Any other mode is a load error.

The `fastBreaker` block guards the fast Execute path opened by a Research `fast` handoff. `mode` is `off`, `warn` or `enforce` (the default): `off` skips accounting and blocks, `warn` delivers one steering notice per level without tripping, and `enforce` blocks every tool except `workflow_control` and returns the run to Design (or Plan when `redStage` is `plan`). Detection combines three signals: live context (`yellowTokens`, default 32000, and `redTokens`, default 64000; scaled down to 50% and 80% of a known model context window, which is persisted for later tool-only calls), tool turns (`yellowTurns`, default 12, and `redTurns`, default twice that; used when a session emits no usage events), and cumulative spend (`spendBudget`, default `yellowTokens * redTurns`). Yellow asks the agent to summarize into `execution.md`, use targeted slices and finish or hand off. Red stops the fast path: the engine records the reason, appends it to `overrides.md`, and starts the target stage so the remaining work is designed or planned properly; a handoff is not accepted while tripped, although `workflow_control jump` may pick a different stage with a brief. Non-positive values fall back to defaults, and `redTokens` or `redTurns` below their yellow counterpart are raised to it. Any other mode or `redStage` value is a load error.

The engine emits `fast_breaker` events that record the counters and thresholds in effect. Events with level `yellow` or `red` report the observation that crossed a limit, and the event with level `complete` fires when the fast Execute handoff is accepted. Each event carries the tokens, turns, current and peak context, and the yellow/red token and turn limits, so the thresholds can be tuned from real runs instead of guesses.

Auto-tuning is opt-in with `"fastBreaker": {"autoTune": true}`. Every fast Execute appends one JSON line per outcome to `<agentDir>/workflows/workflow/runs/fast-breaker-history.jsonl` (`complete` or `tripped`, with the peak context, window, turns, tokens and timestamp); a fast Execute start reads the last 200 lines. With at least 10 completed samples the engine derives the p90 peak context and turn count, raises or lowers the yellow limits by 10% and clamps them to 0.5–2x of the defaults, keeping red above yellow. The tuned limits are persisted on the run so they cannot shift mid-run, and `fast-stop.md` and the events report how many completed runs they came from. Thresholds set explicitly in `fastBreaker` are never overridden.

Replacement state is kept in `<agentDir>/workflow-<role>-replacement.json`.

### Router data

`router` ranks the configured chains against a LiveBench snapshot. The file is `<agentDir>/workflow-livebench.json`, where `agentDir` is `--agent-dir`, else `$ENDMIN_DIR`, else `~/.endmin-cli`; `router.dataPath` in `<agentDir>/workflow-models.json` overrides it and is used as given. endmin-cli never writes or refreshes the snapshot, so an external tool has to produce it. The file is one JSON object:

| Field | Meaning |
|---|---|
| `fetched` | RFC 3339 timestamp of the snapshot |
| `release` | optional label; it does not affect ranking |
| `models` | model → category → raw LiveBench score |
| `p10`, `p90` | category → percentile, used to normalise a raw score onto 0–1 for the category weights in `router.categories` |
| `prices` | `provider/model` → `{in, out}`, US dollars per million tokens |

`models` keys are matched against a chain entry by `router.aliases`, then the id after the first `/`, then the last path segment, then case-insensitively with a `:tag`, date or `-latest`/`-preview`/`-highspeed` suffix stripped, so `provider/model`, `model` and `model:tag` all resolve. `prices` is keyed by the full `provider/model` and is used only when the provider reports no price of its own. When `p10`/`p90` are missing or degenerate, a score is normalised against a fixed scale instead.

Behaviour:

- A missing file, invalid JSON or an empty `models` object keeps the configured chain order and adds a note naming the path and the reason.
- `router.staleDays` (default 45) sets the age at which the snapshot is reported as stale, and a snapshot without `fetched` is always reported. The note never reorders the chain.
- A model with no score is placed last. `router.unscored` accepts `fallback` and `drop`; unset behaves as `fallback`, and `drop` removes unscored models while at least one scored model remains.

## Workflow binding

`workflow` implements the workflow host contract (`endmin.Host`, declared in `internal/endmin/ports`) on top of an `agent.Runtime`. The engine owns the flow: it creates a fresh ACP session per stage with a `workflow-stage` marker, sends the stage kickoff as a prompt, and drives transitions through `/workflow-next`. Nothing outside the engine can start a prompt.

- Every run installs a harness-owned custom agent at `<agentDir>/agy/gemini/config/agents/endmin/agent.md` and launches `agy acp --agent endmin --gemini-dir <agentDir>/agy/gemini --log-file <agentDir>/agy/logs/acp-<runID>.log`. The isolated gemini dir symlinks `antigravity-cli` to `~/.gemini/antigravity-cli`, so OAuth and app data are shared while the agent configuration stays under harness control. The frontmatter sets `tools: []` (no agy native tools) and lists every bridge tool as eager under `mcpServers: [{name: workflow, ...}]`, so agy cannot declare a native tool by name.
- Every ACP session advertises the harness MCP bridge as `workflow`. The bridge listens on a private unix socket, requires the token from `ENDMIN_BRIDGE_TOKEN` first, and lists all bridge tools regardless of stage; calls to tools inactive in the current stage are refused.
- The bridge exposes the workspace tools `read_file`, `ls`, `glob_files`, `grep_search`, `edit_file`, `write` and `bash` (seen by agy as `mcp_workflow_read_file` …) alongside the engine tools. The typed tools are the advertised path for file work: `read_file` streams any line range and ends with a lines and bytes footer, `glob_files` and `grep_search` honour `.gitignore` and `.git/info/exclude` with case-sensitive matching while always skipping `.git` (there is no global excludes file), and `edit_file` returns a unified diff. The old `read`, `grep`, `find` and `edit` builtins are removed, so their prefixed names are rejected as unknown tools. Reads, listings and searches are confined to the cwd plus the configured additional directories, writes, edits and bash are refused outside Execute, paths inside the agent directory are refused with a pointer to `workflow_read`, and engine rewrites are re-resolved so confinement applies to the final path.
- The bridge also exposes the passthrough tools `web_search` (`{query, count?}`), `fetch_content` (`{url}`), `ask_user` (`{question, options?}`) and `todo` (`{items: [{title, status}]}`). `web_search` uses Brave when `BRAVE_API_KEY` is set and keyless DuckDuckGo HTML otherwise. `fetch_content` accepts only http/https URLs, reads at most 2 MiB and returns at most 64 KiB of text. Both web tools follow the engine's active set, so they work only in stages where the engine activates `web_search` and `fetch_content`. `ask_user` needs an operator UI and returns an error when none is attached. `todo` replaces the list shown in the `todo` widget.
- Native agy tools map to the bridge: `view_file` → `read_file`, `list_dir` → `ls`, `find_by_name` → `glob_files`, `replace_file_content` → `edit_file`, `write_file` → `write`, `run_command` → `bash`, `search_web` → `web_search`, `ask_question` → `ask_user`, and `update_steps` or `manage_task` → `todo`. A bare `read_file` or `edit_file` call is a bridge call only when its arguments match the bridge schema (`path` plus keys such as `offset`/`limit` or `old`/`new`); agy's native keys (`absolutePath`, `TargetFile`, …) keep it native, and an identified native call still triggers `agent_fallback`. Bare-shaped calls get the same active-tool, stage and path checks as the prefixed bridge tools before the stage policy allows them, and the bridge handler re-checks them when it runs. Subagents and `swarm` are left out because the workflow uses `discover_worker` and `implement_worker`; `schedule`, `send_message` and `run_workflow` are left out because the engine owns the flow; `generate_image` is left out because there is no stdlib backend. A direct `manage_task` call is still tolerated as a residual tool and is not routed to `todo`; the model is told to use `todo` instead.
- The harness system prompt is sent as `_meta.antigravity.systemPrompt.append`; agy ignores the top-level `session/new.systemPrompt` field. The harness warns once when the agent does not advertise that capability.
- If agy logs `Agent "endmin" not found, falling back to default`, the next session fails with `agyagent.ErrAgentFallback` and emits `agent_fallback`. A run whose log file never appears emits `agent_unverified` once and continues. An identified native tool call stops the run with `agent_fallback`; unrecognised calls, think steps and the residual `manage_task`, `list_resources` and `read_resource` tools do not.
- The bridge also exposes `workflow_read`, `workflow_ls`, `workflow_grep` and `workflow_knowledge_search` (all reading the store) plus `workflow_check` and `workflow_evidence`. The check tool runs only the commands detected in the workspace or listed in `.endmin/checks.json`; in Execute it executes them in the working tree, which is why `OnToolCall` allows it without a per-call path check. Output caps match the `llm` tools: 2000 lines per read and 200 `workflow_grep` matches. The ACP `fs/read_text_file` hook and the `llm` read-only mount serve the same bytes.
- Virtual paths are gated like disk paths: `StageReadProblem` and `StageListProblem` clean the path, reject escapes and other runs, apply the research restrictions, and allow `knowledge/index.md`, `knowledge/entities/*.md` and `knowledge/chunks/*.md`. Native `read` and `write` calls on a store path are denied with `workflow.ErrNativeVirtual`, which names `workflow_read`.
- `workflow_handoff` and `workflow_start` end the current turn: the bridge cancels the ACP turn and the driver applies the engine transition when the turn settles. A handoff is only accepted when the stage schema accepts it.
- The engine reports `output_rejected` (`stage`, `violations`), `output_accepted` (`stage`, `path`, `outcome`) and `verdict` (`stage`, `verdict`, `reason`) through the host, and `workflow` re-emits them as workflow events.
- Stage modes come from the marker: `plan` for Research, Design and Plan, `default` for Execute and for ad-hoc turns without a live stage.
- `StagePolicy` gates every ACP permission request: tools inactive in the stage are rejected, writes are rejected outside Execute, paths outside the working directory (plus the agent directory) are rejected, and the engine's own `OnToolCall` gate is applied before deferring to frontend policies. Store paths take the virtual branch first: reads are served from `Store.FS`, while native writes and other virtual reads are denied with `ErrNativeVirtual`.

`agy acp` has no mid-turn steer, so operator text with `deliverAs: "steer"` is queued at the front and delivered once the current turn settles, while follow-ups are queued at the back. Commands (`/workflow`, `/workflow-begin`, `/workflow-next`, …) are intercepted by the driver and never reach `agy` as prompts.

The tool guard only acts on executing calls (`in_progress`/`completed`) that never passed through a permission request. Calls that target the `workflow` bridge, think steps and the residual agy tools are left alone; a positively identified native agy tool (by `name` or by a `Read File`-style title) reports `agent_fallback` and stops the run. After a guarded cancel the driver queues a governance notice at the front so the stage continues, and stops re-prompting after three consecutive notices.

## Web UI quick provider setup

`/config` opens with a **Quick setup: add a model provider** card. Pick a provider preset, paste a key and click **Test connection**; the test lists the models the endpoint reports (or probes one chat completion when the endpoint has no `/models`), then **Save** stores the key and makes the selected model your default preference. Presets cover OpenAI, Anthropic, Gemini, OpenRouter, DeepSeek, Groq, Mistral, Z.ai, Ollama Cloud, OpenCode Go and Ollama on this machine, with the base URL and tool/JSON-schema flags filled in; only "Other" asks for a name and base URL. Keys are write-only: the card shows at most an `…abcd` hint from the stored secret, and test/save responses never echo the key. In multi-user mode the test request and the saved base URL go through the tenant egress guard, so a blocked target is reported before the secret is written.

A stored key is reused when the key field is left blank. Everything the card writes is the same `workflow-models.json` the CLI uses, so power users can still use **Advanced model configuration** for raw JSON, roles, limits, routing, presets and the driver; the quick card never switches the driver for you.

## RPC mode

`endmin-cli` with no subcommand serves JSONL on stdio: one complete JSON object per `\n`-terminated line. stdout carries only protocol records; logs go to stderr. Every command accepts an optional `id` that the response repeats, and each command runs concurrently except `shutdown`.

Commands:

| Command | Fields | Data |
|---|---|---|
| `start_run` | `text` or `message`, `cwd?`, `addDirs?`, `model?`, `effort?` | `{runId}` |
| `abort` | `runId` | `{runId}` |
| `steer` | `runId`, `message` | `{runId}` |
| `follow_up` | `runId`, `message` | `{runId}` |
| `permission_response` | `runId`, `requestId`, `optionId?` | `{runId}` |
| `ui_response` | `runId`, `id` or `requestId`, `value?`, `ok?` | `{runId}` |
| `get_state` | `runId?` | one state, or `{runs}` for all |
| `get_runs` | – | `{runs}` |
| `set_model` | `runId`, `model` | `{runId}` |
| `set_effort` | `runId`, `effort` | `{runId}` |
| `get_models` | – | `{models}` |
| `close_run` | `runId` | `{runId}` |
| `shutdown` | – | `{status}` |

`prompt` is rejected with `success:false`: there is no raw-prompt path. Malformed JSON yields a `parse` error response without an id and the server keeps serving. EOF on stdin closes all runs and exits.

Responses:

```json
{"id":"1","type":"response","command":"start_run","success":true,"data":{"runId":"…"}}
{"type":"response","command":"parse","success":false,"error":"Failed to parse command: …"}
```

Events are the `core.Event` shape, with `runId` on every record:

```json
{"type":"turn_start","runId":"…","time":"…","data":{…}}
```

Agent event types: `turn_start`, `turn_end`, `message_chunk`, `thought_chunk`, `tool_call`, `tool_call_update`, `plan`, `mode_update`, `usage`, `permission_request`, `permission_resolved`, `error`, `session_update`. Workflow event types add `stage_update`, `session_start`, `model_update`, `effort_update`, `tools_update`, `policy_violation`, `agent_fallback`, `agent_unverified`, `ui_notify`, `ui_status`, `ui_widget`, `ui_request`, `bridge_reject`, `output_rejected`, `output_accepted`, `verdict`, `knowledge_indexed`, `knowledge_failed`, `check_started`, `check_finished` and `evidence_report`.

`cmd/endmin-cli mcp-bridge --socket <path>` is the bridge helper the workflow host advertises to `agy`; the token comes from `ENDMIN_BRIDGE_TOKEN`. `cmd/endmin-cli version` prints the build version. `cmd/endmin-cli workflow ls`, `workflow cat` and `workflow export` inspect and export the embedded store without starting a run.

## Multi-user mode (OIDC)

`cmd/endmin-web --oidc-issuer <issuer>` swaps the single-user server for a multi-tenant SaaS front end. Authentication is delegated to an external OpenID Connect provider; endmin-cli implements the Relying Party side (authorization code flow with PKCE S256, state and nonce, ID token, UserInfo, refresh, RP-initiated logout, back-channel and front-channel logout). It never stores passwords.

Provider client settings:

- Redirect URI: `<external-url>/auth/callback`
- Post-logout redirect URI: `<external-url>/signed-out`
- Back-channel logout URI: `<external-url>/auth/backchannel-logout` (POST, `logout_token` form field)
- Front-channel logout URI: `<external-url>/auth/frontchannel-logout` (GET, `iss` and `sid` query parameters)

Flags: `--oidc-issuer`, `--oidc-client-id`, `--oidc-client-secret-file` (or `ENDMIN_OIDC_CLIENT_SECRET`; there is deliberately no plain secret flag), `--external-url`, `--oidc-scopes`, `--oidc-username-claim`, `--oidc-admin-claim`, `--oidc-admin-values`, `--oidc-allowed-claim`, `--oidc-allowed-values`, `--oidc-client-auth`, `--oidc-prompt`, `--oidc-max-age`, `--oidc-acr-values`, `--data-dir`, `--antigravity own|shared|off`, `--antigravity-client-id` (or `ENDMIN_ANTIGRAVITY_CLIENT_ID`), `--antigravity-client-secret-file` (or `ENDMIN_ANTIGRAVITY_CLIENT_SECRET`), `--tenant-driver agy|api`, `--provider-allow-cidr` (repeatable, or `ENDMIN_PROVIDER_ALLOW_CIDR` comma-separated), `--secure-cookies` (defaults to true for an https external URL), `--session-ttl` (default 168h). The operator settings store still supplies `web.addr`, `log.level`, `web.max_runs` and `agy.path`.

Claims:

- Identity is `issuer` plus `subject`; the user id is a truncated SHA-256 of both and every per-user directory derives from it. The profile is refreshed on each login.
- Username comes from `--oidc-username-claim` (default `preferred_username`), then `email`, then `sub`. The display name and email come from the `name` and `email` claims.
- When `--oidc-admin-claim` is set, admin access is claim-driven: the claim must contain one of `--oidc-admin-values`. The admin toggle in the UI is then read-only. Without an admin claim, the first user ever created becomes an administrator and admins can be managed in the UI (the last administrator cannot be demoted or disabled).
- When `--oidc-allowed-claim` is set, login is denied unless that claim matches one of `--oidc-allowed-values`.

Directory layout (mode 0700, `<data-dir>` defaults to `<agent-dir>/tenants`):

```
<data-dir>/accounts.db
<data-dir>/oidc-cookie.key
<data-dir>/users/<user-id>/agent
<data-dir>/users/<user-id>/workspace
<data-dir>/users/<user-id>/home
```

Each tenant gets its own settings database under `agent/`, so model keys and secrets are per user. The operator's environment, including operator API keys, is never inherited: tenant subprocesses start from `core.MinimalEnv()` (PATH, LANG, LC_*, TZ, TERM) plus HOME/XDG from the tenant home. Brave search keys come only from the tenant settings.

Antigravity modes:

- `own` (default): the tenant home is `<data-dir>/users/<user-id>/home`, and the user either uses the **Sign in with Google** button on `/config` or pastes their own `~/.gemini/antigravity-cli/antigravity-oauth-token` in the advanced box.
- `shared`: only administrators get this mode; every other user falls back to `own`. For admins, no tenant home is set and HOME points at the operator's real home, so they use the operator's existing agy login. Administrator status comes from `--oidc-admin-claim`/`--oidc-admin-values` or from the admin toggle when no admin claim is configured; demoting a user takes effect on their next tenant start.
- `off`: no Antigravity at all; the `api` driver is forced and Antigravity models are filtered out.

Google sign-in (web UI, `own` mode): the Antigravity card on `/config` runs the same Google PKCE authorization-code flow `agy` uses. Click **Sign in with Google**, sign in at antigravity.google, paste the code the page shows into the box and click Connect. The server exchanges the code and writes `~/.gemini/antigravity-cli/antigravity-oauth-token` in the tenant home with mode 0600, so nothing has to be copied out of a token file. `agy` refreshes the token on its own afterwards; endmin never stores a refresh token separately. The advanced box still accepts a pasted token file as a fallback.

The sign-in runs Antigravity's own Google client off-product, which is unofficial; Google may restrict accounts that use it, so the feature is opt-in per operator and the paste fallback remains. Credentials come from `--antigravity-client-id` (default: the public Antigravity client id) and `--antigravity-client-secret-file` (or `ENDMIN_ANTIGRAVITY_CLIENT_ID` and `ENDMIN_ANTIGRAVITY_CLIENT_SECRET`); the file form is preferred because the secret is never logged. Without a configured client secret endmin scans the operator's `agy` binary (`--agy`/`agy.path`, otherwise `agy` on `PATH`) once for the secret belonging to the configured client id. If the scan finds nothing the card reports that Google sign-in is not configured and users fall back to pasting the token file.

### Provider egress guard (multi-user)

- Tenant LLM traffic is dialled through a guarded client: loopback, private, link-local (including the cloud metadata address), CGNAT, multicast and other non-public targets are refused at connect time. Redirects are refused and `HTTP(S)_PROXY` is ignored, so a tenant provider URL cannot reach anything the operator did not intend.
- `--provider-allow-cidr` (repeatable, or `ENDMIN_PROVIDER_ALLOW_CIDR` as a comma-separated list) accepts CIDR prefixes or bare IPs that tenants may use as provider targets, for example `--provider-allow-cidr 10.0.0.0/24`. Invalid values fail startup.
- Tenant model saves whose provider `baseURL` resolves to a blocked address are rejected with a field error, so users get feedback before the first request.
- Known gap: the agent web-fetch tool (`fetch_content`) is not yet guarded and can still reach internal addresses.

Isolation guarantees and limits: tenants run under the same OS user. File tools, browsing and the working directory are confined to the tenant workspace, the agent directory is separate, and subprocess environments are scrubbed. Model-issued shell commands are not OS-sandboxed — they run as the same OS user, so files outside the workspace remain reachable by a hostile tenant. Run each tenant under its own UID or in a container if tenants are mutually untrusted, and terminate TLS in front of the service (or use `--secure-cookies` appropriately).

## Governance

- Prompts originate only from the workflow engine. Frontends can start runs, steer, follow up, abort and answer permissions, but cannot inject prompt text.
- `steer` and `follow_up` route through the engine's operator-input API. Because `agy acp` has no mid-turn steer, steering is queued at the front and delivered when the current turn settles; follow-ups are queued at the back.
- `abort` sends ACP `session/cancel`, resolves pending permissions as cancelled and waits for `stopReason:"cancelled"` (then kills the process if the cancel grace expires).
- Permission chain order: `StagePolicy` → extension policies → `WithPolicy` → frontend `RespondPermission`. A frontend that does not answer within the permission timeout is treated as a reject; cancellation always wins.
- `StagePolicy` rejects writes, deletes, moves and command execution outside Execute, rejects tools inactive in the stage, rejects paths outside the working directory plus additional directories, and applies the engine's own tool gate first.
- The tool guard cancels turns whose executing tool calls bypassed a permission request, queues one governance notice, and stops re-prompting after three consecutive violations. With the custom agent, only positively identified native agy tools stop the run; everything else keeps the existing stage policy.
- The custom agent, the eager `mcpServers` tool listing, the `_meta` system prompt append and the fallback log line are verified against agy 1.5.22. Another `agentInfo.version` logs a warning, and an unreachable or silent agy is reported as `agent_unverified` rather than trusted.

## End-to-end test

The real-`agy` test is opt-in and skipped by default:

```
ENDMIN_E2E=1 go test ./e2e -run TestAgyResearchTurn -v
```

It builds `cmd/endmin-cli`, creates a temporary git repository, starts a run and waits up to five minutes for the first Research `turn_end`. It consumes real `agy` quota, so do not run it in CI without a dedicated account.

## Known risk

Gate G2 is still open: no live `session/request_permission` was observed because the test account had no model quota. The permission request and response shapes, and the permission option kinds, follow the public ACP v1 schema and are exercised against the scripted fake agent in tests. The first live run with quota should re-check the wire shape (`docs/ref/agy-acp.md`, `/tmp/acpprobe`) and adjust `acp/types.go` and the fake if agy differs.

## Library API

`core.New` owns configuration. `WithDriver` selects the primary driver: `AgyDriver` (the default), `ACPDriver` for an external ACP command, or `APIDriver` for the in-process OpenAI-compatible agent. `StartRun` spawns one long-lived primary agent per run, builds the workflow host and merges agent and workflow events into one `Event` stream, ordered per source. `Run` exposes `Events`/`Subscribe`, `Steer`, `FollowUp`, `Abort`, `RespondPermission`, `RespondUI`, `SetModel`, `SetEffort`, `State` and `Close`. `Core` exposes `Run`, `Runs`, `Models` and `Close`. There is no method that sends a raw prompt.

Permission decisions follow a chain: the stage policy first, then extension policies, then the `WithPolicy` policy, then the frontend through `RespondPermission`. `Extension` (and the optional `PolicyExtension`) contribute event hooks and policies. Prompt rewriting is not offered because the engine owns prompt text.
