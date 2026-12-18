package skillsource

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
)

const (
	c1 = "1111111111111111111111111111111111111111"
	c2 = "2222222222222222222222222222222222222222"
)

func TestParse(t *testing.T) {
	cases := []struct {
		raw, want string
		skills    []string
	}{
		{raw: "https://github.com/obra/superpowers", want: "https://github.com/obra/superpowers"},
		{raw: "github.com/obra/superpowers.git/", want: "https://github.com/obra/superpowers"},
		{raw: "mattpocock/skills", want: "https://github.com/mattpocock/skills"},
		{raw: "https://github.com/cursor/plugins/tree/main/pstack", want: "https://github.com/cursor/plugins/tree/main/pstack"},
		{raw: "https://github.com/o/r/blob/main/skills/pdf/SKILL.md", want: "https://github.com/o/r/tree/main/skills/pdf"},
		{raw: "https://github.com/o/r?skill=pdf&skill=docx#readme", want: "https://github.com/o/r?skill=pdf&skill=docx", skills: []string{"pdf", "docx"}},
	}
	for _, c := range cases {
		src, err := Parse(c.raw)
		if err != nil {
			t.Fatalf("Parse(%q): %v", c.raw, err)
		}
		if src.String() != c.want || !slices.Equal(src.Skills, c.skills) {
			t.Errorf("Parse(%q) = %q %v, want %q %v", c.raw, src, src.Skills, c.want, c.skills)
		}
		again, err := Parse(src.String())
		if err != nil || again.String() != src.String() {
			t.Errorf("Parse(%q) again = %q, %v", src, again, err)
		}
	}
	for _, raw := range []string{"", "obra", "https://gitlab.com/o/r", "https://github.com/o/r/issues/3", "https://github.com/o/r/tree/main/../x", "https://github.com/o/r/blob/main/README.md"} {
		if _, err := Parse(raw); err == nil {
			t.Errorf("Parse(%q) took it", raw)
		}
	}
}

func TestSameIgnoresPicksAndCase(t *testing.T) {
	a, _ := Parse("https://github.com/Obra/Superpowers?skill=x")
	b, _ := Parse("obra/superpowers")
	if !a.Same(b) || a.Dir("/d") != b.Dir("/d") {
		t.Fatalf("%s and %s should be the same source in the same folder", a, b)
	}
}

// fakeGitHub serves one repository whose branches point at commits, each a
// set of files.
type fakeGitHub struct {
	branches map[string]string
	commits  map[string]map[string]string
	heads    atomic.Int32
	tarballs atomic.Int32
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.EscapedPath()
	switch {
	case strings.HasPrefix(path, "/repos/o/r/commits/"):
		f.heads.Add(1)
		ref := strings.ReplaceAll(strings.TrimPrefix(path, "/repos/o/r/commits/"), "%2F", "/")
		if ref == "HEAD" {
			ref = "main"
		}
		sha, ok := f.branches[ref]
		if !ok {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "No commit found"})
			return
		}
		if r.Header.Get("If-None-Match") == `"`+sha+`"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"`+sha+`"`)
		_, _ = w.Write([]byte(sha))
	case strings.HasPrefix(path, "/repos/o/r/tarball/"):
		f.tarballs.Add(1)
		files, ok := f.commits[strings.TrimPrefix(path, "/repos/o/r/tarball/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(tarball(files))
	default:
		http.NotFound(w, r)
	}
}

