// Package coding is the coding workflow: Research, Design, Plan and Execute
// over a Git repository.
//
// Type is its entry point for the host. The stages come from the reusable
// packages under internal/workflow/stages; this package adds what makes the
// workflow about code: the Engine that drives a session through the stages,
// its tools and commands, the discovery, implementation, refine and review
// workers, their briefs in workers/, and the routing prompt in prompt.md.
package coding
