package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/github"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/skillsource"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/cli"
)

const skillsUsage = `skills commands:
  endmin-cli skills ls [--agent-dir <path>]
  endmin-cli skills add [--agent-dir <path>] [--all | --skill <name>...] <GitHub URL>
  endmin-cli skills rm [--agent-dir <path>] <GitHub URL>
  endmin-cli skills update [--agent-dir <path>]

add installs the skills of a GitHub repository, https://github.com/<owner>/<repo>, or of one
folder of it, https://github.com/<owner>/<repo>/tree/<ref>/<folder>; owner/repo is short for the
first. Every skill in it is found, however the repository arranges them; when there are several,
add asks which to use, or takes the ones --skill names, or all of them with --all or without a
terminal. All of them includes those the repository adds later. Running add again for the same
URL picks again. The URL is kept in the skills.sources setting, so the skills come along with the
settings, and the daemon keeps them up to date with their branch. Private repositories need GitHub
sign-in (endmin-cli setup).`

func runSkills(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(skillsUsage)
	}
	name, rest := args[0], args[1:]
	switch name {
	case "help", "-h", "--help":
		return errors.New(skillsUsage)
	case "ls", "list", "add", "install", "rm", "remove", "uninstall", "update":
	default:
		return fmt.Errorf("skills: unknown subcommand %q\n%s", name, skillsUsage)
	}
	flags, agentDir := cli.Flags("skills " + name)
	all := flags.Bool("all", false, "add: use every skill of the repository, also those it adds later")
	var picks multiFlag
	flags.Var(&picks, "skill", "add: a skill to use; repeat it for more")
	if err := flags.Parse(rest); err != nil {
		return err
	}
	dir, err := cli.AgentDir(*agentDir)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return cli.WithStore(dir, func(store *settings.Store) error {
		keeper := newSkillKeeper(dir, store, &github.GitHub{Store: store})
		switch name {
		case "ls", "list":
			return printSkills(stdout, keeper.List())
		case "add", "install":
			if flags.NArg() != 1 {
				return errors.New("skills add: give one GitHub URL")
			}
			src, err := skillsource.Parse(flags.Arg(0))
			if err != nil {
				return err
			}
			src.Skills = append(src.Skills, picks...)
			if _, err := fmt.Fprintln(stdout, "fetching", src.Where(), "…"); err != nil {
				return err
			}
			item, err := keeper.Fetch(ctx, src.String())
			if err != nil {
				return err
			}
			if !*all && len(item.Source.Skills) == 0 && len(item.Skills) > 1 {
				if file, ok := stdin.(*os.File); ok && isTTY(file) && isTTY(os.Stdout) {
					chosen, err := askSkills(stdin, stdout, item)
					if err != nil {
						return errors.Join(err, keeper.Discard(item.Source))
					}
					item.Source.Skills = chosen
				}
			}
			if *all {
				item.Source.Skills = nil
			}
			if err := keeper.Save(item.Source); err != nil {
				return err
			}
			return printSkills(stdout, []skillsource.Installed{item})
		case "rm", "remove", "uninstall":
			if flags.NArg() != 1 {
				return errors.New("skills rm: give the URL to remove")
			}
			src, err := keeper.Remove(flags.Arg(0))
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(stdout, "removed", src)
			return err
		}
		outcomes, err := keeper.Update(ctx)
		failed := []error{err}
		for _, o := range outcomes {
			state := "up to date"
			switch {
			case o.Err != nil:
				failed = append(failed, fmt.Errorf("%s: %w", o.Source, o.Err))
				continue
			case o.Changed:
				state = "updated"
			}
			if _, err := fmt.Fprintf(stdout, "%s\t%s\t%s\n", o.Source, shortCommit(o.State.Commit), state); err != nil {
				return err
			}
		}
		return errors.Join(failed...)
	})
}

