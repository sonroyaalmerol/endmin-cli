package codecheck

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/principles"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
)

// rulesOf are the rules that a change breaks, in order.
// ruled leaves out the candidates for a principle, which their own test
// covers.
func ruled(found []Finding) []Finding {
	return slices.DeleteFunc(found, func(f Finding) bool { return f.Principle() != "" })
}

func rulesOf(path, before, after string) string {
	var rules []string
	for _, f := range ruled(Check(path, before, after)) {
		rules = append(rules, f.Rule)
	}
	return strings.Join(rules, ",")
}

func TestCheckFindsWhatBreaksARule(t *testing.T) {
	spaced := strings.Repeat("function load_user() {\n  const name = 'a';\n  return name;\n}\n", 8)
	for name, test := range map[string]struct{ path, before, after, want string }{
		"a comment that restates the line":       {"a.go", "", "package a\n\nfunc f() {\n\t// increment the counter\n\tcounter++\n}\n", RuleComment},
		"a package comment away from the clause": {"a.go", "", "package a\n\n// Package b describes b.\nfunc f() {}\n", RuleComment},
		"a package comment before a blank line":  {"a.go", "", "// Package a does things.\n\npackage a\n", RuleComment},
		"a comment behind the line":              {"a.ts", "", "save(user); // save the user\n", RuleComment},
		"a banner":                               {"a.py", "", "x = 1\n# ------ Helpers ------\ny = 2\n", RuleComment},
		"code in a comment":                      {"a.js", "", "f();\n// const total = sum(items);\ng();\n", RuleComment},
		"a comment with a reason":                {"a.go", "", "package a\n\nfunc f() {\n\t// the lock must be held while the counter changes\n\tcounter++\n}\n", RuleComment},
		"documentation of a declaration":         {"a.go", "", "package a\n\n// loadUser loads the user\n// from the store.\nfunc loadUser() {}\n", RuleComment},
		"a handler that says why":                {"a.ts", "", "try {\n  load();\n} catch {\n  // the cache is optional\n}\n", RuleError + "," + RuleComment},
		"a placeholder as a word":                {"a.go", "", "package a\n\nfunc f() {\n\t// placeholders keep secrets away from the model\n\tredact()\n}\n", RuleComment},
		"a number where it is used":              {"a.go", "", "package a\n\nfunc f() {\n\ttime.Sleep(30 * time.Second)\n}\n", RuleLiteral},
		"a version where it is used":             {"a.py", "", "def f():\n    return fetch(name, \"1.4.2\")\n", RuleLiteral},
		"an address where it is used":            {"a.ts", "", "load(\"https://api.example.com/v1\");\n", RuleLiteral},
		"a string said three times":              {"a.go", "", "package a\n\nfunc f() {\n\tg(\"user-id\")\n\th(\"user-id\")\n\tk(\"user-id\")\n}\n", RuleLiteral},
		"a TODO":                                 {"a.go", "", "package a\n\n// TODO: retry\nvar x = 1\n", RulePlaceholder},
		"code left out":                          {"a.js", "", "f();\n// ... rest of the code\n", RulePlaceholder},
		"a stub":                                 {"a.rs", "", "fn load() {\n    todo!()\n}\n", RulePlaceholder},
		"a stub that panics":                     {"a.go", "", "package a\n\nfunc f() { panic(\"not implemented\") }\n", RulePlaceholder},
		"an empty catch":                         {"a.ts", "", "try {\n  load();\n} catch (e) {\n}\n", RuleError},
		"an empty except":                        {"a.py", "", "try:\n    load()\nexcept OSError:\n    pass\n", RuleError},
		"an empty error branch":                  {"a.go", "", "package a\n\nfunc f() {\n\tif err := g(); err != nil {\n\t}\n}\n", RuleError},
		"branches too deep":                      {"a.go", "", "package a\n\nfunc f() {\n\tfor {\n\t\tif a {\n\t\t\tif b {\n\t\t\t\tfor {\n\t\t\t\t\tif c {\n\t\t\t\t\t\tg()\n\t\t\t\t\t}\n\t\t\t\t}\n\t\t\t}\n\t\t}\n\t}\n}\n", RuleNesting},
		"an else after a raise":                  {"a.py", "", "def f(a):\n    if a:\n        raise ValueError()\n    else:\n        return a\n", RuleNesting},
		"an else after a return":                 {"a.py", "", "def f(a):\n    if a:\n        return 1\n    else:\n        return 2\n", RuleNesting},
		"names that say nothing":                 {"a.js", "", "function handleProcess() {\n  const data = load();\n}\n", RuleName + "," + RuleName},
		"lines that were reindented":             {"a.js", "f();\n  g();\nh();\n", "f();\n    g();\nh();\n", RuleDiff},
		"quotes unlike the file":                 {"a.js", spaced, spaced + "const city = \"b\";\n", RuleStyle},
		"tabs in a file with spaces":             {"a.js", spaced, spaced + "function load_city() {\n\treturn city;\n}\n", RuleStyle},
		"names unlike the file":                  {"a.js", spaced, spaced + "function loadCity() {\n  return city;\n}\n", RuleStyle},
	} {
		t.Run(name, func(t *testing.T) {
			if got := rulesOf(test.path, test.before, test.after); got != test.want {
				t.Errorf("rules = %q, want %q: %v", got, test.want, Check(test.path, test.before, test.after))
			}
		})
	}
}

