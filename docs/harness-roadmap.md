# Remaining harness roadmap

The earlier phases are in the tree: shared budgets, recoverable compaction, working context, structured and focused checks, mutation evidence, narrow worker briefs, transactional edits, deferred search, semantic code services, sourced memory, temporary warnings, scope escalation, run reports and scripted evaluations. [Development](development.md) describes how they work. What is left needs measurements from real runs before anyone writes code.

- **Measure before tuning.** Score the opt-in evaluations on the configured models before and after the changes to context and history. Compare completion, uncached input tokens, repeated reads after compaction and cost. Keep the section sizes of the working context as they are until the numbers favor others.
- **Shared discovery between workers.** Discovery reports are reused while the files they name are unchanged. Reusing single observations, such as a list of references, needs a measured case where workers repeat the same search.
- **Log investigation across services.** Grouping and comparing work on one stored result or two. Matching events of several services by time needs a time window and a source for each line.
- **Type and call hierarchies.** Callers, callees, implementations and call paths cover both today. Asking the language server for its own hierarchies helps only where the static graph lacks the edges.
- **Lock files.** Dependency inspection names the pnpm, Yarn, Bun, Pipenv, Bundler and Composer lock files it finds without reading them.

Use the existing workflow store, graph, check recorder, spill storage and metrics. Avoid a second task database, an independent verification framework, automatic model summaries on every compaction or an increase in default worker concurrency.
