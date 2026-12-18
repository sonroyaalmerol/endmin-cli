package skillsource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
)

// Setting is the setting that lists the sources.
const Setting = "skills.sources"

// Every is how often the copies are brought up to date when nothing asks
// sooner. A check that finds nothing new costs GitHub one small answer.
const Every = 30 * time.Minute

// Settings is where the list of sources is kept.
type Settings interface {
	List(key string) ([]string, error)
	Set(key, raw string) error
}

// Keeper keeps the copies of the sources the settings list.
type Keeper struct {
	Fetcher
	Settings Settings

	mu sync.Mutex
}

// Installed is a source and what its copy holds.
type Installed struct {
	Source Source
	State  State
	// Fetched says the copy exists; Skills are every skill it holds, and
	// Root the folder that holds them.
	Fetched bool
	Skills  []guidance.Skill
	Root    string
}

// Group is the folder s belongs to in the source, such as a plugin or a
// category, with the folders named skills left out; empty for a skill at
// the top.
func (i Installed) Group(s guidance.Skill) string {
	// Skills are found under the root with its links and short names
	// resolved, such as RUNNER~1 on Windows.
	root := i.Root
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	rel, err := filepath.Rel(root, filepath.Dir(s.Dir))
	if err != nil {
		return ""
	}
	parts := slices.DeleteFunc(strings.Split(filepath.ToSlash(rel), "/"), func(p string) bool { return p == "skills" || p == "." })
	return strings.Join(parts, "/")
}

// Used are the skills of it that are used.
func (i Installed) Used() []guidance.Skill {
	if len(i.Source.Skills) == 0 {
		return i.Skills
	}
	return slices.DeleteFunc(slices.Clone(i.Skills), func(s guidance.Skill) bool { return !slices.Contains(i.Source.Skills, s.Name) })
}

// Sources are the sources the settings list; one that names no repository
// is left out.
func Sources(settings Settings) []Source {
	if settings == nil {
		return nil
	}
	raws, err := settings.List(Setting)
	if err != nil {
		return nil
	}
	var out []Source
	for _, raw := range raws {
		if src, err := Parse(raw); err == nil {
			out = append(out, src)
		}
	}
	return out
}

// Folders are the folders of skills of the sources raws names that were
// fetched, for guidance to look in.
func Folders(agentDir string, raws []string) []guidance.Folder {
	var out []guidance.Folder
	for _, raw := range raws {
		src, err := Parse(raw)
		if err != nil {
			continue
		}
		if dir := src.SkillsDir(agentDir); isDir(dir) {
			out = append(out, guidance.Folder{Dir: dir, Only: src.Skills})
		}
	}
	return out
}

func isDir(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

// List is every source with what its copy holds.
func (k *Keeper) List() []Installed {
	var out []Installed
	for _, src := range Sources(k.Settings) {
		item := Installed{Source: src}
		item.State, item.Fetched = ReadState(k.AgentDir, src)
		if item.Fetched {
			item.Root = src.SkillsDir(k.AgentDir)
			item.Skills = guidance.Discover(item.Root)
		}
		out = append(out, item)
	}
	return out
}

// Fetch brings a copy of the source raw names, listed or not, and finds
// its skills, so the user can pick of them before it is saved.
func (k *Keeper) Fetch(ctx context.Context, raw string) (Installed, error) {
	src, err := Parse(raw)
	if err != nil {
		return Installed{}, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	st, _, err := k.Sync(ctx, src)
	if err != nil {
		return Installed{}, err
	}
	root := src.SkillsDir(k.AgentDir)
	item := Installed{Source: src, State: st, Fetched: true, Skills: guidance.Discover(root), Root: root}
	if len(item.Skills) == 0 {
		return Installed{}, errors.Join(fmt.Errorf("%s holds no skill: no folder with a SKILL.md", src.Where()), k.discard(src))
	}
	var missing []string
	for _, name := range src.Skills {
		if !slices.ContainsFunc(item.Skills, func(s guidance.Skill) bool { return s.Name == name }) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return Installed{}, fmt.Errorf("%s has no skill %s; it has %s", src.Where(), strings.Join(missing, ", "), Names(item.Skills))
	}
	return item, nil
}

// Names are the names of skills, for a person to read.
func Names(skills []guidance.Skill) string {
	names := make([]string, len(skills))
	for i, s := range skills {
		names[i] = s.Name
	}
	return strings.Join(names, ", ")
}

// Add fetches the source raw names and lists it.
func (k *Keeper) Add(ctx context.Context, raw string) (Installed, error) {
	item, err := k.Fetch(ctx, raw)
	if err != nil {
		return Installed{}, err
	}
	return item, k.Save(item.Source)
}

// Save lists src, in place of the same repository or folder when it is
// listed already, which changes the skills picked of it.
func (k *Keeper) Save(src Source) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	raws, err := k.Settings.List(Setting)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(raws, func(r string) bool { other, err := Parse(r); return err == nil && other.Same(src) })
	if at < 0 {
		raws = append(raws, src.String())
	} else {
		raws[at] = src.String()
	}
	return k.save(raws)
}

// Discard deletes the copy of a source that was fetched but not listed.
func (k *Keeper) Discard(src Source) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.discard(src)
}

