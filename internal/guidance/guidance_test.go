package guidance

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func skill(t *testing.T, root, dir, front string) {
	t.Helper()
	write(t, filepath.Join(root, dir, "SKILL.md"), "---\n"+front+"\n---\nbody of "+dir+"\n")
}

type fixture struct {
	guide          *Guide
	store          *memory.Store
	repo, home, ag string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	base := t.TempDir()
	f := fixture{repo: filepath.Join(base, "repo"), home: filepath.Join(base, "home"), ag: filepath.Join(base, "agent")}
	store, err := memory.Open(t.Context(), f.ag, memory.RepoIdentity{ID: "guiderepo0000001", CanonicalRoot: f.repo})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	f.store = store
	skill(t, filepath.Join(f.home, ".claude", "skills"), "golang", "name: golang\ndescription: first in .claude")
	skill(t, filepath.Join(f.home, ".claude", "skills"), "folded", "name: golang-folded\ndescription: >\n  Go patterns,\n  folded")
	skill(t, filepath.Join(f.home, ".agents", "skills"), "golang-dup", "name: golang\ndescription: second copy")
	skill(t, filepath.Join(f.home, ".agents", "skills"), "deploy", "name: deploy\ndescription: Deploys\ndisable-model-invocation: true")
	skill(t, filepath.Join(f.home, ".agents", "skills"), "helper", "name: helper\ndescription: 'Only for models'\nuser-invocable: false")
	skill(t, filepath.Join(f.home, ".agents", "skills", "secrets"), "hidden", "name: hidden\ndescription: must not be found")
	skill(t, filepath.Join(f.repo, ".agents", "skills"), "golang-repo", "name: golang\ndescription: the repository's own Go rules")
	write(t, filepath.Join(f.repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	write(t, filepath.Join(f.repo, "AGENTS.md"), "Run make test before handing off.")
	write(t, filepath.Join(f.repo, "svc", "CLAUDE.md"), "The service talks gRPC.")
	f.guide = New(Config{Store: store, AgentDir: f.ag, Home: f.home, RepoRoot: f.repo, Cwd: filepath.Join(f.repo, "svc")})
	return f
}

func names(skills []Skill) string {
	var out []string
	for _, s := range skills {
		if !s.Builtin() {
			out = append(out, s.Name+"="+s.Description)
		}
	}
	return strings.Join(out, "; ")
}

func TestTheRepositoryGuidesOnlyOnceTrusted(t *testing.T) {
	f := newFixture(t)
	if got := names(f.guide.Skills()); got != "deploy=Deploys; golang=second copy; helper=Only for models; golang-folded=Go patterns, folded" {
		t.Fatalf("untrusted skills = %s", got)
	}
	text := f.guide.Text(Audience{Workflow: "coding", Role: spec.Home}).String()
	if strings.Contains(text, "make test") || strings.Contains(text, "gRPC") || strings.Contains(text, "deploy") {
		t.Fatalf("an untrusted repository reached the models, or a hidden skill was listed:\n%s", text)
	}
	if brings := strings.Join(f.guide.RepoBrings(), ", "); brings != "AGENTS.md, svc/CLAUDE.md, skill golang" {
		t.Fatalf("brings = %s", brings)
	}
	if err := f.guide.SetTrust(true); err != nil {
		t.Fatal(err)
	}
	if s, _ := f.guide.Skill("golang"); s.Description != "the repository's own Go rules" || !s.FromRepo {
		t.Fatalf("the repository's skill does not come first: %+v", s)
	}
	text = f.guide.Text(Audience{Workflow: "coding", Role: spec.Home}).String()
	for _, want := range []string{"Run make test before handing off.", "The service talks gRPC.", "- golang: the repository's own Go rules", ReadSkillName} {
		if !strings.Contains(text, want) {
			t.Fatalf("trusted guidance lacks %q:\n%s", want, text)
		}
	}
}

func TestInstructionsReachTheirAudienceOnly(t *testing.T) {
	f := newFixture(t)
	for audience, text := range map[string]string{"": "everyone", "workflow:ops": "ops only", "role:technician": "technicians", "role:scout": "scouts"} {
		if err := f.store.SetInstructionsFor(memory.ScopeUser, audience, text); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.store.SetInstructionsFor(memory.ScopeRepo, "", "this repo"); err != nil {
		t.Fatal(err)
	}
	linux := f.guide.Text(Audience{Workflow: "ops", Role: spec.LinuxTechnician}).String()
	for _, want := range []string{"everyone", "ops only", "technicians", "this repo"} {
		if !strings.Contains(linux, want) {
			t.Fatalf("a Linux technician was not told %q:\n%s", want, linux)
		}
	}
	if strings.Contains(linux, "scouts") {
		t.Fatalf("a technician got the scouts' instructions:\n%s", linux)
	}
	if scout := f.guide.Text(Audience{Workflow: "coding", Role: spec.Scout}).String(); strings.Contains(scout, "ops only") || strings.Contains(scout, "technicians") || !strings.Contains(scout, "scouts") {
		t.Fatalf("a scout's guidance:\n%s", scout)
	}
}

func TestReadSkillStaysInTheSkill(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.home, ".agents", "skills", "golang-dup", "ref", "errors.md"), "wrap errors")
	write(t, filepath.Join(f.home, ".agents", "skills", "golang-dup", "secrets.txt"), "nope")
	if text, err := f.guide.Read("golang", ""); err != nil || !strings.Contains(text, "body of golang-dup") {
		t.Fatalf("SKILL.md = %q, %v", text, err)
	}
	if text, err := f.guide.Read("golang", "ref/errors.md"); err != nil || text != "wrap errors" {
		t.Fatalf("a reference = %q, %v", text, err)
	}
	for _, path := range []string{"../deploy/SKILL.md", "/etc/passwd", "secrets.txt", "."} {
		if _, err := f.guide.Read("golang", path); err == nil {
			t.Fatalf("read %s", path)
		}
	}
	if _, err := f.guide.Read("nope", ""); err == nil {
		t.Fatal("read a skill that does not exist")
	}
}

func TestTheUserRunsSkillsTheModelsMayNotPick(t *testing.T) {
	f := newFixture(t)
	prompt, ok := f.guide.Invoke("deploy", "to staging")
	if !ok || !strings.Contains(prompt, "body of deploy") || !strings.HasSuffix(prompt, "to staging") {
		t.Fatalf("invoke deploy = %q, %v", prompt, ok)
	}
	if _, ok := f.guide.Invoke("helper", ""); ok {
		t.Fatal("ran a skill that is not user-invocable")
	}
	allowed := New(Config{AgentDir: f.ag, Home: f.home, Allow: []string{"deploy"}})
	if got := names(allowed.Skills()); got != "deploy=Deploys" {
		t.Fatalf("allowed = %s", got)
	}
}

func TestTheSkillListStaysSmall(t *testing.T) {
	root := t.TempDir()
	for i := range 60 {
		skill(t, root, "s"+string(rune('a'+i/26))+string(rune('a'+i%26)), "description: "+strings.Repeat("word ", 200))
	}
	text := New(Config{Roots: []string{root}}).Text(Audience{}).String()
	if len(text) > maxSkillsInText+2048 || strings.Count(text, "\n- ") != 60 {
		t.Fatalf("%d bytes for %d skills", len(text), strings.Count(text, "\n- "))
	}
}

func TestTheClaudeAppsSyncedSkillsAreLeftOut(t *testing.T) {
	home := t.TempDir()
	skills := filepath.Join(home, ".claude", "skills")
	skill(t, filepath.Join(skills, "synced", "account"), "iphone-widget-builder", "name: iphone-widget-builder\ndescription: ALWAYS load it")
	skill(t, filepath.Join(skills, "tools"), "synced", "name: synced-by-hand\ndescription: the user's own")
	skill(t, skills, "golang", "name: golang\ndescription: Go patterns")
	if got := names(New(Config{Home: home}).Skills()); got != "synced-by-hand=the user's own; golang=Go patterns" && got != "golang=Go patterns; synced-by-hand=the user's own" {
		t.Fatalf("skills = %s", got)
	}
}

func TestTheSkillSelectionFollowsTheSettings(t *testing.T) {
	home := t.TempDir()
	skill(t, filepath.Join(home, "a"), "one", "name: one\ndescription: in a")
	skill(t, filepath.Join(home, "b"), "two", "name: two\ndescription: in b")
	roots := []string{filepath.Join(home, "a")}
	var allow []string
	guide := New(Config{Home: home, Selection: func() ([]string, []string) { return roots, allow }})
	names := func() []string {
		var out []string
		for _, s := range guide.Skills() {
			if !s.Builtin() {
				out = append(out, s.Name)
			}
		}
		return out
	}
	if got := names(); len(got) != 1 || got[0] != "one" {
		t.Fatalf("skills = %v, want [one]", got)
	}
	roots = append(roots, filepath.Join(home, "b"))
	if got := names(); len(got) != 2 {
		t.Fatalf("skills after adding a root = %v", got)
	}
	allow = []string{"two"}
	if got := names(); len(got) != 1 || got[0] != "two" {
		t.Fatalf("skills after the allowlist = %v, want [two]", got)
	}
}

func TestInstalledSkillsComeLastAndOnlyThosePicked(t *testing.T) {
	f := newFixture(t)
	installed := filepath.Join(t.TempDir(), "copy")
	skill(t, installed, "plugins/a/skills/golang", "name: golang\ndescription: installed copy")
	skill(t, installed, "plugins/a/skills/pdf", "name: pdf\ndescription: PDFs")
	skill(t, installed, "plugins/b/skills/docx", "name: docx\ndescription: Word")
	var only []string
	guide := New(Config{Store: f.store, AgentDir: f.ag, Home: f.home, Installed: func() []Folder { return []Folder{{Dir: installed, Only: only}} }})
	got := map[string]string{}
	for _, s := range guide.Skills() {
		got[s.Name] = s.Description
	}
	if got["golang"] == "installed copy" || got["pdf"] != "PDFs" || got["docx"] != "Word" {
		t.Fatalf("skills = %v", got)
	}
	only = []string{"docx"}
	for _, s := range guide.Skills() {
		if s.Name == "pdf" {
			t.Fatalf("pdf was not picked but is offered")
		}
	}
	if _, ok := guide.Skill("docx"); !ok {
		t.Fatal("docx was picked but is not offered")
	}
}

func TestSkillsActivateAsOtherHarnessesDo(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.home, ".agents", "skills")
	skill(t, dir, "fix-issue", "name: fix-issue\ndescription: Fix an issue\nwhen_to_use: When a ticket number is given\narguments: [issue, branch]")
	write(t, filepath.Join(dir, "fix-issue", "SKILL.md"), "---\nname: fix-issue\ndescription: Fix an issue\nwhen_to_use: When a ticket number is given\narguments: [issue, branch]\n---\nFix $issue on $branch, then run ${CLAUDE_SKILL_DIR}/scripts/check.sh; all: $ARGUMENTS; first: $0; costs \\$5; missing: $7\n")
	write(t, filepath.Join(dir, "fix-issue", "scripts", "check.sh"), "true\n")
	skill(t, dir, "plain", "description: Plain")
	write(t, filepath.Join(dir, "nodesc", "SKILL.md"), "---\nname: nodesc\n---\n\n# Turns drafts into posts\n\nBody.\n")
	skill(t, dir, "quiet", "name: quiet\ndescription: Quiet")
	write(t, filepath.Join(dir, "quiet", "agents", "openai.yaml"), "policy:\n  allow_implicit_invocation: false\n")
	write(t, filepath.Join(dir, "crlf", "SKILL.md"), "---\r\nname: crlf\r\ndescription: CRLF\r\n---\r\nLine one\r\nLine two ${CLAUDE_SKILL_DIR}/run.sh\r\n")

	s, ok := f.guide.Skill("fix-issue")
	if !ok || s.Description != "Fix an issue When a ticket number is given" || !slices.Equal(s.Arguments, []string{"issue", "branch"}) {
		t.Fatalf("fix-issue = %+v", s)
	}
	if s, _ := f.guide.Skill("nodesc"); s.Description != "Turns drafts into posts" {
		t.Errorf("description of a skill without one = %q", s.Description)
	}
	if s, _ := f.guide.Skill("quiet"); !s.ModelHidden {
		t.Error("allow_implicit_invocation: false in agents/openai.yaml did not keep the skill from the models")
	}

	text, err := f.guide.Read("fix-issue", "")
	if err != nil {
		t.Fatal(err)
	}
	skillDir := s.Dir
	for _, want := range []string{`<skill_content name="fix-issue">`, "Skill directory: " + skillDir, "<file>scripts/check.sh</file>", skillDir + "/scripts/check.sh"} {
		if !strings.Contains(text, want) {
			t.Errorf("read_skill lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "when_to_use:") {
		t.Errorf("read_skill kept the front matter:\n%s", text)
	}

	crlf, ok := f.guide.Skill("crlf")
	if !ok {
		t.Fatal("crlf was not found")
	}
	text, err = f.guide.Read("crlf", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "\r\n") {
		t.Errorf("read_skill kept CRLF:\n%q", text)
	}
	if want := "Line one\nLine two " + crlf.Dir + "/run.sh"; !strings.Contains(text, want) {
		t.Errorf("read_skill lacks %q:\n%q", want, text)
	}

	prompt, ok := f.guide.Invoke("fix-issue", `123 "feature x"`)
	if !ok {
		t.Fatal("no prompt for /fix-issue")
	}
	for _, want := range []string{"Fix 123 on feature x", `all: 123 "feature x"`, "first: 123", "costs $5", "missing: $7"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "ARGUMENTS: ") {
		t.Errorf("arguments a placeholder took were added again:\n%s", prompt)
	}
	if prompt, _ := f.guide.Invoke("plain", "do it"); !strings.HasSuffix(prompt, "ARGUMENTS: do it") {
		t.Errorf("arguments without a placeholder were not added:\n%s", prompt)
	}
}

func TestSkillsOfEveryFolderUpToTheRoot(t *testing.T) {
	f := newFixture(t)
	if err := f.guide.SetTrust(true); err != nil {
		t.Fatal(err)
	}
	skill(t, filepath.Join(f.repo, "svc", ".claude", "skills"), "svc-deploy", "name: svc-deploy\ndescription: Deploys the service")
	if _, ok := f.guide.Skill("svc-deploy"); !ok {
		t.Fatal("a skill of the folder the session works in was not found")
	}
}

func TestBuiltinSkillsRunAndGiveWayToTheUsers(t *testing.T) {
	home := t.TempDir()
	guide := New(Config{Home: home})
	s, ok := guide.Skill("unslop")
	if !ok || !s.Builtin() || !s.ModelHidden {
		t.Fatalf("unslop = %+v, %v", s, ok)
	}
	body, ok := guide.Invoke("unslop", "the README")
	if !ok || !strings.Contains(body, "Straight quotes.") || !strings.Contains(body, "ARGUMENTS: the README") {
		t.Fatalf("invoked:\n%s", body)
	}
	if _, err := guide.Read("unslop", "other.md"); err == nil {
		t.Fatal("a built-in skill served a file it does not have")
	}
	skill(t, filepath.Join(home, ".agents", "skills"), "unslop", "name: unslop\ndescription: mine")
	if s, _ := guide.Skill("unslop"); s.Builtin() || s.Description != "mine" {
		t.Fatalf("the user's own unslop lost to the built-in: %+v", s)
	}
}

func TestThePrinciplesRunAsSkills(t *testing.T) {
	guide := New(Config{Home: t.TempDir()})
	body, ok := guide.Invoke("principle-attack-the-premise", "")
	if !ok || !strings.Contains(body, "# Attack the Premise") || !strings.Contains(body, "When two or more fixes") {
		t.Fatalf("invoked:\n%s", body)
	}
	if s, _ := guide.Skill("principle-fix-root-causes"); !strings.HasPrefix(s.Description, "Apply when debugging.") {
		t.Fatalf("description %q", s.Description)
	}
}

func TestSkillCacheSeesNewSkill(t *testing.T) {
	root := t.TempDir()
	skill(t, root, "alpha", "name: alpha\ndescription: first")
	guide := New(Config{Roots: []string{root}})
	if got := names(guide.Skills()); got != "alpha=first" {
		t.Fatalf("skills = %q, want %q", got, "alpha=first")
	}
	skill(t, root, "beta", "name: beta\ndescription: second")
	if got := names(guide.Skills()); got != "alpha=first; beta=second" {
		t.Fatalf("skills after adding beta = %q, want %q", got, "alpha=first; beta=second")
	}
	if _, ok := guide.Skill("beta"); !ok {
		t.Fatal("beta added after the first lookup was not found")
	}
}

func TestSkillCacheSeesEditedSkillSize(t *testing.T) {
	root := t.TempDir()
	skill(t, root, "alpha", "name: alpha\ndescription: first")
	guide := New(Config{Roots: []string{root}})
	if got := names(guide.Skills()); got != "alpha=first" {
		t.Fatalf("skills = %q, want %q", got, "alpha=first")
	}
	skill(t, root, "alpha", "name: alpha\ndescription: edited description with a larger size")
	if got := names(guide.Skills()); got != "alpha=edited description with a larger size" {
		t.Fatalf("skills after editing alpha = %q, want %q", got, "alpha=edited description with a larger size")
	}
	if s, ok := guide.Skill("alpha"); !ok || s.Description != "edited description with a larger size" {
		t.Fatalf("alpha after the edit = %+v, want description %q", s, "edited description with a larger size")
	}
}

func TestSkillCacheSeesEditedSkillModTime(t *testing.T) {
	root := t.TempDir()
	skill(t, root, "alpha", "name: alpha\ndescription: first")
	guide := New(Config{Roots: []string{root}})
	if got := names(guide.Skills()); got != "alpha=first" {
		t.Fatalf("skills = %q, want %q", got, "alpha=first")
	}
	path := filepath.Join(root, "alpha", skillFile)
	write(t, path, "---\nname: alpha\ndescription: third\n---\nbody of alpha\n")
	mtime := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if s, ok := guide.Skill("alpha"); !ok || s.Description != "third" {
		t.Fatalf("alpha after the same-size edit = %+v, want description %q", s, "third")
	}
}

func TestSkillCacheSeesNewImplicitOff(t *testing.T) {
	root := t.TempDir()
	skill(t, root, "alpha", "name: alpha\ndescription: first")
	if err := os.MkdirAll(filepath.Join(root, "alpha", "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	guide := New(Config{Roots: []string{root}})
	if s, ok := guide.Skill("alpha"); !ok || s.ModelHidden {
		t.Fatalf("alpha ModelHidden = %v, want false before agents/openai.yaml exists", s.ModelHidden)
	}
	write(t, filepath.Join(root, "alpha", "agents", "openai.yaml"), "policy:\n  allow_implicit_invocation: false\n")
	if s, ok := guide.Skill("alpha"); !ok || !s.ModelHidden {
		t.Fatalf("alpha ModelHidden = %v, want true after agents/openai.yaml changed", s.ModelHidden)
	}
}

var (
	benchSkills []Skill
	benchSkill  Skill
	benchText   string
)

func BenchmarkGuideSkills(b *testing.B) {
	home := b.TempDir()
	for i := range 8 {
		dir := filepath.Join(home, ".agents", "skills", fmt.Sprintf("skill-%d", i))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			b.Fatal(err)
		}
		text := fmt.Sprintf("---\nname: skill-%d\ndescription: skill number %d\n---\nbody\n", i, i)
		if err := os.WriteFile(filepath.Join(dir, skillFile), []byte(text), 0o600); err != nil {
			b.Fatal(err)
		}
	}
	guide := New(Config{Home: home})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchSkills = guide.Skills()
	}
}

func BenchmarkReadSkill(b *testing.B) {
	dir := filepath.Join(b.TempDir(), "read")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		b.Fatal(err)
	}
	path := filepath.Join(dir, skillFile)
	text := "---\nname: read\ndescription: a skill to read\n---\n" + strings.Repeat("word ", 400) + "\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchSkill, _ = readSkill(path)
	}
}

