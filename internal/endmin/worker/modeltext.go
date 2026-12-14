package worker

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func preferred(keys ...string) string {
	if len(keys) == 0 {
		return ""
	}
	return " (preferred: " + modelconfig.JoinOr(keys) + ")"
}

func scoutLead(scouts []string) string {
	if len(scouts) == 0 {
		return "the first configured worker model with quota"
	}
	return scouts[0] + " first, then the other preferred scouts"
}

func reviewLead(antigravity, reviewers []string) string {
	if len(antigravity) == 0 && len(reviewers) == 0 {
		return "the first model the agy CLI lists"
	}
	return "the first listed review preference " + reviewPrefs(antigravity, reviewers)
}

func reviewPrefs(antigravity, reviewers []string) string {
	var parts []string
	if len(antigravity) > 0 {
		parts = append(parts, "Antigravity "+modelconfig.JoinOr(antigravity))
	}
	if len(reviewers) > 0 {
		parts = append(parts, "reviewer "+modelconfig.JoinOr(reviewers))
	}
	return "(" + strings.Join(parts, "; ") + ")"
}

func scoutChoices(scouts []string) string {
	if len(scouts) == 0 {
		return "any configured worker model (provider/id)"
	}
	return modelconfig.JoinOr(scouts)
}

func reviewChoices(antigravity, reviewers []string) string {
	var parts []string
	if len(antigravity) > 0 {
		parts = append(parts, "Antigravity "+modelconfig.JoinOr(antigravity))
	} else {
		parts = append(parts, "an Antigravity model id (agy models)")
	}
	if len(reviewers) > 0 {
		parts = append(parts, "the reviewer "+modelconfig.JoinOr(reviewers))
	} else {
		parts = append(parts, "any configured worker model (provider/id)")
	}
	return strings.Join(parts, " or ")
}

// isAPIModel reports whether key addresses a model served by an "api" kind
// provider. Model keys are canonical ("<provider>/<id>"), so the provider is
// resolved from the configuration rather than guessed from the key shape.
func isAPIModel(cfg modelconfig.Config, key string) bool {
	norm := modelconfig.NormalizeModelKey(key)
	provider, _, ok := strings.Cut(norm, "/")
	if !ok {
		return false
	}
	p, ok := modelconfig.LookupProvider(cfg.Providers, provider)
	if !ok {
		// Unconfigured providers fall back to the default "api" kind so that
		// legacy configurations keep treating their model keys as API models.
		return true
	}
	return p.TransportKind() == modelconfig.ProviderKindAPI
}

func reviewerChains(cfg modelconfig.Config) (agyIDs, reviewerKeys []string) {
	agyIDs = cfg.AntigravityIDs(role.Reviewer)
	for _, key := range cfg.Chain(role.Reviewer) {
		if !isAPIModel(cfg, key) || modelconfig.IsPattern(key) {
			continue
		}
		reviewerKeys = append(reviewerKeys, key)
	}
	return agyIDs, reviewerKeys
}

func DiscoverWorkerDescription(cfg modelconfig.Config) string {
	agyIDs, reviewers := reviewerChains(cfg)
	return fmt.Sprintf(ToolDiscoverWorkerDescriptionFmt, scoutLead(cfg.Chain(role.Scout)), reviewLead(agyIDs, reviewers))
}

func DiscoverModelParamDesc(cfg modelconfig.Config) string {
	agyIDs, reviewers := reviewerChains(cfg)
	return fmt.Sprintf(ParamDiscoverModelDescFmt, preferred(cfg.Chain(role.Scout)...), reviewLead(agyIDs, reviewers))
}

func DiscoverModelChoiceText(cfg modelconfig.Config) string {
	agyIDs, reviewers := reviewerChains(cfg)
	return fmt.Sprintf(ErrDiscoverModelChoiceFmt, scoutChoices(cfg.Chain(role.Scout)), reviewChoices(agyIDs, reviewers))
}

func ReviewerWorkerName(key string) string {
	_, id, _ := strings.Cut(key, "/")
	return fmt.Sprintf(ReviewerWorkerFmt, id)
}

func isReviewer(cfg modelconfig.Config, key string) bool {
	return slices.Contains(cfg.Chain(role.Reviewer), key)
}

func researchModel(cfg modelconfig.Config, key string) bool {
	return key != "" && isAPIModel(cfg, key) && !isReviewer(cfg, key)
}
