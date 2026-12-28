# Remaining harness roadmap

The earlier phases are in the tree: shared budgets, recoverable compaction, working context, structured and focused checks, mutation evidence, narrow worker briefs, transactional edits, deferred search, semantic code services, sourced memory, temporary warnings, scope escalation, run reports and scripted evaluations. [Development](development.md) describes how they work. What is left needs measurements from real runs before anyone writes code.

- **Measure before tuning.** The opt-in evaluations now log uncached input, repeated reads and time for each sample, and the dashboard shows what the prompt is made of. Score the configured models before and after the changes to context and history. Keep the section sizes of the working context as they are until the numbers favor others.
- **Shared discovery between workers.** Scouts and reviewers reuse the answer of a read-only tool while the tree is unchanged. The metrics count the file lines that several workers read. Give implementers the same answers only if those counts show that they repeat much of what a scout read.
- **Refactoring across packages.** A declaration can move between files of one Go package, with its imports. Moving it to another package also has to change every caller and check for import cycles.
- **Type and call hierarchies.** Callers, callees, implementations and call paths cover both today. Asking the language server for its own hierarchies helps only where the static graph lacks the edges.
- **Lock files.** Dependency inspection names the pnpm, Yarn, Bun, Pipenv, Bundler and Composer lock files it finds without reading them.

Use the existing workflow store, graph, check recorder, spill storage and metrics. Avoid a second task database, an independent verification framework, automatic model summaries on every compaction or an increase in default worker concurrency.
