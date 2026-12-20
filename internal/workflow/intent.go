package workflow

import (
	"iter"
	"regexp"
	"strings"
	"sync"
	"unicode"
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
	goAheadObjectPattern  = `(?:it|this|that|them|those|it all|them all|everything|all of (?:it|that|them)|(?:the|your|those|these|all the|all your) (?:\w+ )?(?:plan|recommendations|suggestions|proposals|changes|fixes|findings|ideas|improvements))`
	controlVerbPattern    = `(?:pause(?: the workflow)?(?: after this stage)?|stop (?:the workflow|the run|this run|run)|resume|continue the workflow|abort the run|` + stageMovePattern + `)\b`
)

// Most CLI invocations never classify a prompt. Compile each expression
// once, when its part of the classifier is first used.
func intentPattern(pattern string) func() *regexp.Regexp {
	return sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(pattern) })
}

var (
	directActionRe   = intentPattern(actionPrefix + `(?:\w+ly\s+)?(?:(?:i|we) (?:want|need) an? (?:\w+ )?(?:refactor|rewrite|redesign|overhaul|migration)\b|do (?:some )?research\b|(?:i|we) (?:want|need) (?:the|our) [\w./-]+(?: [\w./-]+){0,3} to (?:also )?\w+|do an? (?:\w+ )?cut-?over (?:for|of|to)\b|load[- ]balance\b|nuke\b|clean up\b|consolidate|deduplicate|improve|overhaul|remove|research|add|build|change|debug|design|evaluate|fix|implement|investigate|migrate|optimize|port|redesign|refactor|replace|resolve|rewrite|solve|support|trace|update|wire)\b`)
	largerTaskVerbRe = intentPattern(`(?i)` + largerTaskVerbPattern)
	scopeWordRe      = intentPattern(`(?i)` + scopeWordPattern)
	largerTaskConjRe = intentPattern(`(?i)` + largerTaskConjPattern)
	largerTaskRe     = intentPattern(`(?i)` + largerTaskVerbPattern + `|` + scopeWordPattern + `|` + largerTaskConjPattern)
	obsoleteSignalRe = intentPattern(`(?i)\b(?:as|since|because) (?:it|they)(?:'s| is| are| seems? to be| seem to be)? (?:useless|obsolete|redundant|unused|dead|deprecated)\b`)
	smallTaskRe      = intentPattern(`(?i)\b(?:typo|(?:one|single|1)[- ]line|quick fix|formatting[- ]only|indentation[- ]only)\b`)
	auditActionRe    = intentPattern(actionPrefix + `(?:audit|review|inspect|scan|find|look for|check(?: and see)?|do (?:an? )?(?:audit|review))\b`)
	auditTargetRe    = intentPattern(`(?i)\b(?:repo(?:sitory)?|codebase|project|working tree|packages?|modules?|implementation|source code|diff)\b`)
	auditGoalRe      = intentPattern(`(?i)\b(?:bugs?|issues?|regressions?|defects?|correctness|broken behavior)\b`)
	broadAuditRe     = intentPattern(`(?i)\b(?:audit|review|inspect|scan)\b.*\b(?:repo(?:sitory)?|codebase|project|working tree|packages?|modules?|implementation|source code|diff)\b`)
	vagueRe          = intentPattern(`(?i)^(?:it|this|that|them|those|what we discussed|(?:the|our)\s+(?:(?:agreed|chosen|previous|proposed)\s+)?(?:plan|design|proposal|changes?|fix|option))(?:\s+(?:above|now|please|from earlier|as (?:planned|discussed)))?[.!?]*$`)
	followUpScopeRe  = intentPattern(`(?i)\b(?:all|every(?:thing)?|remaining|rest|risks?|issues?|findings?|problems?|bugs?|gaps?|todos?|items?|errors?|failures?|warnings?)\b`)
	followUpNounRe   = intentPattern(`(?i)\b(?:risks|issues|findings|problems|bugs|gaps|todos|items|errors|failures|warnings)\b`)
	errorPhraseRe    = intentPattern(`(?i)\berror (?:messages?|handling|codes?|text|strings?|wrapping)\b`)
	debugPhraseRe    = intentPattern(`(?i)\bdebug (?:prints?|print statements?|statements?|logs?|logging|lines?|output|messages?|flags?|mode)\b`)
	smallTargetRe    = intentPattern(`(?i)\b(?:debug (?:prints?|print statements?|statements?|logs?|logging|lines?|output|messages?)|imports?|comments?|comment blocks?|blank lines?|newlines?|log lines?|print statements?|prints?)\b`)
	reviewCommentRe  = intentPattern(`(?i)\b(?:code review|review|pr|reviewer|github) comments?\b`)
	fileRefRe        = intentPattern(`(?i)\b[\w./-]+\.(?:go|ts|tsx|js|py|md|json|ya?ml|toml|txt|sh|templ|sql)\b`)
	behaviorRe       = intentPattern(`(?i)\b(?:i|we) (?:want|need) (?:the|our) [\w./-]+(?: [\w./-]+){0,3} to (?:also )?(\w+)`)
	strongGoalRe     = intentPattern(`(?i)\b(?:bugs?|race conditions?|leaks?|unhandled (?:errors?|contexts?)|deadlocks?|(?:more )?features?(?:/fixes)?)\b`)
	sentenceBreakRe  = intentPattern(`[.!?;]\s+`)
	steerRe          = intentPattern(`(?i)^(?:(?:please|now|also|and|then|just|always)\s*[,;:]?\s*)*(?:follow|stick to|adhere to|respect|keep to) (?:the|our|my|this) (?:[\w-]+ ){0,2}(?:workflow|plan|process|instructions|rules|guidelines|conventions|style)\b`)
	configSteerRe    = intentPattern(`(?i)(?:\b(?:use|switch to|force(?: use)?|try(?: using)?|consider)(?: the| my)? ` + modelTokenPattern + `|\b(?:use|switch to) the default (?:model|provider)\b|\b(?:switch|change|set) (?:the )?(?:default )?(?:model|provider|thinking|effort)\b|\b(?:switch|change|set) (?:the )?(?:decider|router)(?: model)? to ` + modelTokenPattern + `|\b(?:switch|change|set) (?:the )?(?:decider|router) (?:thinking|effort)\b|\b(?:update|edit) my (?:configs?|settings|models\.json)\b)`)
	gitActionRe      = intentPattern(actionPrefix + `(` + gitVerbPattern + `)\b`)
	gitOpenVerbRe    = intentPattern(`(?i)^(?:cut a release|ship it|(?:open|create|make) (?:a )?(?:pr|pull request))$`)
	gitObjectRe      = intentPattern(`(?i)^\s*(?:(?:it|this|that|them|everything|repo|main|master|origin|v?\d[\w.]*|the (?:changes|commits?|branch|pr|pull request|fix(?:es)?|work|release|tag|build|code))\b|all(?:\s*$|\s*[.!?,;]|\s+(?:of (?:it|them)|(?:the |my |our )?(?:changes|commits|branches|tags|prs|pull requests|work|fixes))\b|\s+(?:to|into|on|onto|and|then)\b))`)
	rhetoricalTagRe  = intentPattern(`(?i)[,.!]?\s*(?:(?:if|does) (?:that|this|it) (?:makes?|make) sense|okay|ok|right|alright|yeah|got it|understood|sounds? good|capisce)\s*\?+$`)
	gitTargetRe      = intentPattern(`(?i)^\s*(?:to|into|on|onto)\s+(?:the\s+)?[\w./-]+`)
	gitConjRe        = intentPattern(`(?i)^\s*(?:,\s*)?(?:and|then)\s+`)
	controlRe        = intentPattern(actionPrefix + controlVerbPattern)
	questionOpenRe   = intentPattern(`(?i)^(?:what|why|which|is there|are there|is it|does|do (?:we|you|i)|did|has|have you|should (?:we|i|you|it|this|that)|how (?:do|does|did|is|are|was|can|could|should|would|come|many|much)|(?:when|where) (?:is|are|was|does|do|did|will|should|can)|considering .* is there)\b`)
	requestOpenRe    = intentPattern(`(?i)^(?:can|could|would|will) you \w+`)
	imperativeTailRe = intentPattern(`(?i)[,;]\s*(?:please\s+|now\s+|also\s+|then\s+|just\s+)?(?:add|build|change|clean up|debug|design|fix|implement|improve|investigate|make|migrate|optimize|remove|refactor|replace|resolve|rewrite|solve|update|wire)\b`)
	refersBackRe     = intentPattern(`(?i)\b(?:all|each|every one|any|some|most|both|the rest|none) of (?:that|this|those|these|them|it|the above|what)\b|\ball (?:that|this|those|these)\b|\b(?:them|those|these|it) all\b|\b(?:that|those|these|them)\s*[.!]*$|\b(?:your|the|those|these|all the|the suggested|the proposed|the recommended) (?:\w+ ){0,2}?(?:findings|recommendations|suggestions|proposals|ideas|improvements|opinions|points|options|next steps|action items)\b|\b(?:all|every|the remaining|remaining|the rest of the|those|these|the above) (?:\w+ )?(?:issues|bugs|risks|problems|gaps|findings|todos|items|changes|fixes)\b|\bthe rest\b|\bwhat (?:you|we) (?:found|suggested|proposed|recommended|said|listed|described|outlined|discussed|agreed)\b|\babove\b|\b(?:as|like) (?:you |we )?(?:suggested|proposed|recommended|discussed|planned|agreed)\b|\b(?:implement|do|apply|fix|resolve|address|tackle) (?:it all|everything|them all)\b|^(?:(?:ok(?:ay)?|yes|yeah|yep|sure|great|perfect|nice|cool|alright)\W+)*(?:that|this|those|these|it|all (?:of )?(?:that|this|it)|everything|they) (?:all )?(?:feels?|looks?|sounds?|seems?|is|are)\b`)
	goAheadClauseRe  = intentPattern(`(?i)^(?:(?:please|now|then|so|just|and|ok(?:ay)?|alright|yes|yeah|yep|sure)\s+)*(?:(?:go ahead|go for it|proceed|continue|start|begin|let(?:'|’)s (?:go|proceed|start|begin))(?: with ` + goAheadObjectPattern + `)?|make it so|yes please|(?:do|implement|apply|fix|resolve|address|let(?:'|’)s do) ` + goAheadObjectPattern + `)(?:\s+(?:please|now|then|already))*$`)
	ackClauseRe      = intentPattern(`(?i)^(?:please|now|then|thanks|thank you|ok(?:ay)?|alright|all right|yes|yeah|yep|yup|sure|great|perfect|nice|cool|good|fine|agreed|approved|lgtm|(?:that |this |it |all (?:of )?(?:that|this|it) |everything )?(?:all )?(?:sounds?|looks?|feels?|seems?) (?:good|great|fine|right|ok(?:ay)?|solid))$`)
	clauseSplitRe    = intentPattern(`(?i)\s*(?:[,.!;:]+|\s(?:and|then|so)\s)\s*`)
)

