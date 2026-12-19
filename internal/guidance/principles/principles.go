// Package principles holds the engineering principles every coding model
// works by. Each has a one-line rule, which the prompts of the roles it
// applies to carry, and a full text, which the user runs as a skill and the
// reviewer reads when a fixed check finds a change that may break it.
package principles

import (
	"embed"
	"io/fs"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

//go:embed skills
var files embed.FS

var sources = func() map[string]*prompt.Source {
	sub, err := fs.Sub(files, "skills")
	if err != nil {
		panic(err) // the folder is embedded
	}
	return prompt.NewFS("principles", sub)
}()

// The principles, by their names.
const (
	FixRootCauses   = "fix-root-causes"
	ExperienceFirst = "experience-first"
	Boundaries      = "boundary-discipline"
	AttackPremise   = "attack-the-premise"
	Laziness        = "laziness-protocol"
	ModelDomain     = "model-the-domain"
	ProveItWorks    = "prove-it-works"
	OutcomeOriented = "outcome-oriented-execution"
	TypeSystem      = "type-system-discipline"
	TestBehavior    = "test-behavior-not-implementation"
	SequenceUnits   = "sequence-verifiable-units"
	Layout          = "layout-by-subject"
	skillNamePrefix = "principle-"
)

// All are the principles, in the order the prompts list them.
var All = []string{FixRootCauses, ExperienceFirst, Boundaries, AttackPremise, Laziness, ModelDomain, ProveItWorks, OutcomeOriented, TypeSystem, TestBehavior, SequenceUnits, Layout}

// ForWriters are the principles of a model that writes code.
var ForWriters = []string{FixRootCauses, Boundaries, Laziness, ModelDomain, ProveItWorks, TypeSystem, TestBehavior, SequenceUnits, Layout}

// ForLeads are the principles of a model that plans the work and directs
// the models that write it.
var ForLeads = []string{FixRootCauses, ExperienceFirst, AttackPremise, Laziness, ProveItWorks, OutcomeOriented, SequenceUnits, Layout}

// About is a principle's one-line rule.
func About(name string) prompt.Text { return sources[name+"/about.md"].Text() }

// Text is a principle's full text.
func Text(name string) prompt.Text { return sources[name+"/text.md"].Text() }

// SkillName is the name the user runs a principle by.
func SkillName(name string) string { return skillNamePrefix + name }

var listHead = prompt.New("principles/head.md", "## Principles\n\nWork by these principles. Each says when it applies.")

// Rules are the one-line rules of names, under a heading, for a prompt.
func Rules(names []string) prompt.Text {
	texts := []prompt.Text{listHead.Text()}
	for _, name := range names {
		if slices.Contains(All, name) {
			texts = append(texts, prompt.Join(itemHead.With(map[string]any{"Name": name}), About(name)))
		}
	}
	return prompt.Join(texts...)
}

var itemHead = prompt.New("principles/item.md", "### {{.Name}}", "Name")