func BenchmarkGuideRead(b *testing.B) {
	home := b.TempDir()
	dir := filepath.Join(home, ".agents", "skills", "bench")
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o700); err != nil {
		b.Fatal(err)
	}
	text := "---\nname: bench\ndescription: a skill to read\n---\n" + strings.Repeat("word ", 400) + "\n"
	if err := os.WriteFile(filepath.Join(dir, skillFile), []byte(text), 0o600); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts", "check.sh"), []byte("true\n"), 0o600); err != nil {
		b.Fatal(err)
	}
	guide := New(Config{Home: home})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, err := guide.Read("bench", "")
		if err != nil {
			b.Fatal(err)
		}
		benchText = got
	}
}

func TestSkillMatchesRespectVisibilityAndTask(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"alpha", "beta", "gamma", "delta", "my-tool", "excluded"} {
		skill(t, root, name, "description: profile memory allocation")
	}
	skill(t, root, "hidden", "description: profile memory allocation\ndisable-model-invocation: true")
	g := New(Config{Roots: []string{root}, Allow: []string{"alpha", "beta", "gamma", "delta", "my-tool", "hidden"}})
	task := "Use my-tool to profile memory allocation with hidden and excluded"
	hint := g.Matches(task, nil).String()
	if !strings.Contains(hint, "my-tool, alpha, beta.") || strings.Contains(hint, "hidden") || strings.Contains(hint, "excluded") {
		t.Fatalf("unexpected matches %q", hint)
	}
	if got := g.Matches("memory memory memory", nil).String(); got != "" {
		t.Fatalf("one term matched repeatedly: %q", got)
	}
	for _, text := range []string{g.Text(Audience{Task: task}).String(), g.AgentText(Audience{Task: task}).String()} {
		if !strings.Contains(text, hint) || strings.Contains(text, "body of") {
			t.Fatalf("worker guidance = %q", text)
		}
	}
}

