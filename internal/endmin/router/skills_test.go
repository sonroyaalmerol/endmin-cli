package router

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports/portstest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/skills"
)

func skillFixtures() []skills.Skill {
	return []skills.Skill{
		{Name: "golang", Description: "Go style, modules and tests", Path: "/skills/golang/SKILL.md", Dir: "/skills/golang"},
		{Name: "react", Description: "React components and hooks", Path: "/skills/react/SKILL.md", Dir: "/skills/react"},
		{Name: "sql-schema", Description: "SQL tables and migrations", Path: "/skills/sql-schema/SKILL.md", Dir: "/skills/sql-schema"},
	}
}

func skillNames(list []skills.Skill) []string {
	out := make([]string, len(list))
	for i, skill := range list {
		out[i] = skill.Name
	}
	return out
}

func boolAnswer(probability float64) ports.ClassifierAnswer {
	return ports.ClassifierAnswer{Type: "bool", Probability: probability}
}

func TestSelectSkillsClassifiesCandidates(t *testing.T) {
	cfg := classifyRouter()
	all := skillFixtures()
	prompt := "golang react sql schema work"
	cands := skills.Lexical(prompt, all, skillsCandidates)
	if len(cands) < 2 {
		t.Fatalf("fixtures must match the prompt: %v", skillNames(cands))
	}
	models := &decisioner{Fake: portstest.New("", "")}
	models.ClassifyFn = func(_ context.Context, req ports.ClassifyRequest) (ports.ClassifyResult, error) {
		models.calls = append(models.calls, req)
		answers := map[string]ports.ClassifierAnswer{}
		for key := range req.Questions {
			answers[key] = boolAnswer(0.4)
		}
		for i, skill := range cands {
			if skill.Name == "golang" {
				answers[skillsQuestionKey(i)] = boolAnswer(0.9)
			}
		}
		return ports.ClassifyResult{StopReason: "stop", Answers: answers}, nil
	}
	sel := SelectSkills(context.Background(), models, cfg, modelconfig.Skills{Mode: modelconfig.SkillsAuto, Max: 5}, "plan", prompt, all, true)
	if sel.Source != SourceClassifier || sel.Full || len(sel.Skills) != 1 || sel.Skills[0].Name != "golang" {
		t.Fatalf("selection = %+v %v", sel, skillNames(sel.Skills))
	}
	if len(models.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(models.calls))
	}
	req := models.calls[0]
	if req.Model != (ports.ModelRef{Provider: "cloudflare-workers-ai", ID: "@cf/cloudflare/clef-flash"}) {
		t.Fatalf("model = %+v", req.Model)
	}
	if len(req.Questions) != len(cands) {
		t.Fatalf("questions = %d, want %d", len(req.Questions), len(cands))
	}
	question := req.Questions[skillsQuestionKey(0)]
	if question.Type != questionBool || !strings.Contains(question.Instructions, cands[0].Name) || !strings.Contains(question.Instructions, cands[0].Description) {
		t.Fatalf("question = %+v", question)
	}
	if question.Criteria.(map[string]string)["true"] != SkillsQuestionTrue {
		t.Fatalf("criteria = %+v", question.Criteria)
	}
	if req.State["stage"] != "plan" || req.State["prompt"] != prompt {
		t.Fatalf("state = %+v", req.State)
	}

	capped := &decisioner{Fake: portstest.New("", "")}
	capped.ClassifyFn = func(_ context.Context, req ports.ClassifyRequest) (ports.ClassifyResult, error) {
		capped.calls = append(capped.calls, req)
		answers := map[string]ports.ClassifierAnswer{}
		for key := range req.Questions {
			answers[key] = boolAnswer(1)
		}
		return ports.ClassifyResult{StopReason: "stop", Answers: answers}, nil
	}
	sel = SelectSkills(context.Background(), capped, cfg, modelconfig.Skills{Mode: modelconfig.SkillsAuto, Max: 2}, "plan", prompt, all, true)
	if sel.Source != SourceClassifier || len(sel.Skills) != 2 {
		t.Fatalf("capped selection = %+v %v", sel, skillNames(sel.Skills))
	}

	invalid := &decisioner{Fake: portstest.New("", "")}
	invalid.ClassifyFn = func(_ context.Context, req ports.ClassifyRequest) (ports.ClassifyResult, error) {
		invalid.calls = append(invalid.calls, req)
		answers := map[string]ports.ClassifierAnswer{}
		key := skillsQuestionKey(0)
		answers[key] = ports.ClassifierAnswer{Type: "bool", Probability: -1}
		if len(cands) > 1 {
			answers[skillsQuestionKey(1)] = ports.ClassifierAnswer{Type: "choice", Probability: 1}
		}
		return ports.ClassifyResult{StopReason: "stop", Answers: answers}, nil
	}
	sel = SelectSkills(context.Background(), invalid, cfg, modelconfig.Skills{Mode: modelconfig.SkillsAuto, Max: 5}, "plan", prompt, all, true)
	if sel.Source != SourceClassifier || len(sel.Skills) != 0 {
		t.Fatalf("unlikely answers must select nothing: %+v %v", sel, skillNames(sel.Skills))
	}
}