func TestCheckLeavesSoundCodeAlone(t *testing.T) {
	for name, test := range map[string]struct{ path, before, after string }{
		"Go call named raise":               {"a.go", "", "package a\n\nfunc f() {\n\tif write {\n\t\traise(writeRisk)\n\t} else {\n\t\traise(readRisk)\n\t}\n}\n"},
		"a directive for a tool":            {"a.go", "", "package a\n\n//go:embed rules.md\nvar rules string\n"},
		"package documentation":             {"a.go", "", "// Package a does things.\n// It keeps them small.\npackage a\n"},
		"a comment that moved":              {"a.go", "package a\n\n// the lock must be held\nvar x = g()\n", "package a\n\nvar y = g()\n\n// the lock must be held\nvar x = g()\n"},
		"a number named once":               {"a.go", "", "package a\n\nconst (\n\ttimeout = 30\n\tsize    = 1 << 20\n)\n\nconst limit = 500\n"},
		"a number in a key":                 {"a.ts", "", "const options = {\n  retries: 5,\n};\n"},
		"counts and modes":                  {"a.go", "", "package a\n\nfunc f() {\n\tg(0, 1, 2, 0o644, 0xff, parts[3])\n}\n"},
		"a version named once":              {"a.py", "", "VERSION = \"1.4.2\"\n"},
		"a format said three times":         {"a.go", "", "package a\n\nfunc f() {\n\tg(\"%s: %w\")\n\th(\"%s: %w\")\n\tk(\"%s: %w\")\n}\n"},
		"numbers in a test":                 {"a_test.go", "", "package a\n\nfunc TestF(t *testing.T) {\n\tif f(42) != 7 {\n\t}\n}\n"},
		"the idiom of Go for file contents": {"a.go", "", "package a\n\nfunc f() {\n\tdata, err := os.ReadFile(name)\n}\n"},
		"context.TODO":                      {"a.go", "", "package a\n\nfunc f() { g(context.TODO()) }\n"},
		"a TODO the file had":               {"a.go", "package a\n\n// TODO: retry\nvar x = 1\n", "package a\n\nvar y = 2\n\n// TODO: retry\nvar x = 1\n"},
		"words in a Python string":          {"a.py", "", "def f():\n    \"\"\"Don't do this.\n    # TODO: not a comment\n    data = 1\n    \"\"\"\n"},
		"lines wrapped into a branch":       {"a.js", "f();\ng();\n\nh();\n", "if (ok) {\n  f();\n  g();\n\n  h();\n}\n"},
		"columns that gofmt aligns":         {"a.go", "package a\n\ntype T struct {\n\tA int\n\n\tB int\n}\n", "package a\n\ntype T struct {\n\tA    int\n\tLong int\n\n\tB int\n}\n"},
		"a generated file":                  {"a.go", "", "// Code generated by x. DO NOT EDIT.\npackage a\n\n// TODO: x\n"},
		"a file that is no code":            {"a.md", "", "TODO: write\n"},
		"windows line ends":                 {"a.js", "f();\ng();\n", "f();\r\ng();\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if found := ruled(Check(test.path, test.before, test.after)); len(found) > 0 {
				t.Errorf("found %v, want nothing", found)
			}
		})
	}
}

func TestOnlyChangedLinesCount(t *testing.T) {
	before := "package a\n\n// TODO: old\nfunc f() {}\n"
	found := Check("a.go", before, before+"\n// TODO: new\nfunc g() {}\n")
	if len(found) != 1 || found[0].Line != 6 {
		t.Fatalf("found %v, want only line 6", found)
	}
}

