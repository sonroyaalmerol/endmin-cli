# Plan

**Inputs:** the task, `design.md`, which carries what Research found, any run notes in the kickoff, and the project, read-only.

Turn the design into ordered, atomic steps a person can review one at a time. Each step covers one concern, keeps its diff to a few closely related files, leaves the code building with its tests passing, and names its own focused check. In a planned migration a step may leave something broken that a later step mends: name what breaks and the step that mends it, and keep that span short. Prefer nested directories grouped by subject. Put related code and its tests together. When several filenames repeat a subject, plan the move into its directory and include the imports and fixtures that must follow. Order the steps by dependency and record non-goals. Execute sends one step per implementation pass, so each step must stand on its own: start each step under Steps with a numbered item or a `###` heading, which is how the harness tells the steps apart.

Build on what the design found: read only what it does not say, such as exact call sites and test locations, and run {{tool "code_impact"}} only for symbols it did not cover. Name the checks and the affected tests under Verification. For performance tasks, carry forward the exact workload, build targets and measurement commands. Schedule any missing benchmark before the optimization it measures. For each fact Execute must confirm, give a fallback so it can adapt instead of stopping. No project edits.

Save `plan.md` (about {{.HandoffKiB}} KiB; a longer one is accepted, with a warning): the ordered steps with paths, lines, acceptance criteria and checks, and whatever of the design Execute needs, since it gets only this handoff. Reference paths, symbols and short specifications instead of pasting code, and never merge distinct steps to save space. Outcome: {{val "workflow_handoff" "outcome" "advance"}}; {{val "workflow_handoff" "outcome" "blocked"}} only when the design cannot be planned, with the reason.

{{output "plan"}}