// newSkillKeeper keeps the skills installed from GitHub, signed in as the
// user when they are.
func newSkillKeeper(agentDir string, store *settings.Store, gh *github.GitHub) *skillsource.Keeper {
	return &skillsource.Keeper{
		Fetcher:  skillsource.Fetcher{AgentDir: agentDir, Token: gh.Token},
		Settings: store,
	}
}

func printSkills(stdout io.Writer, installed []skillsource.Installed) error {
	if len(installed) == 0 {
		_, err := fmt.Fprintln(stdout, "no skills from GitHub; endmin-cli skills add <GitHub URL> adds some")
		return err
	}
	for _, item := range installed {
		if !item.Fetched {
			if _, err := fmt.Fprintf(stdout, "%s\tnot fetched yet\n", item.Source.Where()); err != nil {
				return err
			}
			continue
		}
		used := item.Used()
		names := skillsource.Names(used)
		if len(used) < len(item.Skills) {
			names += fmt.Sprintf(" (%d of %d)", len(used), len(item.Skills))
		}
		if _, err := fmt.Fprintf(stdout, "%s\t%s\t%s\n", item.Source.Where(), shortCommit(item.State.Commit), names); err != nil {
			return err
		}
	}
	return nil
}

func shortCommit(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

func (m *multiFlag) Set(value string) error {
	for _, name := range strings.Split(value, ",") {
		if name = strings.TrimSpace(name); name != "" {
			*m = append(*m, name)
		}
	}
	return nil
}

// askSkills lists the skills of item by folder and reads which to use:
// numbers, ranges such as 3-7, names, folder names or all. None picked is
// all of them, also those added later.
func askSkills(stdin io.Reader, stdout io.Writer, item skillsource.Installed) ([]string, error) {
	var groups []string
	members := map[string][]string{}
	for _, s := range item.Skills {
		g := item.Group(s)
		if _, ok := members[g]; !ok {
			groups = append(groups, g)
		}
		members[g] = append(members[g], s.Name)
	}
	list := fmt.Appendf(nil, "%s has %d skills:\n", item.Source.Where(), len(item.Skills))
	descs := map[string]string{}
	for _, s := range item.Skills {
		descs[s.Name] = s.Description
	}
	// Numbered as listed, folder by folder.
	var order []string
	for _, g := range groups {
		if len(groups) > 1 {
			list = fmt.Appendf(list, "\n%s (%d)\n", cmp.Or(g, "top folder"), len(members[g]))
		}
		for _, name := range members[g] {
			order = append(order, name)
			desc := descs[name]
			if runes := []rune(desc); len(runes) > 70 {
				desc = string(runes[:69]) + "…"
			}
			list = fmt.Appendf(list, "  %3d  %s  %s\n", len(order), name, desc)
		}
	}
	hint := "numbers or ranges such as 1,4-9, names"
	if len(groups) > 1 {
		hint += ", folder names"
	}
	list = fmt.Appendf(list, "\nWhich to use? %s, or Enter for all (also those added later): ", hint)
	if _, err := stdout.Write(list); err != nil {
		return nil, err
	}
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	chosen := map[string]bool{}
	for _, token := range strings.FieldsFunc(line, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r' }) {
		if strings.EqualFold(token, "all") {
			return nil, nil
		}
		if names, ok := members[token]; ok && token != "" {
			for _, name := range names {
				chosen[name] = true
			}
			continue
		}
		if _, ok := descs[token]; ok {
			chosen[token] = true
			continue
		}
		from, to, ranged := strings.Cut(token, "-")
		lo, errLo := strconv.Atoi(from)
		hi, errHi := strconv.Atoi(to)
		if !ranged {
			hi, errHi = lo, errLo
		}
		if errLo != nil || errHi != nil || lo < 1 || hi > len(order) || lo > hi {
			return nil, fmt.Errorf("%q is no skill, folder or number from 1 to %d", token, len(order))
		}
		for n := lo; n <= hi; n++ {
			chosen[order[n-1]] = true
		}
	}
	var out []string
	for _, name := range order {
		if chosen[name] {
			out = append(out, name)
		}
	}
	return out, nil
}
