# Plan

**Inputs:** The run's `task.md`, `design.md`, earlier handoffs such as `research.md`, any run notes named in the kickoff, and project source or files outside the repository named by the task via `read_file`, `grep_search`, `glob_files` and `ls` (read-only) to confirm signatures, call sites, and test locations. Read only what the plan needs.

Turn the design into ordered, atomic, human-reviewable steps. Each step must cover one cohesive concern, keep its diff small enough for a human to review in isolation (typically a few closely related files), leave the codebase buildable with its tests passing, and name its own focused verification check. Order the steps by dependency so each one can land on its own, and record non-goals. Execute dispatches one atomic step per implementation pass, so every step must be self-contained enough to execute and review independently. Use `get_symbols` and `code_impact` on the touched files or symbols, then name the check names and affected tests in Verification. For each fact Execute must confirm, give a fallback path so Execute can adapt instead of stopping. No project edits.

Save `plan.md` (at most 16 KiB) with the ordered work, paths, acceptance criteria, and checks. Stay within the cap by referencing file paths, symbol names, and concise specifications instead of pasting code; never merge distinct reviewable tasks into one oversized step to save space. Outcome: `advance`; `blocked` only when the design cannot be planned, with the reason.

## Output

- Headings: Steps, Verification, Risks
- Outcomes: advance, blocked