func IsQuestion(input string) bool { return isQuestion(normalize(input)) }

func isQuestion(text string) bool {
	if loc := rhetoricalTagRe().FindStringIndex(text); loc != nil {
		if rest := strings.TrimSpace(text[:loc[0]]); len(strings.Fields(rest)) >= 4 && !strings.HasSuffix(rest, "?") && !questionOpenRe().MatchString(rest) {
			return false
		}
	}
	if strings.HasSuffix(text, "?") {
		return !requestOpenRe().MatchString(text) || !largerSignal(text)
	}
	if sentenceBreakRe().MatchString(text) || !questionOpenRe().MatchString(text) || requestOpenRe().MatchString(text) {
		return false
	}
	return !imperativeTailRe().MatchString(text)
}

func IsSteer(input string) bool { return isSteer(normalize(input)) }

func isSteer(text string) bool {
	if steerRe().MatchString(text) {
		return true
	}
	return configSteerRe().MatchString(text) && !largerSignal(text)
}

func IsGitAction(input string) bool { return isGitAction(normalize(input)) }

func isGitAction(text string) bool {
	for start := range sentenceStarts(text) {
		if isGitClause(text[start:]) && leadAcks(text[:start]) {
			return !largerSignal(text)
		}
	}
	return false
}

func leadAcks(prefix string) bool {
	for _, part := range sentenceBreakRe().Split(prefix, -1) {
		if len(strings.Fields(part)) > 3 {
			return false
		}
	}
	return true
}

