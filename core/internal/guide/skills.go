package guide

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/skillsource"
)

const CmdSkills = "skills"

const (
	skillsUsage      = "/skills add <GitHub URL or owner/repo>, /skills remove <URL>, /skills update, or /skills alone to pick"
	skillsMenuTitle  = "Skills from GitHub"
	skillsAddOption  = "Add a repository or folder"
	skillsUpdateOpt  = "Update them now"
	skillsChooseFmt  = "Choose which skills of %s"
	skillsRemoveFmt  = "Remove %s"
	skillsAddTitle   = "The GitHub URL of a repository or of a folder of one, such as https://github.com/<owner>/<repo>, or owner/repo"
	skillsPickFmt    = "%s has %d skills. Pick one to tick or untick it, then use the ticked ones."
	skillsAllFmt     = "Use all %d, and those it adds later"
	skillsTickedFmt  = "Use the %d ticked"
	skillsTicked     = "[x] "
	skillsUnticked   = "[ ] "
	skillsSomeTicked = "[-] "
	skillsGroupFmt   = "%severy skill in %s (%d)"
	skillsPickDescRn = 70
)

func (s *Session) RequestSkills(args string) {
	keeper := s.host.SkillKeeper()
	if keeper == nil {
		s.host.EmitError(s.host.SessionID(), "/"+CmdSkills+": installing skills needs the daemon")
		return
	}
	if !s.installingSkills.CompareAndSwap(false, true) {
		return
	}
	if !s.host.Spawn(func() {
		defer s.installingSkills.Store(false)
		if err := s.skills(s.host.UserContext(), keeper, args); err != nil {
			s.host.EmitError(s.host.SessionID(), "/"+CmdSkills+": "+err.Error())
		}
	}) {
		s.installingSkills.Store(false)
	}
}

func (s *Session) skills(ctx context.Context, keeper *skillsource.Keeper, args string) error {
	verb, rest, _ := strings.Cut(strings.TrimSpace(args), " ")
	rest = strings.TrimSpace(rest)
	switch verb {
	case "":
		return s.skillsMenu(ctx, keeper)
	case "add", "install":
		if rest == "" {
			return s.askSkillSource(ctx, keeper)
		}
		return s.addSkills(ctx, keeper, rest)
	case "remove", "rm", "uninstall":
		if rest == "" {
			return fmt.Errorf("give the URL to remove: %s", skillsUsage)
		}
		src, err := keeper.Remove(rest)
		if err != nil {
			return err
		}
		s.host.Notify("info", "Removed the skills of "+src.Where())
		return nil
	case "update":
		s.updateSkills(ctx, keeper)
		return nil
	case "list", "ls":
		s.host.Notify("info", skillsSummary(keeper.List()))
		return nil
	}
	if _, err := skillsource.Parse(verb); err == nil && rest == "" {
		return s.addSkills(ctx, keeper, verb)
	}
	return fmt.Errorf("unknown %q: %s", verb, skillsUsage)
}

func (s *Session) skillsMenu(ctx context.Context, keeper *skillsource.Keeper) error {
	installed := keeper.List()
	if !s.host.HasUI() {
		s.host.Notify("info", skillsSummary(installed))
		return nil
	}
	options := []string{skillsAddOption}
	if len(installed) > 0 {
		options = append(options, skillsUpdateOpt)
	}
	for _, item := range installed {
		if len(item.Skills) > 1 {
			options = append(options, fmt.Sprintf(skillsChooseFmt, item.Source.Where()))
		}
	}
	for _, item := range installed {
		options = append(options, fmt.Sprintf(skillsRemoveFmt, item.Source.Where()))
	}
	picked, ok := s.host.Select(ctx, skillsMenuTitle+"\n\n"+skillsSummary(installed), options)
	if !ok {
		return nil
	}
	switch picked {
	case skillsAddOption:
		return s.askSkillSource(ctx, keeper)
	case skillsUpdateOpt:
		s.updateSkills(ctx, keeper)
		return nil
	}
	for _, item := range installed {
		switch picked {
		case fmt.Sprintf(skillsChooseFmt, item.Source.Where()):
			return s.chooseSkills(ctx, keeper, item)
		case fmt.Sprintf(skillsRemoveFmt, item.Source.Where()):
			if _, err := keeper.Remove(item.Source.String()); err != nil {
				return err
			}
			s.host.Notify("info", "Removed the skills of "+item.Source.Where())
		}
	}
	return nil
}

func (s *Session) askSkillSource(ctx context.Context, keeper *skillsource.Keeper) error {
	answer, ok := s.host.RequestEditor(ctx, skillsAddTitle, "")
	if !ok || strings.TrimSpace(answer) == "" {
		return nil
	}
	return s.addSkills(ctx, keeper, strings.TrimSpace(answer))
}

func (s *Session) addSkills(ctx context.Context, keeper *skillsource.Keeper, raw string) error {
	s.host.Notify("info", "Fetching the skills of "+raw+" …")
	item, err := keeper.Fetch(ctx, raw)
	if err != nil {
		return err
	}
	if len(item.Source.Skills) == 0 && len(item.Skills) > 1 && s.host.HasUI() {
		for _, listed := range keeper.List() {
			if listed.Source.Same(item.Source) {
				item.Source.Skills = listed.Source.Skills
			}
		}
		return s.chooseSkills(ctx, keeper, item)
	}
	if err := keeper.Save(item.Source); err != nil {
		return err
	}
	s.host.Notify("info", addedSkills(item))
	return nil
}

