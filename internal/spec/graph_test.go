package spec

const stageEnd = StageID("")

func mainStageGraph() StageGraph {
	return StageGraph{
		Edges: []StageEdge{
			{From: StageResearch, On: OutcomeAdvance, To: StagePlan},
			{From: StageResearch, On: OutcomeFast, To: StageExecute},
			{From: StageResearch, On: OutcomeDone, To: stageEnd},
			{From: StageResearch, On: OutcomeBlocked, To: StageResearch},
			{From: StagePlan, On: OutcomeAdvance, To: StageExecute},
			{From: StagePlan, On: OutcomeBlocked, To: StageResearch},
			{From: StageExecute, On: OutcomeDone, To: stageEnd},
			{From: StageExecute, On: OutcomeBlocked, To: StageResearch},
		},
		Recovery: StageResearch,
	}
}

var mainFolders = map[StageID]string{StageResearch: "01_research", StagePlan: "03_plan", StageExecute: "04_execute"}
