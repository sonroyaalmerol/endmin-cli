package guidance

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
)

// builtins are the skills that come with the harness. They are found last,
// so a skill of the user's or the repository's of the same name wins.
var builtins = []Skill{
	{Name: "unslop", Description: "Cut AI tells from any writing.", ModelHidden: true, text: prosecheck.Skill},
	{Name: "technical-writing", Description: "Layered technical-writing standard: Diátaxis structure, Google developer style sentences, STE instruction rules, Global English syntax. Use for /technical-writing or when writing or reviewing docs, RFCs, readmes, PR descriptions, or commit messages.", ModelHidden: true, text: prosecheck.TechnicalWriting.Text},
}

func withBuiltins(found []Skill) []Skill {
	seen := make(map[string]bool, len(found))
	for _, s := range found {
		seen[s.Name] = true
	}
	for _, s := range builtins {
		if !seen[s.Name] && len(found) < maxSkills {
			found = append(found, s)
		}
	}
	return found
}