func (s *Session) chooseSkills(ctx context.Context, keeper *skillsource.Keeper, item skillsource.Installed) error {
	picks, ok := s.pickSkills(ctx, item)
	if !ok {
		return keeper.Discard(item.Source)
	}
	item.Source.Skills = picks
	if err := keeper.Save(item.Source); err != nil {
		return err
	}
	s.host.Notify("info", addedSkills(item))
	return nil
}

func (s *Session) pickSkills(ctx context.Context, item skillsource.Installed) ([]string, bool) {
	ticked := map[string]bool{}
	for _, name := range item.Source.Skills {
		ticked[name] = true
	}
	var groups []string
	members := map[string][]string{}
	for _, skill := range item.Skills {
		g := item.Group(skill)
		if _, ok := members[g]; !ok {
			groups = append(groups, g)
		}
		members[g] = append(members[g], skill.Name)
	}
	if len(groups) < 2 {
		groups = nil
	}
	all := fmt.Sprintf(skillsAllFmt, len(item.Skills))
	title := fmt.Sprintf(skillsPickFmt, item.Source.Where(), len(item.Skills))
	cursorKey := ""
	for {
		count := 0
		for _, skill := range item.Skills {
			if ticked[skill.Name] {
				count++
			}
		}
		done := fmt.Sprintf(skillsTickedFmt, count)
		options := []string{all}
		if count > 0 {
			options = append(options, done)
		}
		keys := map[string]string{}
		cursor := ""
		add := func(key, label string) {
			keys[label] = key
			options = append(options, label)
			if key == cursorKey {
				cursor = label
			}
		}
		for _, g := range groups {
			on := 0
			for _, name := range members[g] {
				if ticked[name] {
					on++
				}
			}
			mark := skillsUnticked
			switch on {
			case len(members[g]):
				mark = skillsTicked
			case 0:
			default:
				mark = skillsSomeTicked
			}
			add("g:"+g, fmt.Sprintf(skillsGroupFmt, mark, cmp.Or(g, "the top folder"), len(members[g])))
		}
		for _, skill := range item.Skills {
			mark := skillsUnticked
			if ticked[skill.Name] {
				mark = skillsTicked
			}
			add("s:"+skill.Name, mark+skillLabel(skill))
		}
		picked, ok := s.host.SelectAt(ctx, title, options, cursor)
		if !ok {
			return nil, false
		}
		switch picked {
		case all:
			return nil, true
		case done:
			var out []string
			for _, skill := range item.Skills {
				if ticked[skill.Name] {
					out = append(out, skill.Name)
				}
			}
			return out, true
		}
		key, ok := keys[picked]
		if !ok {
			return nil, false
		}
		cursorKey = key
		if name, ok := strings.CutPrefix(key, "s:"); ok {
			ticked[name] = !ticked[name]
			continue
		}
		names := members[strings.TrimPrefix(key, "g:")]
		every := !slices.ContainsFunc(names, func(name string) bool { return !ticked[name] })
		for _, name := range names {
			ticked[name] = !every
		}
	}
}

func skillLabel(skill guidance.Skill) string {
	if skill.Description == "" {
		return skill.Name
	}
	desc := skill.Description
	if runes := []rune(desc); len(runes) > skillsPickDescRn {
		desc = string(runes[:skillsPickDescRn-1]) + "…"
	}
	return skill.Name + ": " + desc
}

func addedSkills(item skillsource.Installed) string {
	return fmt.Sprintf("Added %s at %s: %s. They follow its branch from now on.", item.Source.Where(), short(item.State.Commit), skillsource.Names(item.Used()))
}

func (s *Session) updateSkills(ctx context.Context, keeper *skillsource.Keeper) {
	outcomes, err := keeper.Update(ctx)
	if err != nil {
		s.host.Notify("warning", err.Error())
	}
	if len(outcomes) == 0 {
		s.host.Notify("info", "No skills from GitHub yet: "+skillsUsage)
		return
	}
	for _, o := range outcomes {
		switch {
		case o.Err != nil:
			s.host.Notify("warning", o.Source.Where()+": "+o.Err.Error())
		case o.Changed:
			s.host.Notify("info", o.Source.Where()+" is now at "+short(o.State.Commit))
		default:
			s.host.Notify("info", o.Source.Where()+" is up to date at "+short(o.State.Commit))
		}
	}
}

func skillsSummary(installed []skillsource.Installed) string {
	if len(installed) == 0 {
		return "No skills from GitHub yet: " + skillsUsage
	}
	lines := make([]string, 0, len(installed))
	for _, item := range installed {
		if !item.Fetched {
			lines = append(lines, item.Source.Where()+": not fetched yet")
			continue
		}
		used := item.Used()
		line := fmt.Sprintf("%s at %s: %s", item.Source.Where(), short(item.State.Commit), skillsource.Names(used))
		if len(used) < len(item.Skills) {
			line += fmt.Sprintf(" (%d of %d)", len(used), len(item.Skills))
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func short(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}
