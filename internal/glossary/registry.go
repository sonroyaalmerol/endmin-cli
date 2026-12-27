package glossary

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

// File is where a project keeps its glossary.
const File = "glossary.toml"

const header = "# The terms of this project. endmin keeps this file; the names in the code follow it.\n\n"

// Term is one concept and what it is called.
type Term struct {
	// ID never changes, whatever the term is called.
	ID         string   `toml:"id"`
	Canonical  string   `toml:"canonical"`
	Definition string   `toml:"definition,omitempty"`
	Aliases    []string `toml:"aliases,omitempty"` // names it must not have
	Scope      []string `toml:"scope,omitempty"`   // globs of the files it holds for; none for all
}

// Glossary is the terms of a project.
type Glossary struct {
	Terms []Term `toml:"term"`
}

var (
	// ErrTaken says a name belongs to another term already.
	ErrTaken = errors.New("glossary: the name is taken")
	// ErrNoTerm says the glossary has no such term.
	ErrNoTerm = errors.New("glossary: no such term")
)

// Root is the folder of the project that dir is in: the nearest one with a
// glossary, or with the repository, or dir itself.
func Root(dir string) string {
	for _, mark := range []string{File, ".git"} {
		for at := dir; ; {
			if _, err := os.Stat(filepath.Join(at, mark)); err == nil {
				return at
			}
			up := filepath.Dir(at)
			if up == at {
				break
			}
			at = up
		}
	}
	return dir
}

// Load reads the glossary of the project at root; one without any has no
// terms.
func Load(root string) (*Glossary, error) {
	raw, err := os.ReadFile(filepath.Join(root, File))
	if errors.Is(err, fs.ErrNotExist) {
		return &Glossary{}, nil
	}
	if err != nil {
		return nil, err
	}
	g := &Glossary{}
	if err := toml.Unmarshal(raw, g); err != nil {
		return nil, fmt.Errorf("%s: %w", File, err)
	}
	return g, g.check()
}

func Hash(root string) (string, error) {
	if _, err := os.Stat(filepath.Join(root, File)); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	g, err := Load(root)
	if err != nil {
		return "", err
	}
	raw, err := g.Bytes()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// Bytes is the glossary as its file holds it.
func (g *Glossary) Bytes() ([]byte, error) {
	if err := g.check(); err != nil {
		return nil, err
	}
	slices.SortFunc(g.Terms, func(a, b Term) int { return strings.Compare(a.ID, b.ID) })
	out := bytes.NewBufferString(header)
	encoder := toml.NewEncoder(out)
	encoder.Indent = ""
	err := encoder.Encode(g)
	return out.Bytes(), err
}

// Save writes the glossary of the project at root.
func (g *Glossary) Save(root string) error {
	raw, err := g.Bytes()
	if err != nil {
		return err
	}
	return fileio.WriteAtomic(filepath.Join(root, File), raw, 0o644)
}

// check says whether two terms share a name.
func (g *Glossary) check() error {
	owner := map[string]string{}
	ids := map[string]bool{}
	for _, t := range g.Terms {
		if t.ID == "" || ids[t.ID] || len(Words(t.Canonical)) == 0 {
			return fmt.Errorf("glossary: the term %q needs an id of its own and a canonical name", t.Canonical)
		}
		ids[t.ID] = true
		for _, name := range append([]string{t.Canonical}, t.Aliases...) {
			key := Key(name)
			if other, taken := owner[key]; taken {
				return fmt.Errorf("%w: %q is a name of %s and of %s", ErrTaken, name, other, t.ID)
			}
			owner[key] = t.ID
		}
		for _, glob := range t.Scope {
			if _, err := path.Match(strings.ReplaceAll(glob, "**", "*"), ""); err != nil {
				return fmt.Errorf("glossary: the scope %q of %s: %w", glob, t.ID, err)
			}
		}
	}
	return nil
}

// Find is the term with a name: its id, its canonical name or an alias.
func (g *Glossary) Find(name string) (*Term, bool) {
	key := Key(name)
	for i := range g.Terms {
		t := &g.Terms[i]
		if t.ID == name || Key(t.Canonical) == key || slices.ContainsFunc(t.Aliases, func(a string) bool { return Key(a) == key }) {
			return t, true
		}
	}
	return nil, false
}

// Define adds a term.
func (g *Glossary) Define(t Term) (*Term, error) {
	t.Canonical = strings.Join(strings.Fields(t.Canonical), " ")
	if t.ID == "" {
		t.ID = strings.ReplaceAll(Key(t.Canonical), " ", "-")
	}
	next := &Glossary{Terms: append(slices.Clone(g.Terms), t)}
	if err := next.check(); err != nil {
		return nil, err
	}
	g.Terms = next.Terms
	return &g.Terms[len(g.Terms)-1], nil
}

// Rename gives a term another canonical name; the old one becomes an alias.
func (g *Glossary) Rename(t *Term, to string) error {
	if other, taken := g.Find(to); taken && other != t {
		return fmt.Errorf("%w: %q belongs to %s; merge the two instead", ErrTaken, to, other.ID)
	}
	old := t.Canonical
	t.Aliases = slices.DeleteFunc(t.Aliases, func(a string) bool { return Key(a) == Key(to) })
	if Key(old) != Key(to) {
		t.Aliases = append(t.Aliases, old)
	}
	t.Canonical = strings.Join(strings.Fields(to), " ")
	return g.check()
}

// Merge folds retired into survivor, with all its names.
func (g *Glossary) Merge(survivor, retired string) error {
	into, ok := g.Find(survivor)
	if !ok {
		return fmt.Errorf("%w: %q", ErrNoTerm, survivor)
	}
	from, ok := g.Find(retired)
	if !ok || from == into {
		return fmt.Errorf("%w: %q", ErrNoTerm, retired)
	}
	into.Aliases = append(append(into.Aliases, from.Canonical), from.Aliases...)
	id := from.ID
	g.Terms = slices.DeleteFunc(g.Terms, func(t Term) bool { return t.ID == id })
	return g.check()
}

// InScope says whether a term holds for a file, named from the root with
// slashes.
func (t *Term) InScope(file string) bool { return InScope(t.Scope, file) }

// InScope says whether one of globs holds for file; without any, all do.
func InScope(globs []string, file string) bool {
	return len(globs) == 0 || slices.ContainsFunc(globs, func(glob string) bool { return matchPath(glob, file) })
}

// matchPath matches a path to a glob in which ** is any number of folders. A
// folder holds for all in it.
func matchPath(glob, file string) bool {
	glob = strings.Trim(strings.TrimPrefix(glob, "./"), "/")
	var match func(pattern, parts []string) bool
	match = func(pattern, parts []string) bool {
		if len(pattern) == 0 {
			return true // a folder, or the file itself
		}
		if pattern[0] == "**" {
			for i := 0; i <= len(parts); i++ {
				if match(pattern[1:], parts[i:]) {
					return true
				}
			}
			return false
		}
		if len(parts) == 0 {
			return false
		}
		ok, err := path.Match(pattern[0], parts[0])
		return err == nil && ok && match(pattern[1:], parts[1:])
	}
	return match(strings.Split(glob, "/"), strings.Split(file, "/"))
}
