package modelconfig

import (
	"regexp"
	"strconv"
	"strings"
)

type Tier int

const (
	TierLight Tier = iota
	TierStandard
	TierFrontier
)

var tierNames = [...]string{TierLight: "light", TierStandard: "standard", TierFrontier: "frontier"}

func (t Tier) String() string {
	if t < TierLight || t > TierFrontier {
		return "unknown"
	}
	return tierNames[t]
}

func ParseTier(s string) (Tier, bool) {
	s = strings.TrimSpace(s)
	for i, name := range tierNames {
		if strings.EqualFold(s, name) {
			return Tier(i), true
		}
	}
	return 0, false
}

type Traits struct {
	Family      string
	Open, Known bool
	Tier        Tier
}

func bareID(key string) string {
	id, _, _ := strings.Cut(key[strings.LastIndexByte(key, '/')+1:], ":")
	return strings.ToLower(id)
}

var families = []struct {
	family string
	open   bool
	re     *regexp.Regexp
}{
	{"gpt-oss", true, regexp.MustCompile(`gpt-oss`)},
	{"qwen", false, regexp.MustCompile(`^qwen([\d.]*-max|-(plus|turbo))`)},
	{"longcat", true, regexp.MustCompile(`longcat`)},
	{"step", true, regexp.MustCompile(`step-\d|stepfun`)},
	{"hunyuan", true, regexp.MustCompile(`hunyuan`)},
	{"muse", true, regexp.MustCompile(`^muse.*-open$`)},
	{"muse", false, regexp.MustCompile(`muse-spark|^muse-`)},
	{"qwen", true, regexp.MustCompile(`qwen|qwq`)},
	{"kimi", true, regexp.MustCompile(`kimi|moonshot`)},
	{"glm", true, regexp.MustCompile(`glm|chatglm|zhipu`)},
	{"deepseek", true, regexp.MustCompile(`deepseek`)},
	{"minimax", true, regexp.MustCompile(`minimax|abab`)},
	{"mimo", true, regexp.MustCompile(`mimo`)},
	{"llama", true, regexp.MustCompile(`llama`)},
	{"mistral", true, regexp.MustCompile(`mixtral|mistral-(small|nemo|7b|large-4\b)|ministral|devstral|magistral-small`)},
	{"gemma", true, regexp.MustCompile(`gemma`)},
	{"nemotron", true, regexp.MustCompile(`nemotron`)},
	{"phi", true, regexp.MustCompile(`phi-\d`)},
	{"olmo", true, regexp.MustCompile(`olmo`)},
	{"granite", true, regexp.MustCompile(`granite`)},
	{"hermes", true, regexp.MustCompile(`hermes`)},
	{"yi", true, regexp.MustCompile(`^yi-`)},
	{"internlm", true, regexp.MustCompile(`internlm`)},
	{"seed-oss", true, regexp.MustCompile(`seed-oss`)},
	{"claude", false, regexp.MustCompile(`claude`)},
	{"gpt", false, regexp.MustCompile(`gpt-|chatgpt`)},
	{"o-series", false, regexp.MustCompile(`^o[134](-|$)`)},
	{"gemini", false, regexp.MustCompile(`gemini`)},
	{"grok", false, regexp.MustCompile(`grok`)},
	{"mistral", false, regexp.MustCompile(`mistral-(large|medium)|magistral-medium|codestral`)},
	{"command", false, regexp.MustCompile(`command`)},
	{"sonar", false, regexp.MustCompile(`sonar`)},
	{"nova", false, regexp.MustCompile(`nova-`)},
	{"reka", false, regexp.MustCompile(`reka`)},
}

var parameterSize = regexp.MustCompile(`^\d+(\.\d+)?b$`)

func isLight(id string) bool {
	largest := -1.0
	for _, token := range strings.FieldsFunc(id, func(r rune) bool { return r == '-' || r == '_' || r == ' ' }) {
		switch token {
		case "mini", "nano", "flash", "haiku", "lite", "small", "tiny", "air", "fast":
			return true
		}
		if parameterSize.MatchString(token) {
			if size, err := strconv.ParseFloat(strings.TrimSuffix(token, "b"), 64); err == nil {
				largest = max(largest, size)
			}
		}
	}
	return largest >= 0 && largest <= 32
}

func lookupGlob(values map[string]string, key string) string {
	best := ""
	for p := range values {
		if (len(p) > len(best) || len(p) == len(best) && p < best) && globMatch(p, key) {
			best = p
		}
	}
	return values[best]
}

func (r Router) Traits(key string) Traits {
	id := bareID(key)
	t := Traits{Tier: TierStandard}
	for _, f := range families {
		if f.re.MatchString(id) {
			t.Family, t.Open, t.Known = f.family, f.open, true
			break
		}
	}
	switch lookupGlob(r.ModelClasses, key) {
	case "open":
		t.Open, t.Known = true, true
	case "proprietary":
		t.Open, t.Known = false, true
	}
	if tier, ok := ParseTier(lookupGlob(r.Tiers, key)); ok {
		t.Tier = tier
	} else if isLight(id) {
		t.Tier = TierLight
	} else if t.Known && !t.Open {
		t.Tier = TierFrontier
	}
	return t
}

const IneligibleProprietary = "proprietary model on open-weight-only provider"

const IneligibleUnknown = "unclassified family on open-weight-only provider"

func (r Router) openOnly(key string) bool {
	provider, _, _ := strings.Cut(key, "/")
	for _, restricted := range r.OpenWeightOnly() {
		if strings.EqualFold(provider, strings.TrimSpace(restricted)) {
			return true
		}
	}
	return false
}

func (r Router) Eligible(key string) (bool, string) {
	if r.openOnly(key) {
		t := r.Traits(key)
		if t.Known && !t.Open {
			return false, IneligibleProprietary
		}
		if !t.Known && lookupGlob(r.UnknownFamilies, key) == "deny" {
			return false, IneligibleUnknown
		}
	}
	return true, ""
}

func (r Router) Ineligible(keys []string) (kept []string, byReason map[string][]string) {
	byReason = make(map[string][]string)
	for _, key := range keys {
		if ok, reason := r.Eligible(key); ok {
			kept = append(kept, key)
		} else {
			byReason[reason] = append(byReason[reason], key)
		}
	}
	return kept, byReason
}

func IneligibleNotes(byReason map[string][]string) []string {
	var notes []string
	for _, reason := range []string{IneligibleProprietary, IneligibleUnknown} {
		if keys := byReason[reason]; len(keys) > 0 {
			notes = append(notes, "router: ineligible ("+reason+"): "+strings.Join(keys, ", "))
		}
	}
	return notes
}

func (r Router) UnclassifiedOpenOnly(keys []string) []string {
	var out []string
	for _, key := range keys {
		if r.openOnly(key) && !r.Traits(key).Known && lookupGlob(r.UnknownFamilies, key) != "deny" {
			out = append(out, key)
		}
	}
	return out
}

func (r Router) FilterEligible(keys []string) (kept, excluded []string) {
	for _, key := range keys {
		if ok, _ := r.Eligible(key); ok {
			kept = append(kept, key)
		} else {
			excluded = append(excluded, key)
		}
	}
	return kept, excluded
}
