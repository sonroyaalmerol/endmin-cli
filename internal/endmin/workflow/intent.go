package workflow

import (
	"regexp"
	"strings"
)

const actionPrefix = `(?i)^(?:(?:please|now|first|also|then|next|after(?:wards)?|actually|btw|alright|finally|just|simply)\s*[,;:]?\s*|(?:can|could|would|will) you\s+|(?:(?:i|we) (?:want|need)(?: you| us)? to|let(?:'|’)s)\s+|(?:yes|ok|okay|sure|go ahead(?: and)?)\s*[,;:.!]?\s*|make sure(?: (?:to|we|that you))?\s+)*`

const (
	largerTaskVerbPattern = `\b(?:implement|refactor|redesign|rewrite|migrate|port (?:the|this|that|our|it|all|everything)|debug|investigate|optimize|resolve|overhaul|research|deduplicate|consolidate|nuke|load[- ]balance|cut-?over)\b`
	scopeWordPattern      = `\b(?:across|entire|whole|everything|significantly|completely|thoroughly)\b|\b(?:all|every) (?:the |our |of the )?(?:services|packages|modules|files|callers|call sites|endpoints|handlers|components|clients|dependencies|tests)\b`
	largerTaskConjPattern = `\b(?:and|then)\s+(?:add|change|clean up|fix|implement|make|migrate|remove|test|update|verify|wire)\b`
	modelTokenPattern     = `(?:\b(?:kimi|glm|z\.ai|claude|gpt|gemini|clef|deepseek|qwen|gemma|astra|antigravity|ollama(?:-cloud)?|opencode(?:-go)?|codex|sonnet|opus|haiku|grok|llama|mistral)[\w.-]*\b|\b[a-z]+-?[a-z]?\d+(?:\.\d+)*(?:-[\w.]+)*\b|[\w.-]+/[\w.-]+)`
	gitVerbPattern        = `(?:push|commit|amend|tag|release|cut a release|merge|rebase|cherry-?pick|(?:open|create|make) (?:a )?(?:pr|pull request)|deploy|ship it|publish)`
	stageNamePattern      = `(?:research|design|plan|execute|(?:this|that|the previous|the next|previous|next) stage)`
	stageMovePattern      = `(?:(?:skip(?: ahead)?|jump|go back) to (?:the )?` + stageNamePattern + `|(?:redo|rerun) the ` + stageNamePattern + `)`
	controlVerbPattern    = `(?:pause(?: the workflow)?(?: after this stage)?|stop (?:the workflow|the run|this run|run)|resume|continue the workflow|abort the run|` + stageMovePattern + `)\b`
)

