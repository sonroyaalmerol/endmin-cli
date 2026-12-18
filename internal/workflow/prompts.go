package workflow

import (
	"fmt"
	"path"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// CommitLines is the most changed lines a run's commit should have, so that
// a person reads it at once.
const CommitLines = 400

// askOptionsMin and askOptionsMax are how many options a question to the
// user offers.
const (
	askOptionsMin = 2
	askOptionsMax = 4
)

// The facts of runs that prompts state, registered from the code that
// decides them.
func init() {
	prompt.Tools(AskUserTool, TodoTool, ReadMoreTool)
	prompt.Value("MaxRecoveries", MaxRecoveries)
	prompt.Value("CommitLines", CommitLines)
	prompt.Value("MaxScoutCalls", MaxScoutCalls)
	prompt.Value("DesignQuestions", designQuestions)
	prompt.Value("AskOptionsMin", askOptionsMin)
	prompt.Value("AskOptionsMax", askOptionsMax)
	prompt.Value("HandoffKiB", spec.DefaultOutputMaxBytes/1024)
	prompt.Value("ReadMorePartKB", ReadMorePartBytes/1000)
	prompt.Func("output", stageOutput)
	prompt.Func("handoff", stageHandoff)
	prompt.Func("outcomes", stageOutcomes)
}

func lookupStage(name string) (StageSpec, spec.Schema, error) {
	for _, stage := range Stages {
		if stage.Name == name {
			schema, ok := spec.LookupSchema(spec.StageID(name))
			if !ok {
				return StageSpec{}, spec.Schema{}, fmt.Errorf("stage %q has no handoff schema", name)
			}
			return stage, schema, nil
		}
	}
	return StageSpec{}, spec.Schema{}, fmt.Errorf("no stage named %q", name)
}

// stageOutput is the ## Output section of a stage contract: the headings
// and outcomes its handoff is checked against.
func stageOutput(name string) (string, error) {
	_, schema, err := lookupStage(name)
	if err != nil {
		return "", err
	}
	return "## Output\n\n- Headings: " + strings.Join(schema.Headings, ", ") + "\n- Outcomes: " + strings.Join(schema.OutcomeEnum(), ", "), nil
}

// stageOutcomes are a stage's outcomes, each in backticks, joined with "or".
func stageOutcomes(name string) (string, error) {
	_, schema, err := lookupStage(name)
	if err != nil {
		return "", err
	}
	quoted := make([]string, len(schema.Outcomes))
	for i, outcome := range schema.OutcomeEnum() {
		quoted[i] = "`" + outcome + "`"
	}
	if len(quoted) < 2 {
		return strings.Join(quoted, ""), nil
	}
	return strings.Join(quoted[:len(quoted)-1], ", ") + " or " + quoted[len(quoted)-1], nil
}

// stageHandoff is where a stage's handoff is kept in its run folder.
func stageHandoff(name string) (string, error) {
	stage, _, err := lookupStage(name)
	if err != nil {
		return "", err
	}
	return "`" + path.Join(stage.Folder, "output", stage.Artifact) + "`", nil
}
