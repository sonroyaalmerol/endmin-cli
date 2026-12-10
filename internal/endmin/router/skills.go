package router

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/skills"
)

const (
	skillsMaxTokens   = 40
	skillsCandidates  = 12
	skillsMinProbable = 0.5
	skillsQuestionFmt = "s%d"
)

type SkillSelection struct {
	Skills []skills.Skill
	Full   bool
	Source string
}

func SelectSkills(ctx context.Context, models ports.Models, cfg modelconfig.Router, sc modelconfig.Skills, stage, prompt string, all []skills.Skill, ready bool) SkillSelection {
	mode := sc.Mode
	if mode == "" {
		mode = modelconfig.SkillsAuto
	}
	if mode == modelconfig.SkillsOff || len(all) == 0 {
		return SkillSelection{Source: SourceOff}
	}
	cands := skills.Lexical(prompt, all, skillsCandidates)
	if mode == modelconfig.SkillsAuto && ready && models != nil && len(cands) > 0 {
		if provider, id, ok := strings.Cut(cfg.Decider, "/"); ok {
			callCtx, cancel := context.WithTimeout(ctx, verdictTimeout(cfg))
			defer cancel()
			var selected []skills.Skill
			var classified bool
			if cfg.ClassifyMode() {
				selected, classified = classifySkills(callCtx, models, cfg, provider, id, stage, prompt, cands, sc.Max)
			} else {
				selected, classified = completeSkills(callCtx, models, cfg, provider, id, stage, prompt, cands, sc.Max)
			}
			if classified {
				return SkillSelection{Skills: selected, Source: SourceClassifier}
			}
		}
	}
	if len(cands) > 0 {
		return SkillSelection{Skills: limitSkills(cands, sc.Max), Source: SourceFallback}
	}
	return SkillSelection{Skills: all, Full: true, Source: SourceFallback}
}

func classifySkills(ctx context.Context, models ports.Models, cfg modelconfig.Router, provider, id, stage, prompt string, cands []skills.Skill, max int) ([]skills.Skill, bool) {
	classifier, ok := models.(ports.ModelClassifier)
	if !ok {
		return nil, false
	}
	questions := make(map[string]ports.ClassifierQuestion, len(cands))
	for i, skill := range cands {
		questions[fmt.Sprintf(skillsQuestionFmt, i)] = ports.ClassifierQuestion{
			Type:         questionBool,
			Instructions: fmt.Sprintf(SkillsQuestionInstructionsFmt, skill.Name, skill.Description),
			Criteria:     map[string]string{"true": SkillsQuestionTrue, "false": SkillsQuestionFalse},
		}
	}
	res, err := classifier.Classify(ctx, ports.ClassifyRequest{
		Model:     ports.ModelRef{Provider: provider, ID: id},
		State:     map[string]any{"stage": stage, "prompt": TruncatePrompt(prompt, cfg.MaxClassifyChars)},
		Questions: questions,
	})
	if err != nil || res.StopReason != "stop" {
		return nil, false
	}
	type ranked struct {
		skill       skills.Skill
		probability float64
	}
	var hits []ranked
	for i, skill := range cands {
		answer, ok := res.Answers[fmt.Sprintf(skillsQuestionFmt, i)]
		if !ok || answer.Type != questionBool || math.IsNaN(answer.Probability) || answer.Probability < skillsMinProbable {
			continue
		}
		hits = append(hits, ranked{skill: skill, probability: answer.Probability})
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].probability > hits[j].probability })
	out := make([]skills.Skill, 0, len(hits))
	for _, hit := range hits {
		out = append(out, hit.skill)
	}
	return limitSkills(out, max), true
}

func completeSkills(ctx context.Context, models ports.Models, cfg modelconfig.Router, provider, id, stage, prompt string, cands []skills.Skill, max int) ([]skills.Skill, bool) {
	ref := ports.ModelRef{Provider: provider, ID: id}
	res, err := models.Complete(ctx, ports.CompleteRequest{
		Model:        ref,
		SystemPrompt: SkillsSystemPrompt(cands),
		Messages: []ports.Message{{
			Role:      "user",
			Content:   "stage: " + stage + "\n\n" + TruncatePrompt(prompt, cfg.MaxClassifyChars),
			Timestamp: time.Now().UnixMilli(),
		}},
		MaxTokens:      ports.CapMaxTokens(models, ref, skillsMaxTokens),
		CacheRetention: deciderRetention,
	})
	if err != nil || res.StopReason == "error" {
		return nil, false
	}
	body, ok := responseJSON(res)
	if !ok {
		return nil, false
	}
	var parsed struct {
		S []int `json:"s"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		return nil, false
	}
	seen := make(map[int]bool, len(parsed.S))
	out := make([]skills.Skill, 0, len(parsed.S))
	for _, index := range parsed.S {
		if index < 0 || index >= len(cands) || seen[index] {
			continue
		}
		seen[index] = true
		out = append(out, cands[index])
	}
	return limitSkills(out, max), true
}

func limitSkills(list []skills.Skill, max int) []skills.Skill {
	if max <= 0 || max > len(list) {
		return list
	}
	return list[:max]
}