var (
	directActionRe   = regexp.MustCompile(actionPrefix + `(?:\w+ly\s+)?(?:(?:i|we) (?:want|need) an? (?:\w+ )?(?:refactor|rewrite|redesign|overhaul|migration)\b|do (?:some )?research\b|(?:i|we) (?:want|need) (?:the|our) [\w./-]+(?: [\w./-]+){0,3} to (?:also )?\w+|do an? (?:\w+ )?cut-?over (?:for|of|to)\b|load[- ]balance\b|nuke\b|clean up\b|consolidate|deduplicate|improve|overhaul|remove|research|add|build|change|debug|design|evaluate|fix|implement|investigate|migrate|optimize|port|redesign|refactor|replace|resolve|rewrite|solve|support|trace|update|wire)\b`)
	largerTaskVerbRe = regexp.MustCompile(`(?i)` + largerTaskVerbPattern)
	scopeWordRe      = regexp.MustCompile(`(?i)` + scopeWordPattern)
	largerTaskConjRe = regexp.MustCompile(`(?i)` + largerTaskConjPattern)
	largerTaskRe     = regexp.MustCompile(`(?i)` + largerTaskVerbPattern + `|` + scopeWordPattern + `|` + largerTaskConjPattern)
	obsoleteSignalRe = regexp.MustCompile(`(?i)\b(?:as|since|because) (?:it|they)(?:'s| is| are| seems? to be| seem to be)? (?:useless|obsolete|redundant|unused|dead|deprecated)\b`)
	smallTaskRe      = regexp.MustCompile(`(?i)\b(?:typo|(?:one|single|1)[- ]line|quick fix|formatting[- ]only|indentation[- ]only)\b`)
	auditActionRe    = regexp.MustCompile(actionPrefix + `(?:audit|review|inspect|scan|find|look for|check(?: and see)?|do (?:an? )?(?:audit|review))\b`)
	auditTargetRe    = regexp.MustCompile(`(?i)\b(?:repo(?:sitory)?|codebase|project|working tree|packages?|modules?|implementation|source code|diff)\b`)
	auditGoalRe      = regexp.MustCompile(`(?i)\b(?:bugs?|issues?|regressions?|defects?|correctness|broken behavior)\b`)
	broadAuditRe     = regexp.MustCompile(`(?i)\b(?:audit|review|inspect|scan)\b.*\b(?:repo(?:sitory)?|codebase|project|working tree|packages?|modules?|implementation|source code|diff)\b`)
	vagueRe          = regexp.MustCompile(`(?i)^(?:it|this|that|them|those|what we discussed|(?:the|our)\s+(?:(?:agreed|chosen|previous|proposed)\s+)?(?:plan|design|proposal|changes?|fix|option))(?:\s+(?:above|now|please|from earlier|as (?:planned|discussed)))?[.!?]*$`)
	followUpScopeRe  = regexp.MustCompile(`(?i)\b(?:all|every(?:thing)?|remaining|rest|risks?|issues?|findings?|problems?|bugs?|gaps?|todos?|items?|errors?|failures?|warnings?)\b`)
	followUpNounRe   = regexp.MustCompile(`(?i)\b(?:risks|issues|findings|problems|bugs|gaps|todos|items|errors|failures|warnings)\b`)
	errorPhraseRe    = regexp.MustCompile(`(?i)\berror (?:messages?|handling|codes?|text|strings?|wrapping)\b`)
	debugPhraseRe    = regexp.MustCompile(`(?i)\bdebug (?:prints?|print statements?|statements?|logs?|logging|lines?|output|messages?|flags?|mode)\b`)
	smallTargetRe    = regexp.MustCompile(`(?i)\b(?:debug (?:prints?|print statements?|statements?|logs?|logging|lines?|output|messages?)|imports?|comments?|comment blocks?|blank lines?|newlines?|log lines?|print statements?|prints?)\b`)
	reviewCommentRe  = regexp.MustCompile(`(?i)\b(?:code review|review|pr|reviewer|github) comments?\b`)
	fileRefRe        = regexp.MustCompile(`(?i)\b[\w./-]+\.(?:go|ts|tsx|js|py|md|json|ya?ml|toml|txt|sh|templ|sql)\b`)
	behaviorRe       = regexp.MustCompile(`(?i)\b(?:i|we) (?:want|need) (?:the|our) [\w./-]+(?: [\w./-]+){0,3} to (?:also )?(\w+)`)
	strongGoalRe     = regexp.MustCompile(`(?i)\b(?:bugs?|race conditions?|leaks?|unhandled (?:errors?|contexts?)|deadlocks?|(?:more )?features?(?:/fixes)?)\b`)
	sentenceBreakRe  = regexp.MustCompile(`[.!?;]\s+`)
	steerRe          = regexp.MustCompile(`(?i)^(?:(?:please|now|also|and|then|just|always)\s*[,;:]?\s*)*(?:follow|stick to|adhere to|respect|keep to) (?:the|our|my|this) (?:[\w-]+ ){0,2}(?:workflow|plan|process|instructions|rules|guidelines|conventions|style)\b`)
	configSteerRe    = regexp.MustCompile(`(?i)(?:\b(?:use|switch to|force(?: use)?|try(?: using)?|consider)(?: the| my)? ` + modelTokenPattern + `|\b(?:use|switch to) the default (?:model|provider)\b|\b(?:switch|change|set) (?:the )?(?:default )?(?:model|provider|thinking|effort)\b|\b(?:switch|change|set) (?:the )?(?:decider|router)(?: model)? to ` + modelTokenPattern + `|\b(?:switch|change|set) (?:the )?(?:decider|router) (?:thinking|effort)\b|\b(?:update|edit) my (?:configs?|settings|models\.json)\b)`)
	gitActionRe      = regexp.MustCompile(actionPrefix + `(` + gitVerbPattern + `)\b`)
	gitOpenVerbRe    = regexp.MustCompile(`(?i)^(?:cut a release|ship it|(?:open|create|make) (?:a )?(?:pr|pull request))$`)
	gitObjectRe      = regexp.MustCompile(`(?i)^\s*(?:(?:it|this|that|them|everything|repo|main|master|origin|v?\d[\w.]*|the (?:changes|commits?|branch|pr|pull request|fix(?:es)?|work|release|tag|build|code))\b|all(?:\s*$|\s*[.!?,;]|\s+(?:of (?:it|them)|(?:the |my |our )?(?:changes|commits|branches|tags|prs|pull requests|work|fixes))\b|\s+(?:to|into|on|onto|and|then)\b))`)
	rhetoricalTagRe  = regexp.MustCompile(`(?i)[,.!]?\s*(?:(?:if|does) (?:that|this|it) (?:makes?|make) sense|okay|ok|right|alright|yeah|got it|understood|sounds? good|capisce)\s*\?+$`)
	gitTargetRe      = regexp.MustCompile(`(?i)^\s*(?:to|into|on|onto)\s+(?:the\s+)?[\w./-]+`)
	gitConjRe        = regexp.MustCompile(`(?i)^\s*(?:,\s*)?(?:and|then)\s+`)
	controlRe        = regexp.MustCompile(actionPrefix + controlVerbPattern)
	stageMoveRe      = regexp.MustCompile(actionPrefix + stageMovePattern + `\b`)
	questionOpenRe   = regexp.MustCompile(`(?i)^(?:what|why|which|is there|are there|is it|does|do (?:we|you|i)|did|has|have you|should (?:we|i|you|it|this|that)|how (?:do|does|did|is|are|was|can|could|should|would|come|many|much)|(?:when|where) (?:is|are|was|does|do|did|will|should|can)|considering .* is there)\b`)
	requestOpenRe    = regexp.MustCompile(`(?i)^(?:can|could|would|will) you \w+`)
	imperativeTailRe = regexp.MustCompile(`(?i)[,;]\s*(?:please\s+|now\s+|also\s+|then\s+|just\s+)?(?:add|build|change|clean up|debug|design|fix|implement|improve|investigate|make|migrate|optimize|remove|refactor|replace|resolve|rewrite|solve|update|wire)\b`)
)

