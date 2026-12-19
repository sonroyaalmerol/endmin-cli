package guidance

import (
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/principles"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

// builtins are the skills that come with the harness. They are found last,
// so a skill of the user's or the repository's of the same name wins.
func builtins() []Skill {
	out := []Skill{
		{Name: "unslop", Description: "Cut AI tells from any writing.", ModelHidden: true, text: prosecheck.Skill},
		{Name: "technical-writing", Description: "Layered technical-writing standard: Diátaxis structure, Google developer style sentences, STE instruction rules, Global English syntax. Use for /technical-writing or when writing or reviewing docs, RFCs, readmes, PR descriptions, or commit messages.", ModelHidden: true, text: prosecheck.TechnicalWriting.Text},
	}
	for _, name := range principles.All {
		out = append(out, Skill{
			Name:        principles.SkillName(name),
			Description: strings.TrimSpace(principles.About(name).String()),
			ModelHidden: true,
			text:        func() prompt.Text { return principles.Text(name) },
		})
	}
	return out
}

var builtinSkills = sync.OnceValue(builtins)

func withBuiltins(found []Skill) []Skill {
	seen := make(map[string]bool, len(found))
	for _, s := range found {
		seen[s.Name] = true
	}
	for _, s := range builtinSkills() {
		if !seen[s.Name] && len(found) < maxSkills {
			found = append(found, s)
		}
	}
	return found
}
