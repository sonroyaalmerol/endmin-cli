# Coding workspace

Home starts a run when a request needs one, at the entry that fits, and gets the conversation back when it ends; `/coding <task>` starts one directly. Questions and small fixes stay with home.

| Stage | Handoff |
|---|---|
| Research | `01_research/output/research.md` |
| Design | `02_design/output/design.md` |
| Plan | `03_plan/output/plan.md` |
| Execute | `04_execute/output/execution.md` |

The workflow runs autonomously. Each stage loads only its contract, the task, the previous handoff, and any run notes, then ends with `workflow_handoff` and an outcome:

- `advance` opens the next stage in a fresh session with the same orchestrator model and thinking level.
- `done` ends the run: Research for audit-only tasks, or Execute after the orchestrator has reviewed and verified the change.
- `blocked` saves the evidence as `recovery-<n>.md` and restarts Research to find a different safe approach. The first blocked handoff recovers. A later blocked handoff recovers only if the tree changed since the last recovery pass. Otherwise endmin stops until the operator writes.

Each handoff is validated against its stage's `## Output` section before it is saved. The listed `##` headings must be present with real content. The outcome must be allowed for that stage. A stage that ends without an accepted handoff is re-opened with a repair message naming the file, headings and outcomes. It repairs again only after a new tool call since the last repair. Otherwise the stage pauses without a handoff until the operator writes.

Conversation stays natural. Ask questions at any point; a stage answers and continues, and a message sent while it works reaches it before it hands off, so it can take it in or go back to the stage it changes; and when the run ends the conversation goes back to home, which knows its report. Say what you want next ("fix it", "just implement that", "go back and redesign", "pause after this", "stop the workflow"): during a run the orchestrator redirects it with `workflow_control`; after it, home starts a follow-up run at the stage that fits, from the earlier run. Durable lessons from earlier runs live in persistent memory under `ENDMIN_DIR`, never in the repository.

Nothing needs a command to resume. When a run stops, the operator's next message continues it:

- A model error, such as a usage limit, stops the stage as it is: no repair, no blocked handoff, no recovery pass. The next message continues the same stage.
- After an interrupted turn, the next turn applies the saved outcome.
- After a pause ("pause after this") or an escalation, the next message is saved to `overrides.md`, which takes precedence in every later stage, and the run goes on: the next stage, or another recovery pass.
- `/workflow-next` applies the saved outcome immediately.

Project edits happen only in Execute, and only through the implementation worker (the Implementer models of `/models`, chosen by quota); the orchestrator briefs it and reviews and verifies every pass itself. Execute work that changes no file, such as a push, needs no worker. Stable stage contracts are references; `runs/<id>/` contains private working artifacts. Prefer paths and decisions over pasted logs. If a model becomes unavailable, endmin offers eligible replacements or Wait. A replacement survives stage changes and is cleared when the original's quota is verified. Failed requests are never rerun automatically. Workflow sessions block automatic compaction; explicit emergency `/compact` stays within the configured dedicated compaction models and never uses the orchestrator's models.
