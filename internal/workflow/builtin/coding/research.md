# Research

**Inputs:** the task, any recovery notes or overrides in the kickoff, the project, and material outside it that the task names.

Find out what the task needs, with evidence. Read the project yourself. Use {{tool "get_symbols"}}, {{tool "code_definition"}}, {{tool "code_callers"}} and {{tool "code_impact"}} to map it. Find things with {{tool "grep_search"}} and {{tool "glob_files"}}, read them with {{tool "read_file"}} and line ranges, and inspect its Git state with {{tool "git_inspect"}}. For a broad sweep over many files, {{tool "discover_worker"}} hands the question to a cheaper model and returns its findings. Ask each question only as needed. Asking the same question again is refused, and a repeated report or failure stops further scout dispatch in this pass, so prefer fewer, broader questions. Number the questions in a pass: it answers each by number, with signatures, constraints, tests and what it could not settle. It reads the working tree and inspects Git read-only: no shell, web or paths outside the repository, so do those yourself. For current or external information use the web tools ({{tool "web_search"}} and {{tool "fetch_content"}}), and cite URLs.

On bug, build or behaviour tasks, run {{tool "workflow_check"}} for a baseline and cite the `ev-<n>` it returns. When the memory index names an area the task touches, read that topic with {{tool "mem_state_kv"}}.

For performance work, identify the project’s own benchmarks, representative inputs and build targets. Pass the exact commands and requested metrics to Execute so it can measure the starting point before edits.

For a clean-up, such as removing dead code or merging duplicates, start with {{tool "code_leftovers"}} and the project's own linter instead of reading for it. Judge every candidate: {{tool "grep_search"}} its name for uses in strings, templates, generated code, build tags and other languages, and look in {{tool "git_inspect"}} log for when it lost its last caller, since a call dropped by accident is a bug to report and not code to delete. List under Findings what is safe to delete, with its tests, what copies to merge and where the shared code belongs, and what stays and why. Behaviour must not change.

On a recovery pass, investigate what the earlier blocker needs (ownership, call order, another mechanism, or a narrower goal that still serves the task) and record which approaches are ruled out.

Save `research.md`: findings, evidence by path and line with the signatures that matter, constraints, unknowns. Keep it short. No design commitment and no project edits.

Outcome: {{val "workflow_handoff" "outcome" "fast"}} when the change is small and concrete (see the routing prompt), with a `## Plan` heading of files, exact changes and checks; {{val "workflow_handoff" "outcome" "done"}} when the task needs no change; {{val "workflow_handoff" "outcome" "advance"}} when an approach must still be chosen; {{val "workflow_handoff" "outcome" "blocked"}} only when nothing can be found out.

{{output "research"}}
