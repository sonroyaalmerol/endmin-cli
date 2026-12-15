// Package workflow is the runtime of staged runs: the run store and its virtual files,
// the stage table, project checks and the code graph. Around it:
//
//   - adapter is the contract between the host and a workflow type
//   - types has the workflow types, coding and ops
//   - stages has the stages a type can put together
//   - tools has the tools any type can offer
package workflow