func (k *Keeper) discard(src Source) error {
	if slices.ContainsFunc(Sources(k.Settings), src.Same) {
		return nil
	}
	return os.RemoveAll(src.Dir(k.AgentDir))
}

// Remove takes the source raw names off the list and deletes its copy.
func (k *Keeper) Remove(raw string) (Source, error) {
	src, err := Parse(raw)
	if err != nil {
		return Source{}, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	raws, err := k.Settings.List(Setting)
	if err != nil {
		return Source{}, err
	}
	kept := slices.DeleteFunc(slices.Clone(raws), func(r string) bool { other, err := Parse(r); return err == nil && other.Same(src) })
	if len(kept) == len(raws) {
		return Source{}, fmt.Errorf("%s is not among the skill sources", src.Where())
	}
	if err := k.save(kept); err != nil {
		return Source{}, err
	}
	return src, os.RemoveAll(src.Dir(k.AgentDir))
}

func (k *Keeper) save(raws []string) error {
	data, err := json.Marshal(raws)
	if err != nil {
		return err
	}
	return k.Settings.Set(Setting, string(data))
}

// Outcome is what one update of a source came to.
type Outcome struct {
	Source  Source
	State   State
	Changed bool
	Err     error
}

// Update brings every listed source up to date and deletes the copies of
// sources no longer listed; the error is of that deletion.
func (k *Keeper) Update(ctx context.Context) ([]Outcome, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	sources := Sources(k.Settings)
	var out []Outcome
	for _, src := range sources {
		st, changed, err := k.Sync(ctx, src)
		out = append(out, Outcome{Source: src, State: st, Changed: changed, Err: err})
	}
	if err := k.prune(sources); err != nil {
		return out, fmt.Errorf("delete the copies of removed sources: %w", err)
	}
	return out, nil
}

func (k *Keeper) prune(sources []Source) error {
	entries, err := os.ReadDir(filepath.Join(k.AgentDir, dirName))
	if err != nil {
		return nil
	}
	keep := map[string]bool{}
	for _, src := range sources {
		keep[filepath.Base(src.Dir(k.AgentDir))] = true
	}
	var errs []error
	for _, entry := range entries {
		if !keep[entry.Name()] {
			errs = append(errs, os.RemoveAll(filepath.Join(k.AgentDir, dirName, entry.Name())))
		}
	}
	return errors.Join(errs...)
}

// Keep updates the sources now, every Every and on every nudge, until ctx
// ends.
func (k *Keeper) Keep(ctx context.Context, nudge <-chan struct{}, logger *slog.Logger) {
	for {
		outcomes, err := k.Update(ctx)
		if err != nil {
			logger.Warn("update skills", "error", err)
		}
		for _, outcome := range outcomes {
			switch {
			case outcome.Err != nil && ctx.Err() == nil:
				logger.Warn("update skills", "source", outcome.Source.String(), "error", outcome.Err)
			case outcome.Changed:
				logger.Info("updated skills", "source", outcome.Source.String(), "commit", outcome.State.Commit)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-nudge:
		case <-time.After(Every):
		}
	}
}