func TestDiffOfLargeChanges(t *testing.T) {
	before, after := strings.Repeat("a\n", 3000), strings.Repeat("b\n", 3000)
	hunks := edit.Lines(before, after)
	if len(hunks) != 1 || hunks[0] != (edit.Hunk{FromEnd: 3000, ToEnd: 3000}) {
		t.Fatalf("hunks = %v, want one over everything", hunks)
	}
}

func TestTrackerLeavesTheUsersWorkAlone(t *testing.T) {
	dir := t.TempDir()
	git := func(ctx context.Context, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).Output()
		return string(out), err
	}
	run := func(args ...string) {
		t.Helper()
		if _, err := git(t.Context(), args...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "-q")
	if Track(t.Context(), dir).Findings(t.Context()) != nil {
		t.Fatal("a project without a commit has findings")
	}
	write("a.go", "package a\n")
	write("b.go", "package a\n")
	run("add", ".")
	run("commit", "-qm", "start")
	write("a.go", "package a\n\n// TODO: the user's\nvar x = 1\n")

	tracker := Track(t.Context(), dir)
	if found := tracker.Findings(t.Context()); len(found) != 0 {
		t.Fatalf("the user's own work is found: %v", found)
	}
	write("b.go", "package a\n\n// TODO: one\nvar y = 1\n")
	write("c.go", "package a\n\n// TODO: two\nvar z = 1\n")
	tracker.Hear("please make the loader retry three times before it gives up on the server")
	run("add", ".")
	run("commit", "-qm", "by the worker")
	found := tracker.Findings(t.Context())
	if len(found) != 2 || found[0].Path != "b.go" || found[1].Path != "c.go" {
		t.Fatalf("found %v, want b.go and c.go although they are committed", found)
	}
	write("NOTES.md", "# Notes\n\nThe loader should retry three times before it gives up on the server.\n")
	if found := tracker.Findings(t.Context()); len(found) != 3 || found[0].Rule != RuleInstruction || found[0].Path != "NOTES.md" {
		t.Fatalf("found %v, want the user's words in NOTES.md", found)
	}
}

func TestInstructionsStayOutOfTheProject(t *testing.T) {
	heard := Hear("Add a cache to the loader. Always use snake case for new database columns from now on.")
	for name, test := range map[string]struct {
		path, before, after string
		want                int
	}{
		"a file for agents":             {"AGENTS.md", "", "Use snake case.\n", 1},
		"rules for an editor":           {".cursor/rules/style.mdc", "", "Use snake case.\n", 1},
		"what the user asked":           {"cache.go", "", "package a\n\nvar s = \"as requested by the user\"\n", 1},
		"the user's words copied":       {"README.md", "# A\n", "# A\n\nAlways use snake case for new database columns from now on.\n", 1},
		"words the project already had": {"README.md", "Always use snake case for new database columns from now on.\n", "# A\n\nAlways use snake case for new database columns from now on.\n", 0},
		"a change of its own words":     {"README.md", "# A\n", "# A\n\nThe loader keeps a cache of the last answers.\n", 0},
		"a vendored file":               {"vendor/x/AGENTS.md", "", "Use snake case.\n", 0},
	} {
		t.Run(name, func(t *testing.T) {
			if found := instructions(test.path, test.before, test.after, heard); len(found) != test.want {
				t.Errorf("found %v, want %d", found, test.want)
			}
		})
	}
}

