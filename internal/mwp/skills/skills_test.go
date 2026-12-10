package skills

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func skillFile(t *testing.T, dir, name, description string) string {
	t.Helper()
	path := filepath.Join(dir, name, "SKILL.md")
	body := "---\nname: " + name + "\ndescription: " + description + "\n---\n\n# " + name + "\n"
	write(t, path, body)
	return path
}

func names(list []Skill) []string {
	out := make([]string, len(list))
	for i, skill := range list {
		out[i] = skill.Name
	}
	return out
}

func TestRootsPrecedenceAndLayouts(t *testing.T) {
	base := t.TempDir()
	pi := filepath.Join(base, "pi")
	home := filepath.Join(base, "home")
	repo := filepath.Join(base, "repo")
	for _, dir := range []string{
		filepath.Join(pi, "skills"),
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(pi, "npm", "node_modules", "pkg", "skills"),
		filepath.Join(pi, "npm", "node_modules", "@scope", "pkg", "skills"),
		filepath.Join(repo, ".pi", "skills"),
		filepath.Join(repo, ".agents", "skills"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		filepath.Join(pi, "skills"),
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(pi, "npm", "node_modules", "pkg", "skills"),
		filepath.Join(pi, "npm", "node_modules", "@scope", "pkg", "skills"),
		filepath.Join(repo, ".pi", "skills"),
		filepath.Join(repo, ".agents", "skills"),
	}
	if got := Roots(pi, home, repo); !reflect.DeepEqual(got, want) {
		t.Fatalf("Roots = %v\nwant %v", got, want)
	}
	if got := Roots("", "", ""); len(got) != 0 {
		t.Fatalf("Roots with no inputs = %v, want none", got)
	}
	if got := Roots(filepath.Join(base, "missing"), home, ""); len(got) != 1 {
		t.Fatalf("Roots with a missing pi dir = %v, want only the home root", got)
	}

	skillFile(t, filepath.Join(pi, "skills"), "flat", "Flat layout")
	skillFile(t, filepath.Join(pi, "skills", "pi-skills"), "nested", "Nested layout")
	skillFile(t, filepath.Join(home, ".agents", "skills"), "delta", "Home layout")
	skillFile(t, filepath.Join(pi, "npm", "node_modules", "pkg", "skills"), "alpha", "Package layout")
	skillFile(t, filepath.Join(pi, "npm", "node_modules", "@scope", "pkg", "skills"), "beta", "Scoped layout")
	skillFile(t, filepath.Join(repo, ".pi", "skills"), "epsilon", "Repo pi layout")
	skillFile(t, filepath.Join(repo, ".agents", "skills"), "zeta", "Repo agents layout")

	got := Discover(Roots(pi, home, repo))
	wantNames := []string{"alpha", "beta", "delta", "epsilon", "flat", "nested", "zeta"}
	if !reflect.DeepEqual(names(got), wantNames) {
		t.Fatalf("Discover = %v\nwant %v", names(got), wantNames)
	}
	for _, skill := range got {
		if !filepath.IsAbs(skill.Path) || filepath.Base(skill.Path) != "SKILL.md" || filepath.Base(skill.Dir) == "" {
			t.Fatalf("skill paths must be absolute: %+v", skill)
		}
	}
}

func TestDiscoverResolvesSymlinkedRoot(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	skillFile(t, real, "linked", "Through a symlink")
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	got := Discover([]string{link})
	if len(got) != 1 || got[0].Name != "linked" {
		t.Fatalf("Discover = %+v, want the linked skill", got)
	}
	resolved, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(resolved, "linked", "SKILL.md"); got[0].Path != want {
		t.Fatalf("Path = %q, want %q", got[0].Path, want)
	}
}

func TestDiscoverFrontmatter(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "dir-name", "SKILL.md"), "---\nname: real-name\ndescription: >\n  Folded first line\n  and the second line\n---\n\nbody\n")
	write(t, filepath.Join(root, "quoted", "SKILL.md"), "---\nname: \"quoted-name\"\ndescription: 'single quoted description'\n---\n")
	write(t, filepath.Join(root, "literal", "SKILL.md"), "---\nname: literal\ndescription: |\n  Literal first line\n  literal second line\n---\n")
	write(t, filepath.Join(root, "disabled", "SKILL.md"), "---\nname: disabled\ndescription: Hidden helper\ndisable-model-invocation: true\n---\n")
	write(t, filepath.Join(root, "nodesc", "SKILL.md"), "---\nname: nodesc\n---\n")

	got := Discover([]string{root})
	wantNames := []string{"literal", "nodesc", "quoted-name", "real-name"}
	if !reflect.DeepEqual(names(got), wantNames) {
		t.Fatalf("Discover = %v\nwant %v", names(got), wantNames)
	}
	byName := map[string]Skill{}
	for _, skill := range got {
		byName[skill.Name] = skill
	}
	if desc := byName["real-name"].Description; desc != "Folded first line and the second line" {
		t.Fatalf("folded description = %q", desc)
	}
	if desc := byName["literal"].Description; desc != "Literal first line literal second line" {
		t.Fatalf("literal description = %q", desc)
	}
	if desc := byName["quoted-name"].Description; desc != "single quoted description" {
		t.Fatalf("quoted description = %q", desc)
	}
	if _, ok := byName["disabled"]; ok {
		t.Fatalf("disable-model-invocation skills must be excluded: %+v", got)
	}
}

