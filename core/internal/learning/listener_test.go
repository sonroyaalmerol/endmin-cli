package learning

import "testing"

func TestTheListenerHearsThePersonOnly(t *testing.T) {
	var l Listener
	for _, text := range []string{"/undo everything", "ok", "use pnpm, not npm"} {
		l.Hear(text)
	}
	heard := l.Take()
	if len(heard) != 1 || heard[0] != "use pnpm, not npm" {
		t.Fatalf("heard %q", heard)
	}
	l.Hear("always run the linter")
	if l.Take() != nil {
		t.Fatal("two passes at once")
	}
	l.Done()
	if len(l.Take()) != 1 {
		t.Fatal("what was said meanwhile is lost")
	}
}

func TestAllButPlainTasksAndQuestionsMayLast(t *testing.T) {
	for text, want := range map[string]bool{
		"don't use emojis in headings": true, "we use pnpm in this repo": true, "from now on squash commits": true,
		"commit messages are one line": true, "answer in dutch": true, "tabs, not spaces": true, "shorter please": true,
		"that padding is too big": true, "web-1 is our staging box": true, "skip the summary at the end": true,
		"fix the header, and never use that blue again": true,
		"fix the failing lint and push":                 false, "what is a mutex": false, "ok, continue": false,
		"can you run the tests again": false, "why does the parser crash on empty input?": false,
	} {
		if MayLast(text) != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
}