func skillsQuestionKey(index int) string {
	return fmt.Sprintf(skillsQuestionFmt, index)
}

func TestSelectSkillsParsesIndices(t *testing.T) {
	cfg := testRouter()
	all := skillFixtures()
	prompt := "golang react sql schema work"
	cands := skills.Lexical(prompt, all, skillsCandidates)
	models := newScripted(`{"s":[1,0,99,-1,1]}`)
	sel := SelectSkills(context.Background(), models, cfg, modelconfig.Skills{Mode: modelconfig.SkillsAuto, Max: 5}, "plan", prompt, all, true)
	if sel.Source != SourceClassifier || sel.Full {
		t.Fatalf("selection = %+v", sel)
	}
	if len(sel.Skills) != 2 || sel.Skills[0].Name != cands[1].Name || sel.Skills[1].Name != cands[0].Name {
		t.Fatalf("selection = %v, want %v", skillNames(sel.Skills), []string{cands[1].Name, cands[0].Name})
	}
	if len(models.calls) != 1 {
		t.Fatalf("calls = %d", len(models.calls))
	}
	req := models.calls[0]
	if req.MaxTokens != 40 || req.CacheRetention != "short" || req.Model != (ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"}) {
		t.Fatalf("request = %+v", req)
	}
	if !strings.Contains(req.SystemPrompt, cands[0].Name) || !strings.Contains(req.SystemPrompt, cands[1].Description) {
		t.Fatalf("system prompt must list the candidates: %q", req.SystemPrompt)
	}
	if !strings.Contains(req.SystemPrompt, `{"s":[<indices>]}`) {
		t.Fatalf("system prompt must ask for indices: %q", req.SystemPrompt)
	}
	if len(req.Messages) != 1 || req.Messages[0].Timestamp == 0 || !strings.HasPrefix(req.Messages[0].Content, "stage: plan\n\n") {
		t.Fatalf("messages = %+v", req.Messages)
	}

	capped := newScripted(`{"s":[0,1,2]}`)
	sel = SelectSkills(context.Background(), capped, cfg, modelconfig.Skills{Mode: modelconfig.SkillsAuto, Max: 1}, "plan", prompt, all, true)
	if sel.Source != SourceClassifier || len(sel.Skills) != 1 || sel.Skills[0].Name != cands[0].Name {
		t.Fatalf("capped selection = %+v %v", sel, skillNames(sel.Skills))
	}
}

func TestSelectSkillsFallsBack(t *testing.T) {
	cfg := testRouter()
	all := skillFixtures()
	prompt := "golang react sql schema work"
	cands := skills.Lexical(prompt, all, skillsCandidates)
	want := skillNames(cands)

	cases := map[string]func(index int, req ports.CompleteRequest) (ports.CompleteResponse, error){
		"transport error": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return ports.CompleteResponse{}, errors.New("adapter is gone")
		},
		"stop reason error": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return ports.CompleteResponse{StopReason: "error", ErrorMessage: "429"}, nil
		},
		"not json": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return textReply("golang"), nil
		},
		"wrong shape": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return textReply(`{"s":"golang"}`), nil
		},
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			models := newScripted("")
			models.reply = reply
			sel := SelectSkills(context.Background(), models, cfg, modelconfig.Skills{Mode: modelconfig.SkillsAuto, Max: 5}, "plan", prompt, all, true)
			if sel.Source != SourceFallback || sel.Full {
				t.Fatalf("selection = %+v", sel)
			}
			if got := skillNames(sel.Skills); strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("skills = %v, want %v", got, want)
			}
		})
	}

	classify := classifyRouter()
	classifier := newDecisioner(ports.ClassifyResult{})
	classifier.reply = func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
		return ports.ClassifyResult{}, errors.New("adapter is gone")
	}
	sel := SelectSkills(context.Background(), classifier, classify, modelconfig.Skills{Mode: modelconfig.SkillsAuto, Max: 5}, "plan", prompt, all, true)
	if sel.Source != SourceFallback || len(classifier.calls) != 1 {
		t.Fatalf("classify error = %+v after %d calls", sel, len(classifier.calls))
	}

	truncated := newDecisioner(ports.ClassifyResult{StopReason: "length", Answers: map[string]ports.ClassifierAnswer{skillsQuestionKey(0): boolAnswer(1)}})
	sel = SelectSkills(context.Background(), truncated, classify, modelconfig.Skills{Mode: modelconfig.SkillsAuto, Max: 5}, "plan", prompt, all, true)
	if sel.Source != SourceFallback {
		t.Fatalf("non-stop classify = %+v", sel)
	}

	unclassified := &chatOnly{Models: portstest.New("", "")}
	sel = SelectSkills(context.Background(), unclassified, classify, modelconfig.Skills{Mode: modelconfig.SkillsAuto, Max: 5}, "plan", prompt, all, true)
	if sel.Source != SourceFallback {
		t.Fatalf("a decider without classify support must fall back: %+v", sel)
	}

	models := newScripted(`{"s":[0]}`)
	sel = SelectSkills(context.Background(), models, cfg, modelconfig.Skills{Mode: modelconfig.SkillsAuto, Max: 5}, "plan", prompt, all, false)
	if sel.Source != SourceFallback || len(models.calls) != 0 {
		t.Fatalf("an unready decider must fall back without a call: %+v after %d calls", sel, len(models.calls))
	}

	sel = SelectSkills(context.Background(), nil, cfg, modelconfig.Skills{Mode: modelconfig.SkillsAuto, Max: 5}, "plan", prompt, all, true)
	if sel.Source != SourceFallback {
		t.Fatalf("nil models = %+v", sel)
	}
}