func isGitClause(clause string) bool {
	m := gitActionRe().FindStringSubmatchIndex(clause)
	if m == nil {
		return false
	}
	if gitOpenVerbRe().MatchString(clause[m[2]:m[3]]) {
		return true
	}
	rest := clause[m[1]:]
	trimmed := strings.TrimSpace(rest)
	if trimmed == "" || strings.Trim(trimmed, ".!?;,") == "" {
		return true
	}
	if gitObjectRe().MatchString(rest) || gitTargetRe().MatchString(rest) {
		return true
	}
	if conj := gitConjRe().FindString(rest); conj != "" {
		return isGitClause(rest[len(conj):])
	}
	return false
}

func IsWorkflowControl(input string) bool {
	return findAt(controlRe(), normalize(input)) != nil
}

func NeverStarts(input string) bool {
	return neverStarts(normalize(input))
}

func neverStarts(text string) bool {
	return isQuestion(text) || isSteer(text) || isGitAction(text) || findAt(controlRe(), text) != nil
}

func withoutDebugPhrase(text string) string {
	if !debugPhraseRe().MatchString(text) {
		return text
	}
	return debugPhraseRe().ReplaceAllString(text, "")
}

func largerSignal(text string) bool {
	stripped := withoutDebugPhrase(text)
	return largerTask(stripped) || wantsBehavior(text) || (auditActionRe().MatchString(text) && auditTargetRe().MatchString(text))
}