func IsQuestion(input string) bool {
	text := normalize(input)
	if loc := rhetoricalTagRe.FindStringIndex(text); loc != nil {
		if rest := strings.TrimSpace(text[:loc[0]]); len(strings.Fields(rest)) >= 4 && !strings.HasSuffix(rest, "?") && !questionOpenRe.MatchString(rest) {
			return false
		}
	}
	if strings.HasSuffix(text, "?") {
		return !requestOpenRe.MatchString(text) || !largerSignal(text)
	}
	if len(sentenceStarts(text)) != 1 || !questionOpenRe.MatchString(text) || requestOpenRe.MatchString(text) {
		return false
	}
	return !imperativeTailRe.MatchString(text)
}

func IsSteer(input string) bool {
	text := normalize(input)
	if steerRe.MatchString(text) {
		return true
	}
	return configSteerRe.MatchString(text) && !largerSignal(text)
}

func IsGitAction(input string) bool {
	text := normalize(input)
	if largerSignal(text) {
		return false
	}
	for _, start := range sentenceStarts(text) {
		if isGitClause(text[start:]) && leadAcks(text[:start]) {
			return true
		}
	}
	return false
}

func leadAcks(prefix string) bool {
	for _, part := range sentenceBreakRe.Split(prefix, -1) {
		if len(strings.Fields(part)) > 3 {
			return false
		}
	}
	return true
}

func isGitClause(clause string) bool {
	m := gitActionRe.FindStringSubmatchIndex(clause)
	if m == nil {
		return false
	}
	if gitOpenVerbRe.MatchString(clause[m[2]:m[3]]) {
		return true
	}
	rest := clause[m[1]:]
	trimmed := strings.TrimSpace(rest)
	if trimmed == "" || strings.Trim(trimmed, ".!?;,") == "" {
		return true
	}
	if gitObjectRe.MatchString(rest) || gitTargetRe.MatchString(rest) {
		return true
	}
	if conj := gitConjRe.FindString(rest); conj != "" {
		return isGitClause(rest[len(conj):])
	}
	return false
}

func IsWorkflowControl(input string) bool {
	return findAt(controlRe, normalize(input)) != nil
}

func RequestsStageMove(input string) bool {
	return findAt(stageMoveRe, normalize(input)) != nil
}

func NeverStarts(input string) bool {
	return IsQuestion(input) || IsSteer(input) || IsGitAction(input) || IsWorkflowControl(input)
}