func tarball(files map[string]string) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		body := files[name]
		if body == "->" {
			_ = tw.WriteHeader(&tar.Header{Name: "o-r-abc/" + name, Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
			continue
		}
		_ = tw.WriteHeader(&tar.Header{Name: "o-r-abc/" + name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = zw.Close()
	return buf.Bytes()
}

func skill(name string) string {
	return "---\nname: " + name + "\ndescription: does " + name + "\n---\nbody\n"
}

type memSettings struct{ values map[string]string }

func (m *memSettings) List(key string) ([]string, error) {
	var out []string
	if raw := m.values[key]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (m *memSettings) Set(key, raw string) error {
	m.values[key] = raw
	return nil
}

func newKeeper(t *testing.T, gh *fakeGitHub) (*Keeper, *memSettings) {
	t.Helper()
	server := httptest.NewServer(gh)
	t.Cleanup(server.Close)
	settings := &memSettings{values: map[string]string{}}
	return &Keeper{Fetcher: Fetcher{AgentDir: t.TempDir(), API: server.URL}, Settings: settings}, settings
}

func names(skills []guidance.Skill) []string {
	out := make([]string, len(skills))
	for i, s := range skills {
		out[i] = s.Name
	}
	return out
}

func TestAddFindsSkillsDeepInARepository(t *testing.T) {
	gh := &fakeGitHub{
		branches: map[string]string{"main": c1},
		commits: map[string]map[string]string{c1: {
			"README.md":                                       "hi",
			"skills/brainstorming/SKILL.md":                   skill("brainstorming"),
			"skills/engineering/tdd/SKILL.md":                 skill("tdd"),
			"pstack/skills/architect/SKILL.md":                skill("architect"),
			"harness/pstack/claude/skills/architect/SKILL.md": skill("architect"),
			"evil/SKILL.md":                                   "->",
		}},
	}
	keeper, settings := newKeeper(t, gh)
	item, err := keeper.Add(context.Background(), "o/r")
	if err != nil {
		t.Fatal(err)
	}
	got := names(item.Skills)
	slices.Sort(got)
	if want := []string{"architect", "brainstorming", "tdd"}; !slices.Equal(got, want) {
		t.Fatalf("skills = %v, want %v", got, want)
	}
	for _, s := range item.Skills {
		if s.Name == "architect" && strings.Contains(s.Dir, "harness") {
			t.Errorf("architect came from the deeper copy %s", s.Dir)
		}
		if s.Name == "tdd" && item.Group(s) != "engineering" {
			t.Errorf("group of tdd = %q, want engineering", item.Group(s))
		}
	}
	if _, err := os.Lstat(filepath.Join(item.Root, "evil", "SKILL.md")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a link was written: %v", err)
	}
	if listed, _ := settings.List(Setting); !slices.Equal(listed, []string{"https://github.com/o/r"}) {
		t.Fatalf("setting = %v", listed)
	}
	folders := Folders(keeper.AgentDir, []string{"o/r"})
	if len(folders) != 1 || folders[0].Dir != item.Root {
		t.Fatalf("folders = %v", folders)
	}
}

func TestSyncFollowsTheBranch(t *testing.T) {
	gh := &fakeGitHub{
		branches: map[string]string{"main": c1},
		commits: map[string]map[string]string{
			c1: {"skills/a/SKILL.md": skill("a")},
			c2: {"skills/a/SKILL.md": skill("a"), "skills/b/SKILL.md": skill("b")},
		},
	}
	keeper, _ := newKeeper(t, gh)
	if _, err := keeper.Add(context.Background(), "o/r"); err != nil {
		t.Fatal(err)
	}
	outcomes, err := keeper.Update(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(outcomes) != 1 || outcomes[0].Err != nil || outcomes[0].Changed {
		t.Fatalf("update with nothing new = %+v", outcomes)
	}
	if gh.tarballs.Load() != 1 {
		t.Fatalf("downloaded %d times, want once", gh.tarballs.Load())
	}
	gh.branches["main"] = c2
	outcomes, err = keeper.Update(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(outcomes) != 1 || !outcomes[0].Changed || outcomes[0].State.Commit != c2 {
		t.Fatalf("update after a push = %+v", outcomes)
	}
	if got := names(keeper.List()[0].Skills); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("skills after the push = %v", got)
	}
}

func TestFolderOfABranchWithASlash(t *testing.T) {
	gh := &fakeGitHub{
		branches: map[string]string{"feature/x": c1},
		commits: map[string]map[string]string{c1: {
			"pack/one/SKILL.md":  skill("one"),
			"other/two/SKILL.md": skill("two"),
		}},
	}
	keeper, _ := newKeeper(t, gh)
	item, err := keeper.Add(context.Background(), "https://github.com/o/r/tree/feature/x/pack")
	if err != nil {
		t.Fatal(err)
	}
	if item.State.Ref != "feature/x" || item.State.Path != "pack" || !slices.Equal(names(item.Skills), []string{"one"}) {
		t.Fatalf("state = %+v, skills = %v", item.State, names(item.Skills))
	}
}

func TestPicksAreKeptAndChecked(t *testing.T) {
	gh := &fakeGitHub{
		branches: map[string]string{"main": c1},
		commits:  map[string]map[string]string{c1: {"a/SKILL.md": skill("a"), "b/SKILL.md": skill("b")}},
	}
	keeper, settings := newKeeper(t, gh)
	if _, err := keeper.Add(context.Background(), "o/r?skill=nope"); err == nil || !strings.Contains(err.Error(), "a, b") {
		t.Fatalf("a missing pick = %v, want the skills it has", err)
	}
	item, err := keeper.Add(context.Background(), "o/r?skill=b")
	if err != nil {
		t.Fatal(err)
	}
	if got := names(item.Used()); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("used = %v", got)
	}
	item.Source.Skills = []string{"a"}
	if err := keeper.Save(item.Source); err != nil {
		t.Fatal(err)
	}
	if listed, _ := settings.List(Setting); !slices.Equal(listed, []string{"https://github.com/o/r?skill=a"}) {
		t.Fatalf("setting after picking again = %v", listed)
	}
	folders := Folders(keeper.AgentDir, []string{"https://github.com/o/r?skill=a"})
	if len(folders) != 1 || !slices.Equal(folders[0].Only, []string{"a"}) {
		t.Fatalf("folders = %+v", folders)
	}
}

func TestRemoveDeletesTheCopy(t *testing.T) {
	gh := &fakeGitHub{
		branches: map[string]string{"main": c1},
		commits:  map[string]map[string]string{c1: {"a/SKILL.md": skill("a")}},
	}
	keeper, settings := newKeeper(t, gh)
	item, err := keeper.Add(context.Background(), "o/r")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keeper.Remove("https://github.com/O/R"); err != nil {
		t.Fatal(err)
	}
	if listed, _ := settings.List(Setting); len(listed) != 0 {
		t.Fatalf("setting = %v", listed)
	}
	if _, err := os.Stat(item.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("copy still there: %v", err)
	}
}

func TestNoSkillsIsRefused(t *testing.T) {
	gh := &fakeGitHub{
		branches: map[string]string{"main": c1},
		commits:  map[string]map[string]string{c1: {"README.md": "hi"}},
	}
	keeper, settings := newKeeper(t, gh)
	if _, err := keeper.Add(context.Background(), "o/r"); err == nil {
		t.Fatal("a repository without skills was added")
	}
	if listed, _ := settings.List(Setting); len(listed) != 0 {
		t.Fatalf("setting = %v", listed)
	}
}
