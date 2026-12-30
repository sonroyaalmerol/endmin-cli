// Package flow says what a staged workflow is made of: its stages, what each
// hands on, and where every outcome leads. A workflow writes it down once, as
// a Definition; the run store, the engine and the prompts all read it there.
package flow

import (
	"errors"
	"fmt"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

// Where a route can lead besides a stage.
const (
	// End finishes the run.
	End = "end"
	// Recover starts a recovery pass, or gives the run to the user when the
	// last one brought nothing new.
	Recover = "recover"
)

// Stage is one stage of a workflow.
type Stage struct {
	Name  string
	Label string
	// Artifact is the handoff file the stage writes in its output folder.
	Artifact string
	// Contract is what the model reads when the stage starts.
	Contract *prompt.Source
	// Starts says when a run starts at this stage.
	Starts string
	// Routes is where each outcome of the stage leads: a stage, End or
	// Recover.
	Routes map[spec.Outcome]string
	// Questions is how many questions the stage may ask the user in one pass;
	// zero is no limit.
	Questions int
	// Tools are the tools the stage offers, when its workflow leaves that to
	// the definition.
	Tools []string
	// Builds says the stage does the work the ones before it led up to: it
	// keeps the session's own tools, and is reminded of the plan it follows.
	Builds bool
	// Now names the stage that does the work of a former one. Runs save their
	// stage by its number, so a former stage keeps its place and no run
	// enters it.
	Now string

	// Schema is the form of the handoff. Research, plan and execute have one
	// of their own.
	Schema spec.Schema
	// Folder follows from the place and the name of the stage.
	Folder string
}

// Outcomes are those a stage can hand off with.
var Outcomes = []spec.Outcome{spec.OutcomeAdvance, spec.OutcomeFast, spec.OutcomeDone, spec.OutcomeBlocked}

// Definition is a staged workflow; New checks and completes one. A stage's
// number is its place.
type Definition struct {
	Name string
	// Recovery is the stage a recovery pass starts at.
	Recovery string
	Stages   []Stage
	// Outcomes say what each outcome means, where the workflow has its own
	// words for it.
	Outcomes map[spec.Outcome]string
}

// New checks and completes a definition.
func New(def Definition) (*Definition, error) {
	d := &def
	d.Stages = slices.Clone(d.Stages)
	for i := range d.Stages {
		stage := &d.Stages[i]
		if n := d.place(stage.Name); n != i {
			return nil, fmt.Errorf("two stages are named %q", stage.Name)
		}
		stage.Folder = fmt.Sprintf("%02d_%s", i+1, stage.Name)
	}
	if !d.Valid(d.place(d.Recovery)) {
		return nil, fmt.Errorf("the recovery stage %q is not a stage", d.Recovery)
	}
	for i := range d.Stages {
		if err := d.complete(&d.Stages[i]); err != nil {
			return nil, fmt.Errorf("stage %q: %w", d.Stages[i].Name, err)
		}
	}
	for i, stage := range d.Stages {
		if i > 0 && stage.Now == "" && d.Prior(i) < 0 {
			return nil, fmt.Errorf("stage %q: no stage advances to it, so it has no handoff to start from", stage.Name)
		}
	}
	return d, nil
}

func (d *Definition) complete(stage *Stage) error {
	if stage.Now != "" {
		if !d.Valid(d.place(stage.Now)) {
			return fmt.Errorf("its work is said to be done by %q, which is not a stage", stage.Now)
		}
		return nil
	}
	if stage.Contract == nil {
		return errors.New("no contract")
	}
	if stage.Schema.Name == "" {
		own, ok := spec.LookupSchema(spec.StageID(stage.Name))
		if !ok {
			return errors.New("no headings for its handoff")
		}
		stage.Schema = own
	}
	schema := stage.Schema
	if len(schema.Outcomes) == 0 {
		return errors.New("no routes")
	}
	for _, outcome := range schema.Outcomes {
		if _, ok := stage.Routes[outcome]; !ok {
			return fmt.Errorf("outcome %q leads nowhere", outcome)
		}
	}
	for outcome, to := range stage.Routes {
		if !slices.Contains(Outcomes, outcome) {
			return fmt.Errorf("%q is not an outcome", outcome)
		}
		if !slices.Contains(schema.Outcomes, outcome) {
			return fmt.Errorf("outcome %q is not in its handoff schema", outcome)
		}
		if to != End && to != Recover && !d.Valid(d.place(to)) {
			return fmt.Errorf("outcome %q leads to %q, which is not a stage", outcome, to)
		}
	}
	return nil
}

func (d *Definition) place(name string) int {
	return slices.IndexFunc(d.Stages, func(stage Stage) bool { return stage.Name == name })
}

// Names are the names of the stages a run goes through.
func (d *Definition) Names() []string {
	var names []string
	for _, stage := range d.Stages {
		if stage.Now == "" {
			names = append(names, stage.Name)
		}
	}
	return names
}

// StageName is the name of a stage; empty when a run cannot be in it.
func (d *Definition) StageName(stage int) string {
	if !d.Valid(stage) {
		return ""
	}
	return d.Stages[stage].Name
}

// Label is how a stage is shown to people.
func (d *Definition) Label(stage int) string {
	if !d.Valid(stage) {
		return "this stage"
	}
	return d.Stages[stage].Label
}

// Valid says whether a run can be in the stage.
func (d *Definition) Valid(stage int) bool {
	return stage >= 0 && stage < len(d.Stages) && d.Stages[stage].Now == ""
}

// Index is the stage of that name, or the one that does its work now.
func (d *Definition) Index(name string) (int, bool) {
	stage := d.place(name)
	return d.Current(stage), stage >= 0
}

// Current is the stage that does the work of a saved one now.
func (d *Definition) Current(stage int) int {
	if stage < 0 || stage >= len(d.Stages) || d.Stages[stage].Now == "" {
		return stage
	}
	return d.place(d.Stages[stage].Now)
}

// RecoveryStage is the stage a recovery pass starts at.
func (d *Definition) RecoveryStage() int { return d.place(d.Recovery) }

// Prior is the stage whose handoff the given one starts from, which is the
// one that advances to it; -1 for a first stage.
func (d *Definition) Prior(stage int) int {
	if !d.Valid(stage) {
		return -1
	}
	return slices.IndexFunc(d.Stages, func(from Stage) bool {
		return from.Routes[spec.OutcomeAdvance] == d.Stages[stage].Name
	})
}

// Has says whether a stage has the outcome.
func (d *Definition) Has(stage int, outcome spec.Outcome) bool {
	return d.Valid(stage) && d.Stages[stage].Routes[outcome] != ""
}

// Next is the stage an outcome opens; false when it opens none.
func (d *Definition) Next(stage int, outcome spec.Outcome) (int, bool) {
	if !d.Has(stage, outcome) {
		return -1, false
	}
	next := d.place(d.Stages[stage].Routes[outcome])
	return next, next >= 0
}

// Graph is the routes as a run follows them.
func (d *Definition) Graph() spec.StageGraph {
	graph := spec.StageGraph{Recovery: spec.StageID(d.Recovery)}
	for _, stage := range d.Stages {
		for _, outcome := range stage.Schema.Outcomes {
			to := spec.StageID(stage.Routes[outcome])
			switch to {
			case End:
				to = ""
			case Recover:
				to = graph.Recovery
			}
			graph.Edges = append(graph.Edges, spec.StageEdge{From: spec.StageID(stage.Name), On: outcome, To: to})
		}
	}
	return graph
}

// Run is a run of the workflow in dir.
func (d *Definition) Run(dir string, files spec.StageFiles) spec.StageRun {
	run := spec.StageRun{Dir: dir, Graph: d.Graph(), Files: files, Schemas: spec.Schemas{}, Folders: map[spec.StageID]string{}}
	for _, stage := range d.Stages {
		if stage.Now == "" {
			run.Schemas[spec.StageID(stage.Name)] = stage.Schema
			run.Folders[spec.StageID(stage.Name)] = stage.Folder
		}
	}
	return run
}