func largerSignal(text string) bool {
	stripped := debugPhraseRe.ReplaceAllString(text, "")
	return largerTask(stripped) || wantsBehavior(text) || (auditActionRe.MatchString(text) && auditTargetRe.MatchString(text))
}

func ShouldStartWorkflow(input string) bool { return ShouldStartWorkflowWith(input, nil) }

func ShouldStartWorkflowWith(input string, extra []string) bool {
	if NeverStarts(input) {
		return false
	}
	text := normalize(input)
	if smallTaskRe.MatchString(text) {
		return false
	}
	if auditActionRe.MatchString(text) && auditTargetRe.MatchString(text) && (auditGoalRe.MatchString(text) || broadAuditRe.MatchString(text)) {
		return true
	}
	if auditActionRe.MatchString(text) && strongGoalRe.MatchString(text) && len(strings.Split(text, " ")) >= 5 && !strings.HasSuffix(text, "?") {
		return true
	}
	loc, extraHit := actionLoc(text, extra)
	if loc == nil {
		return false
	}
	if IsVague(text[loc[1]:]) {
		return false
	}
	taskText := debugPhraseRe.ReplaceAllString(text, "")
	if scopeOnlyWithFile(taskText, extraHit) {
		return false
	}
	return len(strings.Split(text, " ")) >= 5 && (extraHit || largerTask(taskText) || wantsBehavior(text))
}

func scopeOnlyWithFile(text string, extraHit bool) bool {
	return !extraHit && !largerTaskVerbRe.MatchString(text) && !largerTaskConjRe.MatchString(text) && scopeWordRe.MatchString(text) && (fileRefRe.MatchString(text) || isSmallTarget(text))
}

func isSmallTarget(text string) bool {
	return smallTargetRe.MatchString(reviewCommentRe.ReplaceAllString(text, ""))
}

func largerTask(text string) bool {
	if largerTaskRe.MatchString(text) {
		return true
	}
	return obsoleteSignalRe.MatchString(text) && !fileRefRe.MatchString(text) && !isSmallTarget(text)
}

func sentenceStarts(text string) []int {
	starts := []int{0}
	for _, m := range sentenceBreakRe.FindAllStringIndex(text, -1) {
		if m[1] < len(text) {
			starts = append(starts, m[1])
		}
	}
	return starts
}

func findAt(re *regexp.Regexp, text string) []int {
	for _, start := range sentenceStarts(text) {
		if loc := re.FindStringIndex(text[start:]); loc != nil {
			return []int{start + loc[0], start + loc[1]}
		}
	}
	return nil
}

func actionLoc(text string, extra []string) ([]int, bool) {
	loc := findAt(directActionRe, text)
	if loc != nil || len(extra) == 0 {
		return loc, false
	}
	verbs := make([]string, len(extra))
	for i, v := range extra {
		verbs[i] = regexp.QuoteMeta(v)
	}
	loc = findAt(regexp.MustCompile(actionPrefix+`(?:`+strings.Join(verbs, "|")+`)\b`), text)
	return loc, loc != nil
}

func ShouldStartFollowUpWith(input string, extra []string) bool {
	if NeverStarts(input) {
		return false
	}
	text := normalize(input)
	if smallTaskRe.MatchString(text) {
		return false
	}
	loc, extraHit := actionLoc(text, extra)
	if loc == nil {
		return false
	}
	if IsVague(text[loc[1]:]) {
		return false
	}
	words := len(strings.Split(text, " "))
	if words < 2 {
		return false
	}
	if words < 3 && !followUpNounRe.MatchString(text) {
		return false
	}
	taskText := debugPhraseRe.ReplaceAllString(text, "")
	if !extraHit && isSmallTarget(text) && !followUpNounRe.MatchString(text) && !largerTask(taskText) {
		return false
	}
	scopeText := errorPhraseRe.ReplaceAllString(text, "")
	return followUpScopeRe.MatchString(scopeText) || (largerTask(taskText) && !scopeOnlyWithFile(taskText, extraHit))
}

func normalize(input string) string {
	return strings.Join(strings.Fields(input), " ")
}

func wantsBehavior(text string) bool {
	m := behaviorRe.FindStringSubmatch(text)
	if m == nil {
		return false
	}
	switch strings.ToLower(m[1]) {
	case "be", "stay", "look", "say", "show", "print":
		return false
	}
	return true
}

func IsVague(input string) bool {
	return vagueRe.MatchString(normalize(input))
}
