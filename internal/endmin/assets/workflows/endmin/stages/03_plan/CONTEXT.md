# Plan

**Inputs:** The run's `task.md`, `design.md`, earlier handoffs such as `research.md`, any run notes named in the kickoff, and project source or files outside the repository named by the task via `read_file`, `grep_search`, `glob_files` and `ls` (read-only) to confirm signatures, call sites, and test locations. Read only what the plan needs.

Turn the design into ordered, file-specific changes and focused verification commands. Record dependencies and non-goals. Use `get_symbols` and `code_impact` on the touched files or symbols, then name the check names and affected tests in Verification. For each fact Execute must confirm, give a fallback path so Execute can adapt instead of stopping. No project edits.

Save `plan.md` (at most 16 KiB) with the ordered work, paths, acceptance criteria, and checks. Reference files and symbols instead of pasting code; if it runs long, merge repetitive per-package steps into one step with a list of packages. Outcome: `advance`; `blocked` only when the design cannot be planned, with the reason.

## Output

- Headings: Steps, Verification, Risks
- Outcomes: advance, blocked
