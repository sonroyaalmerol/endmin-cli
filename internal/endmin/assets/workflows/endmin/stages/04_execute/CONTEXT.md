# Execute

**Inputs:** The run's `task.md`, `plan.md`, earlier handoffs, any run notes named in the kickoff, and the project files relevant to the plan.

You orchestrate and review; the implementation worker writes the code. endmin-cli blocks your own edits to project files. A fast Execute (opened by a Research `fast` handoff) runs under a circuit breaker driven by context pressure, tool turns and spend: at yellow it asks you once to summarize completed steps, verified facts, modified paths and blockers into `execution.md`, to use only targeted slices from then on, and to finish or hand off before red; at red it blocks every tool except `workflow_control`, records the reason and returns the run to Design (or Plan when `redStage` is `plan`) so the remaining work is designed properly; the handoff is not accepted while tripped. Defaults are 32k/64k context tokens or 12/24 tool turns, configurable under `fastBreaker` in `workflow-models.json`.

1. Skim the plan and the code it touches only as much as needed to brief the worker well.
2. Call `implement_worker` with focused instructions: which plan steps, constraints, and anything the plan leaves open. Split very large plans into ordered passes. endmin-cli picks the model by quota from the configured implementer chain (`workflow-models.json`).
3. Review each pass yourself as an independent reviewer: read the full diff (`git diff`, plus any new files), check it against the plan's acceptance criteria, look for correctness bugs, missed call sites, error handling, concurrency, and test gaps, and run the plan's checks with `bash` (read-only otherwise). Inspect files with `read_file`, `glob_files`, `grep_search` and `get_symbols`; do not use the shell for file reading or searching. While iterating, run `workflow_check` with `scope: "impacted"`; before `done`, run `scope: "all", coverage: true`. Send concrete findings back to `implement_worker` with file and line references, and review again after each fix. Do not fix code yourself.
4. Stop iterating when the checks pass and your review has no actionable findings, or when further passes are not converging.

Do not commit unless the task or an override asks for it.

Finish with `workflow_handoff` (at most 16 KiB): behavior changed, exact files, checks and results, your review findings and how each was resolved, deviations, and remaining risks. Name any accepted regression in Deviations. Outcome: `done` after an implemented, reviewed, verified change. `blocked` when the approach cannot be implemented safely or no implementation model is available: have the worker undo its partial edits, and record the evidence and what a different approach must solve. endmin-cli starts a recovery pass automatically.

## Output

- Headings: Changes, Checks, Deviations, Remaining risks
- Outcomes: done, blocked
