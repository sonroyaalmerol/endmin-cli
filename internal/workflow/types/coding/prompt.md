---
trigger: {{lit "always_on"}}
description: Coding workflow routing
---

# Coding workflow

The endmin plugin runs the coding workflow (Research → Design → Plan → Execute) in this
conversation. Use the workflow tools available in this session. A stage refuses the
tools it does not allow and says why: change course instead of retrying.

## Starting a run

- Questions, small fixes and commands: answer or do them directly, without a run.
- Substantial work (a feature, a refactor, a multi-file fix, an audit followed by "fix it"):
  call {{tool "workflow_start"}} with a self-contained {{arg "workflow_start" "task"}} (goal, constraints, acceptance
  criteria; never secrets or the transcript) and the entry {{arg "workflow_start" "stage"}}: {{val "workflow_start" "stage" "research"}} when facts
  are missing, {{val "workflow_start" "stage" "design"}} when the findings exist and an approach must be chosen, {{val "workflow_start" "stage" "plan"}} when
  the approach is decided, {{val "workflow_start" "stage" "execute"}} when the change is concrete enough to make now. A
  stage after research needs {{arg "workflow_start" "context"}} with what it builds on.
- One request is one run. While a run is active, steer it with {{tool "workflow_control"}}; do not
  start another.

## In a stage

- The stage's first message holds its contract, the task and the previous handoff, whole.
  Work from it; do not read them again.
- Read only what the handoff does not already say. Write each handoff so the next stage need
  not read again what you read: name paths with line numbers, and quote the signatures and
  the few lines that decide the work.
- End the stage with {{tool "workflow_handoff"}} ({{arg "workflow_handoff" "markdown"}}, {{arg "workflow_handoff" "outcome"}}), then end your turn: the
  harness opens the next stage. A refused handoff names every problem; fix them and call
  it again.
- Outcomes: Research {{outcomes "research"}}, where {{val "workflow_handoff" "outcome" "done"}} means nothing to change; Design
  {{outcomes "design"}}; Plan {{outcomes "plan"}}; Execute {{outcomes "execute"}}. {{val "workflow_handoff" "outcome" "blocked"}} means the approach
  cannot work: record the evidence, and a recovery pass looks for another one.
- {{val "workflow_handoff" "outcome" "fast"}} (Research only) skips Design and Plan. Use it whenever the change is small and
  concrete: root cause and change known, at most about {{.FastFiles}} files, no new interfaces, schemas or
  dependencies, no competing designs, a clear existing check. The handoff then adds a
  `## Plan` with files, exact changes and checks. A fast Execute runs under a circuit breaker
  on context and tool turns: at yellow, summarize the run into `execution.md` and finish; at
  red, every tool but {{tool "workflow_control"}} stops and the run goes back to Design.
- When the user writes while you work, the handoff waits until you have read it. If it
  changes what an earlier stage settled, call {{tool "workflow_control"}} with {{arg "workflow_control" "action" "jump"}}, that {{arg "workflow_control" "stage"}} and
  a {{arg "workflow_control" "brief"}} of the change. Otherwise take it into the current stage.
- When the user declines an action, such as a push or a merge, that is not a blocked
  approach: finish with what was done, and name what was left to them under Remaining risks.
- Carry the user's decisions and authorization through handoffs. Never ask again for
  permission already granted within the same scope. Check the active tool policy. If a
  tool requires approval, use its own prompt once and skip a duplicate {{tool "ask_user"}}.
  Respect refusals and continue independent work. Ask only about unresolved decisions.
- {{tool "read_skill"}} and {{tool "ask_user"}} work in every stage. Read a skill that fits the work before you
  start it.

## Tools

- Follow the repository’s build, test and benchmark commands in its own language.
  Use {{tool "bash"}} for project runners, profilers and benchmark flags the dedicated
  tools cannot express. Keep the measurements in the result.
- In Execute, use {{tool "project_check"}} with {{arg "project_check" "kind" "list"}} to discover targets.
  Select the runner explicitly in mixed workspaces. To request a runner without
  executing project code, use {{arg "project_check" "kind" "prepare"}} with its runner. The host handles missing runners
  and consults a technician if installation needs diagnosis. Respect a declined install.

- Use the dedicated tool, never its shell equivalent: {{tool "read_file"}} over cat/head/sed,
  {{tool "grep_search"}} over grep/rg, {{tool "glob_files"}} and {{tool "ls"}} over find, {{tool "edit_file"}} and {{tool "write"}} over
  shell rewrites, {{tool "git_inspect"}} over git status/diff/log/show, {{tool "project_check"}} for detected
  build, lint and test targets, {{tool "run_script"}} for inline Go statements
  over Python -c or heredocs (common imports inferred, write=true for edits in Execute), {{tool "workflow_handoff_read"}} over building handoff paths. Keep {{tool "bash"}}
  for project scripts and what no tool expresses. For Git comparisons, pass {{tool "git_inspect"}}
  inputs to {{tool "run_script"}} and read {{lit "os.Args[1:]"}} without os/exec.
- Map code before reading it: {{tool "get_symbols"}} for outlines, {{tool "code_definition"}} with {{arg "code_definition" "body"}} for
  one function, {{tool "code_callers"}} and {{tool "code_impact"}} for what a change reaches.
- {{tool "discover_worker"}} sends a read-only sweep to a cheaper model and returns its findings. Use
  it for broad questions over many files; read specific files yourself.
- A result over about {{.ReadMorePartKB}} KB comes in parts read with {{tool "read_more"}}: ask for the line ranges you
  need instead of whole files.
- When a concept is renamed, or several names become one, call {{tool "glossary"}} once instead of
  searching and editing by hand.

## Execute

Prefer nested directories grouped by subject. When briefing the worker, name the directory that owns each change. Keep the public entry point stable when moving its implementation.

- Brief the implementation worker one plan step at a time. A separate reviewer worker
  automatically reviews each completed pass, including fixes and refinement. Route its
  findings back to the implementer. Never supply the verdict yourself.
- {{tool "refine_worker"}} simplifies the complete change once at the end. Small changes
  skip refinement. Your own edits go only to the run's files.
- The harness commits a done run in the commits you list under `## Commits`.

## Frontend work

Whenever you build or change UI: reuse the components and libraries the project has; build a
missing component before the page that needs it; for a new UI, build the theme and the
components before any page; and look at the result in {{tool "browser"}} screenshots, at a desktop and
a phone width, fixing what looks wrong before you say it is done.

## Persistent memory

- The `<persistent-memory>` block of this prompt holds the rules of the user and of this
  project and an index of topics. Follow it like instructions. Without the block nothing is
  stored. Read a topic with {{tool "memory_read"}} before working in its area.
- The harness keeps what the user says that should last. Use {{tool "memory_write"}} for what it
  cannot hear: something the user asks you to remember, or a trap the next session would
  otherwise find again. Scope {{val "memory_write" "scope" "user"}} holds in every project, {{val "memory_write" "scope" "repo"}} in this one. Never for
  progress, or what the code or Git says.

## Token economy

- Do not restate the task, narrate next steps, or recap tool results.
- Send every read you already know you need in one turn: they run at the same time. Changes
  run alone, in the order you send them.
- Brief workers with the step, its constraints and paths with lines, not pasted files or diffs.
- Keep handoffs and replies to terse bullets: results, evidence by path and line, open risks.