func TestSelectSkillsModesAndEmptyCandidates(t *testing.T) {
	cfg := testRouter()
	all := skillFixtures()

	off := SelectSkills(context.Background(), newScripted(`{"s":[0]}`), cfg, modelconfig.Skills{Mode: modelconfig.SkillsOff, Max: 5}, "plan", "golang work", all, true)
	if off.Source != SourceOff || off.Full || len(off.Skills) != 0 {
		t.Fatalf("off = %+v", off)
	}

	empty := SelectSkills(context.Background(), newScripted(`{"s":[0]}`), cfg, modelconfig.Skills{Mode: modelconfig.SkillsAuto, Max: 5}, "plan", "work", nil, true)
	if empty.Source != SourceOff || empty.Full || len(empty.Skills) != 0 {
		t.Fatalf("no installed skills = %+v", empty)
	}

	lexicalModels := newScripted(`{"s":[0]}`)
	lexical := SelectSkills(context.Background(), lexicalModels, cfg, modelconfig.Skills{Mode: modelconfig.SkillsLexical, Max: 2}, "plan", "golang react sql schema work", all, true)
	if lexical.Source != SourceFallback || len(lexicalModels.calls) != 0 || len(lexical.Skills) != 2 {
		t.Fatalf("lexical = %+v after %d calls", lexical, len(lexicalModels.calls))
	}

	full := SelectSkills(context.Background(), newScripted(`{"s":[0]}`), cfg, modelconfig.Skills{Mode: modelconfig.SkillsAuto, Max: 5}, "plan", "zzz qqq", all, true)
	if full.Source != SourceFallback || !full.Full || len(full.Skills) != len(all) {
		t.Fatalf("a prompt without matches gets the full index: %+v", full)
	}

	blank := SelectSkills(context.Background(), newScripted(`{"s":[0]}`), cfg, modelconfig.Skills{Max: 5}, "plan", "golang react sql schema work", all, true)
	if blank.Source != SourceClassifier {
		t.Fatalf("an empty mode defaults to auto: %+v", blank)
	}
}

func TestSelectSkillsHonorsTheDeciderDeadline(t *testing.T) {
	cfg := classifyRouter()
	cfg.Primary = &modelconfig.PrimaryRouter{TimeoutMs: 20}
	all := skillFixtures()
	models := &decisioner{Fake: portstest.New("", "")}
	models.ClassifyFn = func(ctx context.Context, req ports.ClassifyRequest) (ports.ClassifyResult, error) {
		models.calls = append(models.calls, req)
		<-ctx.Done()
		return ports.ClassifyResult{}, ctx.Err()
	}
	start := time.Now()
	sel := SelectSkills(context.Background(), models, cfg, modelconfig.Skills{Mode: modelconfig.SkillsAuto, Max: 5}, "plan", "golang react work", all, true)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("the decider call must honor the timeout: %v", elapsed)
	}
	if sel.Source != SourceFallback || len(sel.Skills) == 0 {
		t.Fatalf("selection = %+v %v", sel, skillNames(sel.Skills))
	}
}