func TestDiscoverSkipsNonRegularAndSecretPaths(t *testing.T) {
	root := t.TempDir()
	skillFile(t, root, "good", "Regular file")
	if err := os.MkdirAll(filepath.Join(root, "asdir", "SKILL.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target.md")
	write(t, target, "---\nname: target\ndescription: target\n---\n")
	if err := os.MkdirAll(filepath.Join(root, "aslink"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "aslink", "SKILL.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	skillFile(t, filepath.Join(root, "secrets"), "secret-skill", "Must stay hidden")
	skillFile(t, filepath.Join(root, "credentials"), "cred-skill", "Must stay hidden")
	skillFile(t, filepath.Join(root, "private-keys"), "key-skill", "Must stay hidden")

	got := Discover([]string{root})
	if !reflect.DeepEqual(names(got), []string{"good"}) {
		t.Fatalf("Discover = %v, want only good", names(got))
	}
}

func TestDiscoverLargeFileKeepsFrontmatter(t *testing.T) {
	root := t.TempDir()
	body := strings.Repeat("padding line\n", 4096)
	write(t, filepath.Join(root, "big", "SKILL.md"), "---\nname: big\ndescription: Big skill body\n---\n"+body)
	got := Discover([]string{root})
	if len(got) != 1 {
		t.Fatalf("Discover = %+v", got)
	}
	if got[0].Name != "big" || got[0].Description != "Big skill body" {
		t.Fatalf("skill = %+v", got[0])
	}
}

func TestDiscoverSanitizesDescription(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "dirty", "SKILL.md"), "---\nname: dirty\ndescription: first\tsecond\n---\n")
	got := Discover([]string{root})
	if len(got) != 1 {
		t.Fatalf("Discover = %+v", got)
	}
	if got[0].Description != "first second" {
		t.Fatalf("Description = %q", got[0].Description)
	}
	long := strings.Repeat("x", 500)
	write(t, filepath.Join(root, "long", "SKILL.md"), "---\nname: long\ndescription: "+long+"\n---\n")
	got = Discover([]string{root})
	for _, skill := range got {
		if skill.Name == "long" && len([]rune(skill.Description)) != maxDescRunes {
			t.Fatalf("Description runes = %d, want %d", len([]rune(skill.Description)), maxDescRunes)
		}
	}
}

func TestDiscoverDedupesByFirstRoot(t *testing.T) {
	first := t.TempDir()
	second := t.TempDir()
	write(t, filepath.Join(first, "dup", "SKILL.md"), "---\nname: dup\ndescription: First copy\n---\n")
	write(t, filepath.Join(second, "dup", "SKILL.md"), "---\nname: dup\ndescription: Second copy\n---\n")
	got := Discover([]string{first, second})
	if len(got) != 1 {
		t.Fatalf("Discover = %+v, want one skill", got)
	}
	if got[0].Description != "First copy" {
		t.Fatalf("Description = %q, want the first root to win", got[0].Description)
	}
	if !strings.HasPrefix(got[0].Path, first) {
		t.Fatalf("Path = %q, want a path under %q", got[0].Path, first)
	}
}

func TestLexicalRanksAndThresholds(t *testing.T) {
	all := []Skill{
		{Name: "golang", Description: "Go language rules and naming conventions", Path: "/s/golang/SKILL.md", Dir: "/s/golang"},
		{Name: "docker", Description: "Container build and deploy workflows", Path: "/s/docker/SKILL.md", Dir: "/s/docker"},
		{Name: "kubernetes", Description: "Cluster orchestration for containers", Path: "/s/k8s/SKILL.md", Dir: "/s/k8s"},
		{Name: "go-standards", Description: "Personal Go defaults", Path: "/s/go/SKILL.md", Dir: "/s/go"},
		{Name: "ghost", Description: "Unrelated helper", Path: "/s/ghost/SKILL.md", Dir: "/s/ghost"},
	}
	got := Lexical("implement golang worker and deploy container with go standards", all, 5)
	if len(got) != 3 {
		t.Fatalf("Lexical = %v, want golang, go-standards and docker", names(got))
	}
	if got[0].Name != "golang" && got[0].Name != "go-standards" {
		t.Fatalf("the name matches should rank first: %v", names(got))
	}
	if got[len(got)-1].Name != "docker" {
		t.Fatalf("docker should rank last: %v", names(got))
	}
	for _, skill := range got {
		if skill.Name == "kubernetes" || skill.Name == "ghost" {
			t.Fatalf("skills below the threshold must be dropped: %v", names(got))
		}
	}
	if got := Lexical("container", all, 5); len(got) != 0 {
		t.Fatalf("a single description token is below the threshold: %v", names(got))
	}
	if got := Lexical("implement golang worker", all, 1); len(got) != 1 || got[0].Name != "golang" {
		t.Fatalf("Lexical with n=1 = %v", names(got))
	}
	if got := Lexical("implement golang worker", all, 0); got != nil {
		t.Fatalf("Lexical with n=0 = %v, want nil", got)
	}
}

func TestBlockAndIndex(t *testing.T) {
	list := []Skill{
		{Name: "alpha", Description: "Alpha helper", Path: "/skills/alpha/SKILL.md", Dir: "/skills/alpha"},
		{Name: "beta", Description: "Beta helper", Path: "/skills/beta/SKILL.md", Dir: "/skills/beta"},
	}
	read := Block(list, AccessRead)
	if !strings.Contains(read, BlockHeader) || !strings.Contains(read, BlockReadEntry) {
		t.Fatalf("read block = %q", read)
	}
	if strings.Contains(read, BlockScoutEntry) {
		t.Fatalf("read block must not mention scout_skill: %q", read)
	}
	for _, skill := range list {
		if !strings.Contains(read, "- "+skill.Name+": "+skill.Description+" ("+skill.Path+")") {
			t.Fatalf("read block is missing %s: %q", skill.Name, read)
		}
	}
	scout := Block(list, AccessScoutTool)
	if !strings.Contains(scout, BlockScoutEntry) || strings.Contains(scout, BlockReadEntry) {
		t.Fatalf("scout block = %q", scout)
	}
	if got := Block(nil, AccessRead); got != "" {
		t.Fatalf("Block(nil) = %q, want empty", got)
	}

	index := BlockIndex(list, AccessRead)
	if !strings.Contains(index, IndexHeader) || !strings.Contains(index, IndexReadEntry) {
		t.Fatalf("read index = %q", index)
	}
	for _, skill := range list {
		if !strings.Contains(index, "- "+skill.Name+" ("+skill.Path+")") {
			t.Fatalf("index is missing %s: %q", skill.Name, index)
		}
	}
	if strings.Contains(index, "Alpha helper") {
		t.Fatalf("the index must not carry descriptions: %q", index)
	}
	if !strings.Contains(BlockIndex(list, AccessScoutTool), IndexScoutEntry) {
		t.Fatalf("scout index is missing its tool note")
	}
	if got := BlockIndex(nil, AccessRead); got != "" {
		t.Fatalf("BlockIndex(nil) = %q, want empty", got)
	}
}

func TestBlockIndexCap(t *testing.T) {
	var list []Skill
	for i := 0; i < maxSkills; i++ {
		name := strings.Repeat("n", 80) + strings.Repeat("z", i%10) + string(rune('a'+i%26)) + "-" + strings.Repeat("q", 40)
		list = append(list, Skill{Name: name, Path: filepath.Join("/skills", name, "SKILL.md"), Dir: filepath.Join("/skills", name)})
	}
	index := BlockIndex(list, AccessRead)
	if len(index) > IndexCap {
		t.Fatalf("index len = %d, want at most %d", len(index), IndexCap)
	}
	if lines := strings.Count(index, "\n"); lines >= len(list) {
		t.Fatalf("the cap must stop adding lines: %d lines for %d skills", lines, len(list))
	}
	if !strings.HasPrefix(index, IndexHeader) {
		t.Fatalf("index = %q", index)
	}
}