func ShouldStartWorkflowWith(input string, extra []string) bool {
	text := normalize(input)
	if neverStarts(text) || smallTaskRe().MatchString(text) {
		return false
	}
	audit := auditActionRe().MatchString(text)
	if audit && auditTargetRe().MatchString(text) && (auditGoalRe().MatchString(text) || broadAuditRe().MatchString(text)) {
		return true
	}
	if audit && strongGoalRe().MatchString(text) && strings.Count(text, " ") >= 4 && !strings.HasSuffix(text, "?") {
		return true
	}
	loc, extraHit := actionLoc(text, extra)
	if loc == nil {
		return false
	}
	if IsVague(text[loc[1]:]) {
		return false
	}
	taskText := withoutDebugPhrase(text)
	if scopeOnlyWithFile(taskText, extraHit) {
		return false
	}
	return strings.Count(text, " ") >= 4 && (extraHit || largerTask(taskText) || wantsBehavior(text))
}

func scopeOnlyWithFile(text string, extraHit bool) bool {
	return !extraHit && !largerTaskVerbRe().MatchString(text) && !largerTaskConjRe().MatchString(text) && scopeWordRe().MatchString(text) && (fileRefRe().MatchString(text) || isSmallTarget(text))
}

func isSmallTarget(text string) bool {
	return smallTargetRe().MatchString(reviewCommentRe().ReplaceAllString(text, ""))
}

func largerTask(text string) bool {
	if largerTaskRe().MatchString(text) {
		return true
	}
	return obsoleteSignalRe().MatchString(text) && !fileRefRe().MatchString(text) && !isSmallTarget(text)
}

func sentenceStarts(text string) iter.Seq[int] {
	return func(yield func(int) bool) {
		if !yield(0) {
			return
		}
		for pos := 0; pos < len(text); {
			m := sentenceBreakRe().FindStringIndex(text[pos:])
			if m == nil {
				return
			}
			pos += m[1]
			if pos < len(text) && !yield(pos) {
				return
			}
		}
	}
}

func findAt(re *regexp.Regexp, text string) []int {
	for start := range sentenceStarts(text) {
		if loc := re.FindStringIndex(text[start:]); loc != nil {
			return []int{start + loc[0], start + loc[1]}
		}
	}
	return nil
}

func actionLoc(text string, extra []string) ([]int, bool) {
	loc := findAt(directActionRe(), text)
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
	text := normalize(input)
	if neverStarts(text) || smallTaskRe().MatchString(text) {
		return false
	}
	loc, extraHit := actionLoc(text, extra)
	if loc == nil {
		return false
	}
	if IsVague(text[loc[1]:]) {
		return false
	}
	words := (1 + strings.Count(text, " "))
	if words < 2 {
		return false
	}
	if words < 3 && !followUpNounRe().MatchString(text) {
		return false
	}
	taskText := withoutDebugPhrase(text)
	if !extraHit && isSmallTarget(text) && !followUpNounRe().MatchString(text) && !largerTask(taskText) {
		return false
	}
	scopeText := errorPhraseRe().ReplaceAllString(text, "")
	return followUpScopeRe().MatchString(scopeText) || (largerTask(taskText) && !scopeOnlyWithFile(taskText, extraHit))
}

// RefersBack reports whether the text points at something said before it,
// such as "all of that", "your recommendations" or "the rest".
func RefersBack(input string) bool {
	return refersBackRe().MatchString(normalize(input))
}

// IsGoAhead reports whether the text only approves going on with what came
// before it, as "go ahead", "yes, do it" or "looks good, implement it" do.
func IsGoAhead(input string) bool {
	text := normalize(input)
	if text == "" || isQuestion(text) || isGitAction(text) || isSteer(text) {
		return false
	}
	goes := false
	for _, clause := range clauseSplitRe().Split(text, -1) {
		switch {
		case clause == "":
		case goAheadClauseRe().MatchString(clause):
			goes = true
		case !ackClauseRe().MatchString(clause):
			return false
		}
	}
	return goes
}

func normalize(input string) string {
	text := strings.TrimSpace(input)
	for i, r := range text {
		if r == ' ' {
			if i > 0 && text[i-1] == ' ' {
				return strings.Join(strings.Fields(text), " ")
			}
		} else if unicode.IsSpace(r) {
			return strings.Join(strings.Fields(text), " ")
		}
	}
	return text
}

func wantsBehavior(text string) bool {
	m := behaviorRe().FindStringSubmatch(text)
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
	return vagueRe().MatchString(normalize(input))
}
