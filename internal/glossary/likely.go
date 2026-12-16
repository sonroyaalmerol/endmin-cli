package glossary

import (
	"slices"
	"strings"
)

// The word of a concept is often a verb as well: run is what a program does
// and a record in its history. Grammar tells most of them apart. It finds a
// little too much on purpose, for a model to strike out what is wrong.

// verbs are words that name things in code and are verbs too.
var verbs = wordSet(`access act address alert archive audit backup batch block book branch break buffer build bundle cache call change charge check claim
clone commit compile copy count crash debug delegate delete deploy design dispatch display document download draft dump edit embed estimate exchange execute
export fetch field filter find flag fork format function grant group guide handle help hook import index input insert install issue judge kill label launch
limit link list load lock log look map mark match merge message mount move notice offer open order output pack patch pause pin ping pipe plan play poll post
process profile program project prompt publish pull push query queue quote range rank rate read record refresh release render repair replay reply report
request rescue reset resolve restart result retry return review revise route run sample save scan schedule scope score script search seed select send set
share ship show sign sort split stage start state step stop store stream submit switch sync tag target task template test trace track trade transfer trigger
update upgrade upload use view visit vote wait walk watch work wrap write`)

// before are the words that a thing follows, as in "a run" or "of runs".
var before = wordSet(`a an the this that these those each every any some no one two three another other its their our your my his her all both many most several
few more per of by between within during across previous past last next first second new old current same single whole active finished failed earlier older
later concurrent parallel which whose what`)

// never come between such a word and the thing, as in "that will run".
var never = wordSet(`to can could will would should must may might shall not never cannot does do did is are was were be been i you we they it he she who and or then
also always only just`)

// objects start what a verb is done to.
var objects = wordSet(`a an the this that these those each every any all no its their it them only once again`)

func wordSet(text string) map[string]bool {
	set := map[string]bool{}
	for word := range strings.FieldsSeq(text) {
		set[word] = true
	}
	return set
}

func alsoVerb(term string) bool {
	words := Words(term)
	return len(words) == 1 && verbs[strings.ToLower(words[0])]
}

// Likely says whether a name that has the word of a term in it may stand for
// the term. A function that starts with a verb does what it says, unless its
// declaration has the term in it a second time: RunCommand(argv) runs, and
// RunStatus(run Run) is about a run.
func Likely(term string, n Name) bool {
	if n.Kind != "func" && n.Kind != "method" || !alsoVerb(term) {
		return true
	}
	swap := []Swap{NewSwap(term, term)}
	words := Words(n.Name)
	if len(words) == 0 || len(find(words[0], swap, false)) == 0 {
		return !sentence(words, swap)
	}
	return len(find(n.Source, swap, false)) > len(find(n.Name, swap, false))
}

// sentence says whether a name, as those of tests do, reads as a sentence
// that has the word for its verb each time: PlanRunsEveryStep.
func sentence(words []string, swap []Swap) bool {
	verb := false
	for i, word := range words {
		if len(find(word, swap, false)) == 0 {
			continue
		}
		next, prior := "", strings.ToLower(words[i-1])
		if i+1 < len(words) {
			next = strings.ToLower(words[i+1])
		}
		if !(objects[next] && !before[prior]) && prior != "it" && prior != "they" && prior != "to" {
			return false
		}
		verb = true
	}
	return verb
}

// LikelyText says whether a line of text speaks of the term as a thing.
func LikelyText(term, line string) bool {
	if !alsoVerb(term) {
		return true
	}
	words := strings.FieldsFunc(line, func(r rune) bool { return strings.ContainsRune(" \t/*#>", r) })
	key := Key(term)
	for i, word := range words {
		bare, owns := strings.CutSuffix(strings.ToLower(strings.Trim(word, ".,;:!?()\"`")), "'s")
		if bare != key && bare != key+"s" && bare != key+"es" {
			// Part of a name, such as run-a1B2c3 or RunID, is what the name is.
			if strings.ContainsAny(bare, "-_") && slices.ContainsFunc(strings.FieldsFunc(bare, func(r rune) bool { return r == '-' || r == '_' }), func(part string) bool { return part == key }) {
				return true
			}
			continue
		}
		if owns {
			return true
		}
		for back := 1; back <= 2 && i >= back; back++ {
			prior := words[i-back]
			if strings.ContainsAny(prior[len(prior)-1:], ".,;:!?)") {
				break
			}
			prior = strings.ToLower(strings.Trim(prior, "(\"`"))
			if before[prior] {
				return true
			}
			if never[prior] {
				break
			}
		}
	}
	return false
}
