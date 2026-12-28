package plumb

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// validRef says whether name may be a branch, by the rules of git
// check-ref-format.
func validRef(name string) bool {
	if name == "" || name == "@" || strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock") {
		return false
	}
	if strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.Contains(name, "//") || strings.ContainsAny(name, " ~^:?*[\\\x7f") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	for _, r := range name {
		if r < 0x20 {
			return false
		}
	}
	return true
}

func zero(id string) bool { return id != "" && strings.Trim(id, "0") == "" }

// setRef sets a ref, or with an empty value deletes it, when it holds old:
// "" checks nothing, all zeros that it is not there.
func (p *plumb) setRef(name, value, old string) error {
	ref := plumbing.ReferenceName(name)
	current, err := p.refs.Reference(ref)
	switch {
	case zero(old) && err == nil:
		return fmt.Errorf("%s exists already", name)
	case old != "" && !zero(old):
		want, rerr := p.resolve(old)
		if err != nil || rerr != nil || current.Hash() != want {
			return fmt.Errorf("%s is not at %s", name, old)
		}
	}
	if value == "" || zero(value) {
		return p.refs.RemoveReference(ref)
	}
	hash, err := p.resolve(value)
	if err != nil {
		return err
	}
	return p.refs.SetReference(plumbing.NewHashReference(ref, hash))
}

