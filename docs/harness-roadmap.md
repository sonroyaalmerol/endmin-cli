# Remaining harness roadmap

Read the [handoff](harness-handoff.md) first for the baseline, stash object IDs and Phase 2 review findings. The sections below summarize the remaining scope of the local design review. Each section names observable checks for completion.

## Phase 3 — verification and worker efficiency

No Phase 3 implementation was completed. Build on the fresh-check gate in `internal/workflow/types/coding/implement/implement.go`.

1. **Share structured check results.** Move reusable parsing and diagnostics from `internal/workflow/checks` into `internal/projectcheck` where the worker can use them. Carry status, completeness, counts, failing test names and locations through `toolloop.LoopEvent`. Bind evidence to the checked workspace and edit generation. Render a bounded report for the model. A misleading line ending in `: pass`, an empty selection, a truncated test run or a stale result must never clear the gate.
2. **Select focused checks.** Support `impacted`, `previously_failed` and `changed_packages` in `project_check`. Let the workflow supply graph impact and prior evidence through an injected boundary. Fall back to broader verification on incomplete analysis. Preserve the final full check.
3. **Record mutation evidence.** Connect `internal/llm/toolloop/breakcheck.go` to the coding evidence recorder. Capture the selected behavior and test, baseline, expected failure, restoration and final rerun. Verify that failed restoration is visible to the reviewer.
4. **Narrow worker briefs.** Use the assigned plan step, shared constraints, relevant files, symbols, tests and evidence. Keep the full plan accessible and fall back to broader context when splitting is ambiguous. In `planrun.go` and `sessions.go`, test that unrelated plan sections stay out and shared constraints survive.
5. **Reuse discovery and improve review.** Reuse objective results only while the workspace revision and dependencies match. Give reviewers changes since the last pass, affected callers, unplanned files and current verification evidence. Keep implementer interpretations separate and final review comprehensive. Measure repeat reads or searches on the same scripted task before and after, then change a dependency and verify invalidation.

## Phase 4 — additional tools

### Multi-file editing — reviewed draft, unsafe until fixed

The stash extends `edit_file` with an `edits` array. See `internal/edit/transaction/`, `internal/edit/unified.go`, `internal/llm/toolloop/fstools.go`, `core/tools.go`, `core/internal/{policy,undo}` and `internal/git/snapshots`. Follow the related path changes through home, coding, frontend, memory and tool display. The following defects are in the draft.

- **Missing replacement text deletes content.** In a temporary repository, read a file containing `return errNil`. Call the edit tool with only `path` and `old`, then repeat inside `edits`. Both forms deleted the match during an independent probe. Reject missing or null `new` before any write. Keep an explicitly empty string as the positive control for intentional deletion. Reject mixed single and batch forms.
- A second edit can clash with a staged first edit. Report the index and state that nothing was written. Never present staged text as the current disk contents or record it as seen. Test the next edit against a real concurrent user change.
- `Engine.nativeVirtual` in `internal/workflow/types/coding/sessions.go` checks only the top-level path. Check every batch path. Correct the draft expectation in `stagetools_test.go` so a virtual run file receives the same refusal as a single edit.
- Test undo with a nested repository, an added directory and an outside path mixed with inside paths. Validate access and ledger reconciliation for all files before writing. Recheck immediately before each write. Induce a later write failure and a concurrent edit during rollback. Restore only unchanged writes and report each file's actual outcome.
- Preserve legacy single edits, CRLF and file modes. Check the broader nested argument repair in `internal/edit/text.go` against unrelated tools. Add the package description required by lint. Rename-based replacement has a race between checking and writing and can break hard links. Document those limits.

Run `go test -count=1 ./internal/edit/... ./internal/llm/toolloop ./internal/git/snapshots ./core/internal/policy ./core/internal/undo ./internal/workflow/types/home ./internal/workflow/types/coding`. Repeat transaction, snapshot and undo tests under `-race`.

### Deferred search and artifact inspection — interrupted draft

The worker stopped before completing tests. Split these changes into two commits.

- **Deferred search.** Inspect `internal/llm/mcp/{deferred,search}.go` and `core/internal/toolbridge/deferred.go`. Rank names, descriptions, guidance, categories and parameter names deterministically. Bound long lists. Search must not authorize invocation. Test ties, no matches, name loading, load-before-run and both host and worker behavior. The bridge signature test still expects `load_tool(name)` while the draft advertises `load_tool(name?, query?)`. Verify mutually exclusive inputs before updating expectations.
- **Artifacts.** Inspect `internal/storage/artifact/{headings,store}.go` and `internal/workflow/tools/memory/{artifact,handoff,tools}.go`. The draft changes `ReadHeading(ctx, uri, rev, heading)` to take an occurrence and return a section. Existing storage tests no longer compile. Preserve the original method via a distinct section API or migrate every caller and test. Cover revision-specific outlines, duplicate headings, missing revisions, bounded sections, revision diffs and access restrictions. Verify the coding description golden against the intended schema.

Run `go test -count=1 ./internal/llm/mcp ./core/internal/toolbridge ./internal/storage/artifact ./internal/workflow/tools/memory ./internal/workflow/types/coding`.

### Semantic code services — not started

Start with Go and the installed `gopls`. Extend the code graph tool family with references, implementations, diagnostics and rename preparation. Preserve graph fallback when the server is unavailable. Use existing workspace permissions, command approvals, cancellation and lifecycle controls. Normalize diagnostics into the shared check format.

After transactional edits pass, preview semantic renames and route all writes through the same access checks, ledger, backups and rollback. Test cross-package references, shadowed symbols, a stale preview, denied paths, cancellation and read-only stages. Use deterministic fixtures in CI and smoke-test a temporary module with real `gopls` when available.

## Phase 5 — adaptive behavior and evaluation

No Phase 5 implementation was completed.

- **Memory.** Extend `internal/storage/memory` and the memory tool with optional source paths, verification details and applicability. Retrieve by task, stage, symbols and paths. A changed source should flag a factual memory for revalidation while preserving user preferences. Test restart and repository isolation.
- **Hindsight.** Detect repeated empty searches, unchanged reads, stale edits, empty test filters, unavailable commands and wrong runners. Use bounded temporary warnings keyed by relevant inputs and revisions. Verify that changed inputs clear warnings and a transient outage leaves no permanent lesson.
- **Escalation and recovery.** Extend the fast breaker with observed change scope, affected packages and callers, failed checks, repeated worker failures and reviewer findings. Test both sides of each threshold and retain home's file limit. Summarize actual changes, failed attempts and evidence on recovery using the Phase 2 records.
- **Run reports.** Extend `internal/llm/metrics` and replay. Track duplicate reads and searches, context composition and recovery, time to first edit, discovery overhead, verification freshness, rework, steering, recovery outcomes and cost per successful task. Use bounded categories and identifiers. Keep raw prompts, paths, source and command output out of new telemetry. Test old records and missing data.
- **Evaluations.** Use scripted models and temporary repositories in CI. Cover cross-package fixes, forced compaction, smaller fallback, restart, changed requirements, embedded assets, subtle regressions, empty selections, unavailable tools, read-only operations, stale edits and rejected passes. Provide a separate opt-in runner for configured models with isolated fixtures, sample counts, cost and turn limits, and objective scoring. Document the invocation and report which evaluations actually ran.

Use the existing workflow store, graph, check recorder, spill storage and metrics. Avoid a second task database, an independent verification framework, automatic model summaries on every compaction or an increase in default worker concurrency.
