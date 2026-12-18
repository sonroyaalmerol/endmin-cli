// Package skillsource keeps copies of skills that live on GitHub: whole
// repositories, or folders of them, that the user listed in skills.sources.
// The setting is the record, so the skills go wherever the settings go, and
// each copy follows its branch as it moves.
package skillsource

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Source is a repository on GitHub, or a folder of it at a ref.
type Source struct {
	Owner, Repo string
	// Rest is what follows tree/ in the URL: the ref and then the folder,
	// which only GitHub can tell apart when the ref holds a slash.
	Rest string
	// Skills, when set, are the only skills of it that are used, as
	// ?skill=a&skill=b in the URL; none uses every one, also those added
	// later. No comma, which list settings split on.
	Skills []string
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// ErrNotGitHub is a source that names no repository on GitHub.
var ErrNotGitHub = errors.New("not a GitHub repository: give https://github.com/<owner>/<repo>, optionally with /tree/<ref>/<folder>")

// Parse reads a GitHub URL: https://github.com/owner/repo, with /tree/<ref>
// and a folder or /blob/<ref>/<folder>/SKILL.md, or owner/repo for short.
func Parse(raw string) (Source, error) {
	text := strings.TrimSpace(raw)
	if i := strings.IndexByte(text, '#'); i >= 0 {
		text = text[:i]
	}
	var picks []string
	if i := strings.IndexByte(text, '?'); i >= 0 {
		query, err := url.ParseQuery(text[i+1:])
		if err != nil {
			return Source{}, fmt.Errorf("%w: %w", ErrNotGitHub, err)
		}
		for _, name := range query["skill"] {
			if name = strings.TrimSpace(name); name != "" && !slices.Contains(picks, name) {
				picks = append(picks, name)
			}
		}
		text = text[:i]
	}
	text = strings.TrimPrefix(strings.TrimPrefix(text, "https://"), "http://")
	text = strings.TrimPrefix(text, "www.")
	if rest, ok := strings.CutPrefix(text, "github.com/"); ok {
		text = rest
	} else if strings.Count(text, "/") != 1 {
		return Source{}, ErrNotGitHub
	}
	parts := strings.Split(strings.Trim(text, "/"), "/")
	if len(parts) < 2 {
		return Source{}, ErrNotGitHub
	}
	src := Source{Owner: parts[0], Repo: strings.TrimSuffix(parts[1], ".git"), Skills: picks}
	if !nameRe.MatchString(src.Owner) || !nameRe.MatchString(src.Repo) || src.Repo == "." || src.Repo == ".." {
		return Source{}, ErrNotGitHub
	}
	if len(parts) == 2 {
		return src, nil
	}
	if len(parts) < 4 || parts[2] != "tree" && parts[2] != "blob" {
		return Source{}, fmt.Errorf("%w; %q is neither tree nor blob", ErrNotGitHub, parts[2])
	}
	rest := parts[3:]
	if parts[2] == "blob" {
		if !strings.EqualFold(rest[len(rest)-1], "SKILL.md") || len(rest) < 2 {
			return Source{}, errors.New("a file link must point to a SKILL.md; for a folder give its /tree/ link")
		}
		rest = rest[:len(rest)-1]
	}
	for _, part := range rest {
		if part == "" || part == "." || part == ".." {
			return Source{}, fmt.Errorf("%w; the path %q is not plain", ErrNotGitHub, strings.Join(rest, "/"))
		}
	}
	src.Rest = strings.Join(rest, "/")
	return src, nil
}

// String is the source's URL, as the setting keeps it.
func (s Source) String() string {
	out := "https://github.com/" + s.Owner + "/" + s.Repo
	if s.Rest != "" {
		out += "/tree/" + s.Rest
	}
	for i, name := range s.Skills {
		out += string("?&"[min(i, 1)]) + "skill=" + url.QueryEscape(name)
	}
	return out
}

// Where is the source without the skills picked of it.
func (s Source) Where() string {
	s.Skills = nil
	return s.String()
}

// Same says s and o are the same repository or folder, whichever skills
// each picks; GitHub ignores the case of names.
func (s Source) Same(o Source) bool {
	return strings.EqualFold(s.Owner, o.Owner) && strings.EqualFold(s.Repo, o.Repo) && s.Rest == o.Rest
}

func (s Source) key() string {
	return strings.ToLower(s.Owner+"/"+s.Repo) + "/" + s.Rest
}

// Dir is where the copy of s is kept under the agent directory.
func (s Source) Dir(agentDir string) string {
	sum := sha256.Sum256([]byte(s.key()))
	return filepath.Join(agentDir, dirName, strings.ToLower(s.Owner)+"-"+strings.ToLower(s.Repo)+"-"+hex.EncodeToString(sum[:4]))
}

// SkillsDir is the folder of the copy that holds the skills.
func (s Source) SkillsDir(agentDir string) string {
	return filepath.Join(s.Dir(agentDir), treeName)
}

// candidates are the ways Rest splits into a ref and a folder, the shortest
// ref first.
func (s Source) candidates() [][2]string {
	if s.Rest == "" {
		return [][2]string{{"", ""}}
	}
	parts := strings.Split(s.Rest, "/")
	out := make([][2]string, 0, len(parts))
	for i := 1; i <= len(parts); i++ {
		out = append(out, [2]string{strings.Join(parts[:i], "/"), strings.Join(parts[i:], "/")})
	}
	return out
}

func refPath(ref string) string {
	if ref == "" {
		return "HEAD"
	}
	return url.PathEscape(ref)
}
