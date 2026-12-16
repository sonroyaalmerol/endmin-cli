package merge

import (
	"errors"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

const seen = `package jobs

// Run starts a job.
func Run(j *Job) error {
	if j == nil {
		return errNil
	}
	return j.start()
}

func Stop(j *Job) { j.stop() }
`

func TestAnEditOnAnOlderVersionIsCarriedOver(t *testing.T) {
	for _, c := range []struct {
		name, now, old, new string
		want                string
		err                 error
	}{
		{name: "a name changed on the same line",
			now: strings.ReplaceAll(seen, "Job", "Task"), old: "func Run(j *Job) error {\n\tif j == nil {", new: "func Run(ctx context.Context, j *Job) error {\n\tif j == nil {",
			want: strings.Replace(strings.ReplaceAll(seen, "Job", "Task"), "Run(j", "Run(ctx context.Context, j", 1)},
		{name: "lines put in before it",
			now: "// Copyright\n\n" + strings.ReplaceAll(seen, "errNil", "ErrNil"), old: "\t\treturn errNil\n\t}\n\treturn j.start()", new: "\t\treturn errNil\n\t}\n\tlog(j)\n\treturn j.start()",
			want: strings.Replace("// Copyright\n\n"+strings.ReplaceAll(seen, "errNil", "ErrNil"), "\treturn j.start()", "\tlog(j)\n\treturn j.start()", 1)},
		{name: "both changed the same word",
			now: strings.Replace(seen, "errNil", "ErrNoJob", 1), old: "return errNil", new: "return errMissing", err: ErrClash},
		{name: "both made the same change",
			now: strings.Replace(seen, "errNil", "ErrNil", 1), old: "if j == nil {\n\t\treturn errNil", new: "if j == nil {\n\t\treturn ErrNil",
			want: strings.Replace(seen, "errNil", "ErrNil", 1)},
		{name: "never seen", now: seen, old: "nowhere", new: "x", err: ErrNotSeen},
		{name: "seen twice", now: seen, old: "j *Job", new: "x", err: ErrNotSeen},
		{name: "the line is gone",
			now: strings.Replace(seen, "\nfunc Stop(j *Job) { j.stop() }\n", "", 1), old: "{ j.stop() }", new: "{ j.halt() }", err: ErrClash},
	} {
		got, err := Carry(seen, c.now, c.old, c.new)
		if !errors.Is(err, c.err) || got.Text != c.want {
			t.Errorf("%s: %v\n%s\nwant\n%s", c.name, err, got.Text, c.want)
		}
	}
	if got, _ := Carry(seen, strings.Replace(seen, "errNil", "ErrNoJob", 1), "return errNil", "return errMissing"); got.Line != 6 || got.Lines != 1 {
		t.Errorf("the clash is said to be at %+v", got)
	}
}

func TestABlockThatChangedAsAWholeKeepsItsOrder(t *testing.T) {
	was := "// Run starts a job.\nfunc Run(j *Job) {\n\tgo j.run()\n}\n"
	now := "// Run starts a task.\nfunc Run(ctx context.Context, j *Task) {\n\tgo j.run()\n}\n"
	got, err := Carry(was, now, "// Run starts a job.\n", "// Run starts a job.\n// It returns at once.\n")
	if want := "// Run starts a task.\n// It returns at once.\nfunc Run(ctx context.Context, j *Task) {\n\tgo j.run()\n}\n"; err != nil || got.Text != want {
		t.Fatalf("%v\n%s", err, got.Text)
	}
	// Both put lines in at the same place: which comes first is a guess.
	if got, ok := Three("a\nb\n", "a\nours\nb\n", "a\ntheirs\nb\n"); ok {
		t.Fatalf("guessed %q", got)
	}
}

// Whatever happens, no line of either side gets lost or moved without a
// clash: the result has the lines of both in their order.
func TestAMergeHasTheLinesOfBothSides(t *testing.T) {
	random := rand.New(rand.NewSource(2))
	in := func(sub, all []string) bool {
		i := 0
		for _, line := range all {
			if i < len(sub) && sub[i] == line {
				i++
			}
		}
		return i == len(sub)
	}
	merged := 0
	for range 20000 {
		base := make([]string, 6)
		for i := range base {
			base[i] = string(rune('a'+i)) + "\n"
		}
		side := func(mark string) (lines, added []string) {
			for i, line := range base {
				if random.Intn(5) == 0 {
					put := mark + string(rune('0'+i)) + "\n"
					lines, added = append(lines, put), append(added, put)
				}
				lines = append(lines, line)
			}
			return lines, added
		}
		ours, mine := side("x")
		theirs, other := side("y")
		got, ok := Three(strings.Join(base, ""), strings.Join(ours, ""), strings.Join(theirs, ""))
		if !ok {
			continue
		}
		merged++
		lines := strings.SplitAfter(got, "\n")
		if !in(ours, lines) || !in(theirs, lines) || len(lines)-1 != len(base)+len(mine)+len(other) {
			t.Fatalf("ours %q\ntheirs %q\nmerged %q", ours, theirs, lines)
		}
	}
	if merged < 2000 {
		t.Fatalf("only %d merged", merged)
	}
}

// When the two sides change different lines, the order does not matter.
func TestCarryingEqualsEditingFirst(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	for range 3000 {
		lines := make([]string, 12)
		for i := range lines {
			lines[i] = "line" + string(rune('a'+i)) + " x\n"
		}
		mine := random.Intn(12)
		other := (mine + 1 + random.Intn(11)) % 12
		change := func(in []string) string {
			out := slices.Clone(in)
			switch random.Intn(3) {
			case 0:
				out[other] = "changed\nmore\n"
			case 1:
				out[other] = ""
			}
			return strings.Join(out, "")
		}
		edited := slices.Clone(lines)
		edited[mine] = "edited\n"
		state := random.Int63()
		random.Seed(state)
		now := change(lines)
		random.Seed(state)
		want := change(edited)
		got, err := Carry(strings.Join(lines, ""), now, lines[mine], "edited\n")
		if err != nil || got.Text != want {
			t.Fatalf("line %d edited, %d changed: %v\n%s\nwant\n%s", mine, other, err, got.Text, want)
		}
	}
}