func TestSkillToolReportsReferenceReadsToInsights(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.home, ".agents", "skills", "golang-dup", "ref.md"), "reference")
	rec := metrics.NewCollector(metrics.WithMaxEvents(10))
	loop := toolloop.Loop{
		Client: &llm.Client{}, Model: spec.ModelRef{Provider: "test", ID: "worker"},
		Stage: spec.StageBrief, Workspace: t.TempDir(), Metrics: rec,
		Builtins: []string{}, Tools: []toolloop.Tool{f.guide.Tool()},
	}
	server, err := loop.Serve()
	if err != nil {
		t.Fatal(err)
	}
	ctx := metrics.WithScope(t.Context(), metrics.CallScope{RunID: "run-1"})
	for _, args := range []string{`{"name":"golang"}`, `{"name":"golang","path":"ref.md"}`} {
		if result, err := server.Call(ctx, ReadSkillName, []byte(args), nil); err != nil || result.IsError {
			t.Fatalf("read %s: %v %s", args, err, result.Text)
		}
	}
	in := metrics.BuildInsights(rec.Events(metrics.CallScope{}))
	if len(in.Skills) != 1 || in.Skills[0].Skill != "golang" || in.Skills[0].Reads != 2 || in.Total.SkillUnits != 1 || len(in.Skills[0].ByModel) != 1 || in.Skills[0].ByModel[0].Key != "test/worker" {
		t.Fatalf("worker reads %+v coverage %d", in.Skills, in.Total.SkillUnits)
	}
}
