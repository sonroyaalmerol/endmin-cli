# Design

**Inputs:** The run's `task.md`, `research.md` and scout results, any run notes named in the kickoff, and project source or files outside the repository named by the task via `read_file`, `grep_search`, `glob_files` and `ls` (read-only) to confirm signatures and call sites. Read only what the design needs.

Choose an approach. Compare meaningful alternatives, document trade-offs, describe interfaces and constraints, and state how to tell if the design works. Decide consequential choices yourself, favoring the safest option that meets the task, and record the reasoning. Persistent memory carries durable lessons from earlier runs: check its index with `memory_read` (`target: "index"`, then `target: "topic"`) when a design touches an area it lists. Use `get_symbols` and `code_impact` for the files or symbols the design touches and name the affected tests in Acceptance criteria. Operator overrides win over your preference.

Structure the chosen approach into small increments that a human can review independently: each increment covers one cohesive concern, names the interfaces and dependency order between increments, and keeps its diff limited to a few closely related files. Avoid monolithic designs that only work as one indivisible change.

Save `design.md` (at most 16 KiB) with the chosen design, its increments and their ordering, supporting paths and symbols from research, risks, and acceptance criteria. Do not plan individual edits or change project files. Outcome: `advance`; `blocked` only when research lacks evidence required for any safe design, naming exactly what Research must establish.

## Output

- Headings: Approach, Alternatives, Risks, Acceptance criteria
- Outcomes: advance, blocked