func TestLayoutAsksForNesting(t *testing.T) {
	dir := t.TempDir()
	write := func(name string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("package a\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"documented/a.go", "documented/b.go", "documented/c.go", "documented/d.go", "documented/e.go", "documented/f.go", "documented/g.go", "documented/h.go", "documented/i.go", "documented/j.go", "documented/doc.go", "flat/a.go", "flat/b.go", "flat/c.go", "flat/d.go", "flat/e.go", "flat/f.go", "flat/g.go", "flat/h.go", "flat/i.go", "flat/j.go", "flat/k.go", "flat/k_test.go"} {
		write(name)
	}
	for _, name := range []string{"api/user_store.go", "api/user_handler.go", "api/userRoutes.go", "api/order.go", "jobs/queue.go", "jobs/queue_read.go", "jobs/queueWrite.go", "utils/strings.go", "nested/user/store.go", "remote/remotetest/fake.go", "proc/tree_unix.go", "proc/tree_windows.go", "proc/tree_other.go", "proc/run.go", "remote/fake/fake.go", "internal/agent/internal/child/child.go"} {
		write(name)
	}
	for name, test := range map[string]struct {
		added []string
		want  int
	}{
		"a crowded directory":            {[]string{"flat/k.go"}, 1},
		"a package doc beside ten files": {[]string{"documented/j.go"}, 0},
		"a test in a crowded directory":  {[]string{"flat/k_test.go"}, 0},
		"files that share a word":        {[]string{"api/user_store.go"}, 1},
		"a file beside them":             {[]string{"api/order.go"}, 0},
		"a directory that says nothing":  {[]string{"utils/strings.go"}, 1},
		"the main file and its siblings": {[]string{"jobs/queue.go"}, 1},
		"a nested file":                  {[]string{"nested/user/store.go"}, 0},
		"a child named after its parent": {[]string{"remote/remotetest/fake.go"}, 1},
		"a child named for itself":       {[]string{"remote/fake/fake.go"}, 0},
		"one subject on each platform":   {[]string{"proc/tree_unix.go"}, 0},
		"internal inside internal":       {[]string{"internal/agent/internal/child/child.go"}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			if found := layout(dir, test.added); len(found) != test.want {
				t.Errorf("found %v, want %d", found, test.want)
			}
		})
	}
}

func BenchmarkCheck(b *testing.B) {
	before := "package a\n" + strings.Repeat("\nfunc f() {\n\tif err := g(\"x\"); err != nil {\n\t\treturn\n\t}\n}\n", 300)
	after := before + "\nfunc h() {\n\tg(\"y\")\n}\n"
	b.ReportAllocs()
	for b.Loop() {
		Check("a.go", before, after)
	}
}

func TestCheckFindsSignsOfBreakingAPrinciple(t *testing.T) {
	chain := "package a\n\nfunc f(k int) {\n\tif k == 1 {\n\t\tg()\n\t} else if k == 2 {\n\t\tg()\n\t} else if k == 3 {\n\t\tg()\n\t} else if k == 4 {\n\t\tg()\n\t}\n}\n"
	for name, test := range map[string]struct{ path, after, want string }{
		"an assertion on an error's message": {"a_test.go", "package a\n\nfunc TestF(t *testing.T) {\n\tif err.Error() != \"boom\" {\n\t}\n}\n", principles.TestBehavior},
		"a Jest assertion on a message":      {"a.test.ts", "expect(f).toThrow(\"boom\");\n", principles.TestBehavior},
		"an untyped map":                     {"a.go", "package a\n\nvar config map[string]any\n", principles.TypeSystem},
		"a silenced type checker":            {"a.ts", "// @ts-ignore\nf(x);\n", principles.TypeSystem},
		"a recover":                          {"a.go", "package a\n\nfunc f() {\n\tdefer func() { recover() }()\n}\n", principles.FixRootCauses},
		"a retry loop":                       {"a.py", "for attempts in range(3):\n    f()\n", principles.FixRootCauses},
		"a compatibility shim":               {"a.go", "package a\n\nfunc legacyLoad() {}\n", principles.OutcomeOriented},
		"booleans that must agree":           {"a.go", "package a\n\nfunc f(fast bool, safe bool) {}\n", principles.ModelDomain},
		"a long else if chain":               {"a.go", chain, principles.ModelDomain},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, f := range Check(test.path, "", test.after) {
				got = append(got, f.Principle())
			}
			if !slices.Contains(got, test.want) {
				t.Errorf("principles = %q, want %q", got, test.want)
			}
		})
	}
	for name, test := range map[string]struct{ path, after string }{
		"a test that asserts the error type": {"a_test.go", "package a\n\nfunc TestF(t *testing.T) {\n\tif !errors.Is(err, ErrGone) {\n\t}\n}\n"},
		"a sleep in a test":                  {"a_test.go", "package a\n\nfunc TestF(t *testing.T) {\n\ttime.Sleep(d)\n}\n"},
		"a short chain":                      {"a.go", "package a\n\nfunc f(k int) {\n\tif k == 1 {\n\t\tg()\n\t} else if k == 2 {\n\t\tg()\n\t}\n}\n"},
		"a generic constraint":               {"a.go", "package a\n\nfunc f[T comparable](x T) {}\n"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, f := range Check(test.path, "", test.after) {
				if f.Principle() != "" {
					t.Errorf("found %v", f)
				}
			}
		})
	}
}
