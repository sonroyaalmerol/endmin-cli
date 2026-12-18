package secrets_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
)

// classifying answers questions with answer and has the classifier rule with
// ruling, or fail when it is empty.
type classifying struct {
	mu      sync.Mutex
	ruling  string
	answer  string
	asked   []string
	classed []secrets.Case
}

func (o *classifying) HasUI() bool { return true }
func (o *classifying) Select(_ context.Context, title string, options []string) (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.asked = append(o.asked, title)
	for _, option := range options {
		if strings.HasPrefix(option, o.answer) {
			return option, true
		}
	}
	return options[0], true
}
func (o *classifying) AskSecret(context.Context, string) (string, bool) { return "", false }
func (o *classifying) Notify(string, string)                            {}
func (o *classifying) Go(fn func(context.Context)) bool {
	go fn(context.Background())
	return true
}
func (o *classifying) ClassifySecrets(_ context.Context, cases []secrets.Case) ([]secrets.Ruling, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.classed = append(o.classed, cases...)
	if o.ruling == "" {
		return nil, errors.New("no classifier")
	}
	rulings := make([]secrets.Ruling, len(cases))
	for i, c := range cases {
		rulings[i] = secrets.Ruling{ID: c.ID, Secret: o.ruling, Reason: "test"}
	}
	return rulings, nil
}

const (
	guessed = "db_password: Tr0ub4dorXk3pZ9qW\nother: 1\n"
	value   = "Tr0ub4dorXk3pZ9qW"
	format  = "export GH=ghp_0123456789abcdefghijklmnopqrstuvwxyz\n"
)

func screen(t *testing.T, o *classifying, text string) (string, *secrets.Keeper, string) {
	t.Helper()
	dir := t.TempDir()
	keeper := secrets.NewKeeper(o, dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return keeper.ToModel(t.Context(), modelio.Input{Source: "read_file config/app.yaml", Text: text}), keeper, dir
}

func TestTheClassifierClearsWhatIsPlainlyNoSecretWithoutSeeingIt(t *testing.T) {
	o := &classifying{ruling: "no"}
	out, _, dir := screen(t, o, guessed)
	if out != guessed || len(o.asked) != 0 {
		t.Fatalf("a string the classifier ruled out was hidden (%q) or asked about (%v)", out, o.asked)
	}
	if len(o.classed) != 1 {
		t.Fatalf("the classifier was asked about %d cases, want 1", len(o.classed))
	}
	c := o.classed[0]
	for _, field := range []string{c.Kind, c.Source, c.Looks, c.Context} {
		if strings.Contains(field, value) {
			t.Fatalf("the classifier saw the string itself in %q", field)
		}
	}
	if !strings.Contains(c.Context, "db_password: ‹THE STRING›") || !strings.Contains(c.Context, "other: 1") || !strings.Contains(c.Looks, "17 characters") {
		t.Fatalf("the classifier lacks the context: %+v", c)
	}
	if _, err := os.Stat(filepath.Join(dir, "not-secrets.json")); !os.IsNotExist(err) {
		t.Fatalf("the classifier's answer was remembered for later sessions: %v", err)
	}
}

func TestWhatTheClassifierDoesNotClearIsPutToTheUser(t *testing.T) {
	for name, ruling := range map[string]string{"a secret": "yes", "unsure": "unsure", "no classifier": ""} {
		t.Run(name, func(t *testing.T) {
			o := &classifying{ruling: ruling, answer: "Hide"}
			if out, _, _ := screen(t, o, guessed); strings.Contains(out, value) || len(o.asked) != 1 {
				t.Fatalf("out %q after %d questions; want it hidden after asking the user", out, len(o.asked))
			}
		})
	}
}

func TestAKnownFormatNeverReachesTheClassifier(t *testing.T) {
	o := &classifying{ruling: "no", answer: "Hide"}
	if out, _, _ := screen(t, o, format); strings.Contains(out, "ghp_") || len(o.classed) != 0 || len(o.asked) != 1 {
		t.Fatalf("out %q, %d cases classified, %d questions; want a GitHub token asked about, never classified", out, len(o.classed), len(o.asked))
	}
}