func (p *plumb) updateRef(args []string) error {
	var rest []string
	stdin, del := false, false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--stdin":
			stdin = true
		case "-d":
			del = true
		case "-m":
			i++
		default:
			rest = append(rest, args[i])
		}
	}
	if stdin {
		for _, line := range p.lines() {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			var err error
			switch fields[0] {
			case "update":
				old := ""
				if len(fields) > 3 {
					old = fields[3]
				}
				err = p.setRef(fields[1], fields[2], old)
			case "create":
				err = p.setRef(fields[1], fields[2], strings.Repeat("0", 40))
			case "delete":
				old := ""
				if len(fields) > 2 {
					old = fields[2]
				}
				err = p.setRef(fields[1], "", old)
			default:
				err = fmt.Errorf("unknown update-ref command %q", fields[0])
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	switch {
	case del && len(rest) >= 1:
		old := ""
		if len(rest) > 1 {
			old = rest[1]
		}
		return p.setRef(rest[0], "", old)
	case len(rest) >= 2:
		old := ""
		if len(rest) > 2 {
			old = rest[2]
		}
		return p.setRef(rest[0], rest[1], old)
	}
	return fmt.Errorf("%w: update-ref %v", errPlumbUnknown, args)
}

func (p *plumb) commit(hash plumbing.Hash) (*object.Commit, error) {
	return object.GetCommit(p.objects, hash)
}

// reaches says whether the history of from has commit in it.
func (p *plumb) reaches(from, commit plumbing.Hash) bool {
	seen := map[plumbing.Hash]bool{}
	queue := []plumbing.Hash{from}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		if at == commit {
			return true
		}
		if seen[at] {
			continue
		}
		seen[at] = true
		c, err := p.commit(at)
		if err != nil {
			continue
		}
		queue = append(queue, c.ParentHashes...)
	}
	return false
}

func (p *plumb) forEachRef(args []string) ([]byte, error) {
	format, count, descending := "%(objectname) %(objecttype)\t%(refname)", -1, false
	var contains plumbing.Hash
	var patterns []string
	for _, arg := range args {
		switch {
		case strings.HasPrefix(arg, "--format="):
			format = strings.TrimPrefix(arg, "--format=")
		case strings.HasPrefix(arg, "--count="):
			n, err := strconv.Atoi(strings.TrimPrefix(arg, "--count="))
			if err != nil {
				return nil, err
			}
			count = n
		case arg == "--sort=-refname":
			descending = true
		case strings.HasPrefix(arg, "--sort="):
		case strings.HasPrefix(arg, "--contains="):
			hash, err := p.resolve(strings.TrimPrefix(arg, "--contains="))
			if err != nil {
				return nil, err
			}
			contains = hash
		default:
			patterns = append(patterns, arg)
		}
	}
	iter, err := p.refs.IterReferences()
	if err != nil {
		return nil, err
	}
	var refs []*plumbing.Reference
	err = iter.ForEach(func(r *plumbing.Reference) error {
		if r.Type() != plumbing.HashReference {
			return nil
		}
		name := r.Name().String()
		if len(patterns) > 0 && !slices.ContainsFunc(patterns, func(pattern string) bool {
			return name == pattern || strings.HasPrefix(name, strings.TrimSuffix(pattern, "/")+"/")
		}) {
			return nil
		}
		if !contains.IsZero() && !p.reaches(r.Hash(), contains) {
			return nil
		}
		refs = append(refs, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(refs, func(i, j int) bool {
		if descending {
			return refs[i].Name() > refs[j].Name()
		}
		return refs[i].Name() < refs[j].Name()
	})
	if count >= 0 && len(refs) > count {
		refs = refs[:count]
	}
	var out base.TextBuffer
	for _, r := range refs {
		line, err := p.formatRef(format, r)
		if err != nil {
			return nil, err
		}
		out.Add(line, "\n")
	}
	return []byte(out.String()), nil
}

func (p *plumb) formatRef(format string, r *plumbing.Reference) (string, error) {
	var c *object.Commit
	commit := func() (*object.Commit, error) {
		if c == nil {
			var err error
			c, err = p.commit(r.Hash())
			return c, err
		}
		return c, nil
	}
	var b base.TextBuffer
	for len(format) > 0 {
		start := strings.Index(format, "%")
		if start < 0 {
			b.Add(format)
			break
		}
		b.Add(format[:start])
		format = format[start:]
		if strings.HasPrefix(format, "%00") {
			b.Add("\x00")
			format = format[3:]
			continue
		}
		end := strings.Index(format, ")")
		if !strings.HasPrefix(format, "%(") || end < 0 {
			b.Add("%")
			format = format[1:]
			continue
		}
		atom := format[2:end]
		format = format[end+1:]
		switch atom {
		case "refname":
			b.Add(r.Name().String())
		case "refname:short":
			b.Add(r.Name().Short())
		case "objectname":
			b.Add(r.Hash().String())
		case "tree", "parent", "contents":
			c, err := commit()
			if err != nil {
				return "", err
			}
			switch atom {
			case "tree":
				b.Add(c.TreeHash.String())
			case "parent":
				for i, parent := range c.ParentHashes {
					if i > 0 {
						b.Add(" ")
					}
					b.Add(parent.String())
				}
			default:
				b.Add(c.Message)
			}
		default:
			return "", fmt.Errorf("%w: for-each-ref %%(%s)", errPlumbUnknown, atom)
		}
	}
	return b.String(), nil
}

func (p *plumb) mergeBase(args []string) error {
	_, rest := split(args)
	if len(rest) != 2 || !slices.Contains(args, "--is-ancestor") {
		return fmt.Errorf("%w: merge-base %v", errPlumbUnknown, args)
	}
	old, err := p.resolve(rest[0])
	if err != nil {
		return err
	}
	recent, err := p.resolve(rest[1])
	if err != nil {
		return err
	}
	if !p.reaches(recent, old) {
		return errors.New("not an ancestor")
	}
	return nil
}

func (p *plumb) log(args []string) ([]byte, error) {
	flags, rest := split(args)
	if flags["--format"] != "%h %s" || len(rest) != 1 {
		return nil, fmt.Errorf("%w: log %v", errPlumbUnknown, args)
	}
	stop := map[plumbing.Hash]bool{}
	tip := rest[0]
	if from, to, ok := strings.Cut(tip, ".."); ok {
		tip = to
		hash, err := p.resolve(from)
		if err != nil {
			return nil, err
		}
		queue := []plumbing.Hash{hash}
		for len(queue) > 0 {
			at := queue[0]
			queue = queue[1:]
			if stop[at] {
				continue
			}
			stop[at] = true
			if c, err := p.commit(at); err == nil {
				queue = append(queue, c.ParentHashes...)
			}
		}
	}
	hash, err := p.resolve(tip)
	if err != nil {
		return nil, err
	}
	var out base.TextBuffer
	seen := map[plumbing.Hash]bool{}
	queue := []plumbing.Hash{hash}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		if stop[at] || seen[at] {
			continue
		}
		seen[at] = true
		c, err := p.commit(at)
		if err != nil {
			return nil, err
		}
		subject, _, _ := strings.Cut(c.Message, "\n")
		out.Addf("%s %s\n", c.Hash.String()[:7], subject)
		queue = append(queue, c.ParentHashes...)
	}
	return []byte(out.String()), nil
}

func (p *plumb) ident(args []string) ([]byte, error) {
	if len(args) != 1 || args[0] != "GIT_AUTHOR_IDENT" {
		return nil, fmt.Errorf("%w: var %v", errPlumbUnknown, args)
	}
	sig, err := p.signature("AUTHOR")
	if err != nil {
		return nil, err
	}
	return []byte(fmt.Sprintf("%s <%s> %d %s\n", sig.Name, sig.Email, sig.When.Unix(), sig.When.Format("-0700"))), nil
}
