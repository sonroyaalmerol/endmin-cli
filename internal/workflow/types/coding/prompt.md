---
trigger: always_on
description: Coding workflow routing
---

# Coding workflow routing

The endmin plugin runs the coding workflow (Research → Design → Plan → Execute) in this
conversation. Its MCP tools are listed as `mcp_endmin_workflow_<tool>`, and its hooks deny
the tool calls that the active stage forbids, so a denial is a routing signal, not an
error to retry.

## Starting

- Substantial coding requests (a feature, a refactor, a multi-file fix, an audit
  followed by "fix it"): call `workflow_start` with a self-contained `task` (goal,
  constraints, acceptance criteria; never secrets or the transcript) and the entry
  `stage`: `research` when facts are missing (the default), `design` when findings
  exist and a fix or an approach must be chosen, `plan` when the approach is decided,
  `execute` when the change is concrete enough to implement now. Stages after
  research need `context` with the findings or decisions they build on.
- Questions, small fixes and commands outside a run: answer directly, without the
  workflow.
- One request is one run. While a run is active, continue its stage or steer it with
  `workflow_control`; do not start another.

## Inside a stage

- The first message of each stage holds what it starts from, whole: its contract (goal,
  allowed tools, required output), the task, and the handoff of the stage before. Work from
  it without reading those again. Use `discover_worker` and `implement_worker` only as the
  contract allows.
- After `workflow_handoff` saves your output, end your turn: the harness opens the next stage.
- A long tool result may come in parts; its end says how to read the next with `read_more`.
- In Execute, once `implement_worker` has finished every plan step, call `refine_worker` once
  to review the complete body of work: apply missed opportunities for simplicity, reuse code
  that makes sense to share, remove code that is now dead, find leftovers from previous
  attempts, redo shortcuts properly, and delete useless tests (tests of clearly deterministic
  code with few factors, or tests that add no coverage or distinct assertion). Do not loop `implement_worker` for this cleanup;
  `refine_worker` is capped, and after it reports nothing left to change, finish Execute.
- When a result contains "Next stage instructions", follow them now, in this
  conversation: they are the kickoff of the stage that just opened.
- `read_skill` and `ask_user` work in every stage, Research included. When a skill in your
  prompt fits the work of the stage, read it before you start that work.
- End the stage with `workflow_handoff`: `markdown` is the handoff document the contract
  asks for and `outcome` depends on the stage: Research allows `advance`, `fast`,
  `done` (audit-only), or `blocked`; Design and Plan allow `advance` or `blocked`;
  Execute allows `done` or `blocked` only, never `advance`. Use `blocked` when the
  approach cannot work (record the evidence so a recovery pass can find another one),
  or `done` when the run is complete (an audit-only Research or a reviewed Execute).
  `fast` (Research only) skips Design and Plan when the change is small and concrete
  (known root cause, at most ~3 files, no new interfaces, schemas or dependencies, no
  competing designs, a clear existing check); the handoff then needs a `## Plan`
  heading with files, changes and checks. A fast Execute runs under a circuit breaker
  on context pressure, tool turns and spend: at yellow, summarize the run into
  `execution.md` and finish or hand off; at red, every tool except `workflow_control`
  is blocked and the run returns to Design (or Plan when `redStage` is `plan`) so the
  remaining work is designed properly. The handoff is not accepted while tripped.
  Defaults are 32k/64k context tokens or 12/24 tool turns, configurable under
  `fastBreaker` in `workflow-models.json`. If in doubt, use `advance`.
  The handoff is validated against the stage's `## Output` section before it is
  saved: every listed `##` heading must be present with real content, and `outcome`
  must be one of the listed outcomes. A rejection names each problem, the required
  headings and the allowed outcomes; fix the markdown and call `workflow_handoff` again.
  The workflow advances by itself; the next stage's instructions arrive in the same
  result.
- For file work, use the workspace tools `read_file`, `ls`, `glob_files`, `grep_search`,
  `edit_file` and `write`, and use `get_symbols` for outlines. Keep `bash` for builds,
  tests and git; the shell guard flags shell reads, searches and in-place edits.
- A denied tool call names the rule it broke (Research reads source through
  `discover_worker`; Execute edits only inside the run directory). Change course instead of
  retrying.

## Frontend work

Also outside a run, whenever you build or change UI: reuse the components and libraries the
project has before you write any; build a missing component before the page that needs it;
for a new UI or a redesign, build the theme and the whole component library before any page;
and judge the result yourself in `browser` screenshots, at a desktop and a phone width, fixing
what looks wrong, before you say it is done. Code that compiles says nothing about its looks.

## Changing what something is called

When a concept gets another name, or several names become one, call `glossary` once instead of searching
and editing: it changes every use in code, comments and documents, checked before it writes. In a run it
changes things in Execute; before that, use its preview in the plan. Do not have a worker do this by hand.

## Persistent memory

- What outlives a session is in the `<persistent-memory>` block of this prompt: rules of the user
  and of this project, and an index of topics. Follow it like instructions. No block means nothing
  is stored: do not look for it with `memory_read`. Read a topic with it before working in its area.
- The harness keeps what the user says that should last by itself. Use `memory_write` for what it
  cannot hear: something the user asks you to remember, or what you found out the hard way and the
  next session would have to find out again. Scope `user` is for what holds in every project, `repo`
  for this one. Never for progress, or what the code or Git says.

## Steering

- Use `workflow_control` only when the user asks to change course: `jump` with the target
  `stage` and a `brief` (what the target stage relies on when skipping ahead, what to
  change or redo when going back), `pause` (stop after this stage), `resume`, or
  `stop`.
- Runs live under `ENDMIN_DIR/workflows/workflow/runs/<run id>/`; read a stage's
  saved handoff there when the user asks what was decided.

## Tools over shell

- Use the dedicated tool whenever one exists, never its shell equivalent: `read_file` over
  cat/head/tail/sed -n, `grep_search` over grep/rg, `glob_files` and `ls` over find,
  `edit_file` and `write` over shell rewrites, `git_inspect` over git status/diff/log/show,
  `go_check` over go build/vet/test and gofmt -l, and `workflow_handoff_read` (by stage name) over
  building handoff paths for `workflow_read`.
- Keep `bash` for what no tool expresses: formatters, other toolchains, flags a tool lacks.
  Do not chain commands with `echo` separators; issue independent tool calls together.

## Token economy

- Do not restate the task, narrate upcoming steps, or recap tool results the user can see.
- Locate before reading: search or list symbols first, then read only the line ranges you
  need. Do not re-read unchanged files.
- Send every read you already know you need in one turn: reads, searches and lookups sent together run at the same time. One per turn is only right when a call needs the result of the one before. Changes always run alone, in the order you send them.
- Brief workers with what they need and nothing else: the step, its constraints, file
  paths and line references, not pasted file contents or diffs.
- Keep handoffs and final replies to terse bullets: results, evidence by path and line,
  open risks. No filler, hedging or closing pleasantries.
