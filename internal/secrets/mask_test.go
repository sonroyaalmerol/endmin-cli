package secrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
)

type quietOperator struct {
	mu   sync.Mutex
	told []string
}

func (o *quietOperator) HasUI() bool                                             { return false }
func (o *quietOperator) Select(context.Context, string, []string) (string, bool) { return "", false }
func (o *quietOperator) AskSecret(context.Context, string) (string, bool)        { return "", false }
func (o *quietOperator) Go(func(context.Context)) bool                           { return false }
func (o *quietOperator) Notify(_, text string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.told = append(o.told, text)
}

func testKeeper(dir string) (*Keeper, *quietOperator) {
	o := &quietOperator{}
	return NewKeeper(o, dir, slog.New(slog.DiscardHandler)), o
}

func mask(v *Keeper, text string) string {
	return v.ToModel(context.Background(), modelio.Input{Text: text, Urgent: true})
}

// randomSecret uses every character a shell, JSON or a URL treats specially.
func randomSecret(r *rand.Rand) string {
	const all = `abcXYZ0123456789!"#$%&'()*+,-./:;<=>?@[\]^_` + "`" + `{|}~ é`
	runes := []rune(all)
	out := []rune{'k', runes[r.IntN(16)]}
	for range 10 + r.IntN(30) {
		out = append(out, runes[r.IntN(len(runes))])
	}
	return string(append(out, '7'))
}

// What is masked comes back byte for byte, in every form and any company, and
// masking twice changes nothing.
func TestMaskingUndoesWithoutLoss(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for round := range 400 {
		v, _ := testKeeper("")
		var values []string
		for n := range 1 + r.IntN(3) {
			value := randomSecret(r)
			if err := v.store(fmt.Sprintf("given%d", n), value); err != nil {
				t.Fatal(err)
			}
			values = append(values, value)
		}
		var text strings.Builder
		text.WriteString("DB_PASSWORD=Zx81-Quartz\nplain {{ .Values.x }} {{secret:documented}} ${HOME}\n")
		for _, value := range values {
			raw, err := json.Marshal(map[string]string{"v": value})
			if err != nil {
				t.Fatal(err)
			}
			b64 := base64.StdEncoding.EncodeToString([]byte(value))
			for _, part := range []string{value, value + value, string(raw), b64, strings.TrimRight(b64, "="), base64.URLEncoding.EncodeToString([]byte(value)), "http://h/?q=" + url.QueryEscape(value), "http://h/" + url.PathEscape(value)} {
				text.WriteString(part + "\nend\n")
			}
		}
		masked := mask(v, text.String())
		for _, value := range append(values, "Zx81-Quartz") {
			if strings.Contains(masked, value) || strings.Contains(masked, base64.StdEncoding.EncodeToString([]byte(value))) {
				t.Fatalf("round %d: %q shows in\n%s", round, value, masked)
			}
		}
		if again := mask(v, masked); again != masked {
			t.Fatalf("round %d: masked twice\n%s\nis\n%s", round, masked, again)
		}
		back, err := v.FromModel(modelio.Output{Text: masked})
		if err != nil || back != text.String() {
			t.Fatalf("round %d: %v\n got %q\nwant %q", round, err, back, text.String())
		}
	}
}

func TestASecretThatIsAWordDoesNotGarblePlaceholders(t *testing.T) {
	v, _ := testKeeper("")
	for name, value := range map[string]string{"one": "secret", "two": "pass", "three": "ghp-7Kq2Lm9Xw4"} {
		if err := v.store(name, value); err != nil {
			t.Fatal(err)
		}
	}
	const text = "secret pass ghp-7Kq2Lm9Xw4 secret"
	masked := mask(v, mask(v, text))
	if masked != "{{secret:one}} {{secret:two}} {{secret:three}} {{secret:one}}" {
		t.Fatalf("masked %q", masked)
	}
	if back, err := v.FromModel(modelio.Output{Text: masked}); err != nil || back != text {
		t.Fatalf("back %q, %v", back, err)
	}
}

const configured = "PORT=80\nDB_PASSWORD=tr0ub4dor-3x\n"

func TestAPlaceholderOutlivesARestart(t *testing.T) {
	dir := t.TempDir()
	before, _ := testKeeper(dir)
	masked := mask(before, configured)
	after, _ := testKeeper(dir)
	if back, err := after.FromModel(modelio.Output{Text: masked, Current: configured}); err != nil || back != configured {
		t.Fatalf("from the file itself: %q, %v", back, err)
	}
	if out, err := after.FromModel(modelio.Output{Text: masked, File: "other"}); err == nil {
		t.Fatalf("a placeholder nobody knows was written: %q", out)
	}
	if again := mask(after, configured); again != masked {
		t.Fatalf("the placeholder changed from %q to %q", masked, again)
	}
	if back, err := after.FromModel(modelio.Output{Text: masked}); err != nil || back != configured {
		t.Fatalf("after reading it again: %q, %v", back, err)
	}
	key, err := os.ReadFile(filepath.Join(dir, markKeyFile))
	if err != nil || len(key) != keyBytes {
		t.Fatalf("key of %d bytes, %v", len(key), err)
	}
}

func TestSessionsThatStartTogetherShareTheKey(t *testing.T) {
	dir := t.TempDir()
	marks := make([]string, 16)
	var wg sync.WaitGroup
	for i := range marks {
		wg.Go(func() { v, _ := testKeeper(dir); marks[i] = mask(v, configured) })
	}
	wg.Wait()
	for _, m := range marks {
		if m != marks[0] {
			t.Fatalf("%q and %q", m, marks[0])
		}
	}
}

func TestWhatModelsMakeOfAPlaceholder(t *testing.T) {
	v, _ := testKeeper("")
	masked := mask(v, configured)
	token := placeholderRegex.FindString(masked)
	for _, written := range []string{
		strings.ToUpper(token), strings.NewReplacer("{{", "{{ ", "}}", " }}", ":", ": ").Replace(token),
		"{{secret:db_password}}",
	} {
		if back, err := v.FromModel(modelio.Output{Text: "x=" + written, Current: configured}); err != nil || back != "x=tr0ub4dor-3x" {
			t.Errorf("%s gave %q, %v", written, back, err)
		}
	}
	for _, own := range []string{"{{secret:db_password}}", "{{secret:NAME}}", "{{ secret }}", "{{secret:api_key}}"} {
		if back, err := v.FromModel(modelio.Output{Text: own, Current: configured + own}); err != nil || back != own {
			t.Errorf("the file's own %s became %q, %v", own, back, err)
		}
	}
}

func TestTheHarnessKeysGoNowhereNew(t *testing.T) {
	v, _ := testKeeper("")
	v.Protect("provider key", "plainlookingkeyvalue")
	masked := mask(v, "KEY=plainlookingkeyvalue")
	if out, err := v.FromModel(modelio.Output{Text: masked, File: "x"}); err == nil {
		t.Fatalf("written: %q", out)
	}
	if out, err := v.FromModel(modelio.Output{Text: masked, Current: "a plainlookingkeyvalue"}); err != nil || out != "KEY=plainlookingkeyvalue" {
		t.Fatalf("in its own file: %q, %v", out, err)
	}
}

func TestTheUserHearsOnceOfAValueInANewFile(t *testing.T) {
	v, o := testKeeper("")
	masked := mask(v, configured)
	for range 2 {
		if _, err := v.FromModel(modelio.Output{Text: masked, File: "main.go"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := v.FromModel(modelio.Output{Text: masked, File: ".env", Current: configured}); err != nil {
		t.Fatal(err)
	}
	if len(o.told) != 1 || !strings.Contains(o.told[0], "main.go") || strings.Contains(o.told[0], "tr0ub4dor") {
		t.Fatalf("told %q", o.told)
	}
}

func TestAKeyReadWithLineNumbersIsRestoredWithoutThem(t *testing.T) {
	v, _ := testKeeper("")
	key := "-----BEGIN RSA " + "PRIVATE KEY-----\n" + strings.Repeat("MIIEpAIBAAKCAQEA7bq1xZ0cMIIEpAIBAAKCAQEA7bq1xZ0c\n", 6) + "-----END RSA " + "PRIVATE KEY-----"
	lines := strings.Split(key, "\n")
	for i, line := range lines {
		lines[i] = fmt.Sprintf("%d\t%s", i+1, line)
	}
	masked := mask(v, strings.Join(lines, "\n"))
	token := placeholderRegex.FindString(masked)
	if back, err := v.FromModel(modelio.Output{Text: token}); err != nil || back != key {
		t.Fatalf("masked %q came back as %q, %v", masked, back, err)
	}
}

// Every way of quoting gives a program exactly the value, whatever is in it.
func TestAShellGetsExactlyTheValue(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("needs bash")
	}
	r := rand.New(rand.NewPCG(3, 4))
	const token = "{{secret:pw}}"
	for round := range 12 {
		value := randomSecret(r)
		v, _ := testKeeper("")
		if err := v.store("pw", value); err != nil {
			t.Fatal(err)
		}
		for script, want := range map[string]string{
			"printf %s " + token:                                          value,
			"printf %s a" + token + "b":                                   "a" + value + "b",
			`printf %s "a ` + token + ` b"`:                               "a " + value + " b",
			"printf %s 'a " + token + " $b'":                              "a " + value + " $b",
			`printf %s $'a\t` + token + `\tb'`:                            "a\t" + value + "\tb",
			`x=` + token + `; printf %s "$x"`:                             value,
			`printf %s "$(printf %s '` + token + `')"`:                    value,
			`printf %s "$(printf %s "` + token + `")"`:                    value,
			"cat <<EOF\n" + token + " $((1+1))\nEOF":                      value + " 2\n",
			"cat <<'EOF'\n" + token + " $((1+1))\nEOF":                    value + " $((1+1))\n",
			"printf %s \"it's " + token + "\"; printf %s '" + token + "'": "it's " + value + value,
		} {
			filler, err := shell.NewFiller(shell.Sh, script)
			if err != nil {
				t.Fatal(err)
			}
			filled, err := v.FromModel(modelio.Output{Text: script, Fill: func(at int, value string) (string, error) { return filler.Fill(at, "FILLED", value) }})
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(bash, "-c", filled)
			cmd.Env = append(os.Environ(), "FILLED="+value)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if out, err := cmd.Output(); err != nil || string(out) != want {
				t.Fatalf("round %d: %s\nfilled: %s\n got %q %v %s\nwant %q", round, script, filled, out, err, &stderr, want)
			}
		}
	}
}

func FuzzMasking(f *testing.F) {
	f.Add("k3y-9fA2bC7dQ", "password: %s and {{secret:x}}")
	f.Add("secret", "{{secret:%s}} secret")
	f.Fuzz(func(t *testing.T, value, text string) {
		v, _ := testKeeper("")
		if v.store("given", value) != nil || strings.Contains(value, "{{") || regexp.MustCompile(`(?i)\{\{\s*secret`).MatchString(text) {
			t.Skip()
		}
		text = strings.ReplaceAll(text, "%s", value)
		masked := mask(v, text)
		if back, err := v.FromModel(modelio.Output{Text: masked}); err != nil || back != text {
			t.Fatalf("%q masked %q came back as %q, %v", text, masked, back, err)
		}
	})
}

func TestNamesNeverMeanTwoThings(t *testing.T) {
	v, _ := testKeeper("")
	long := "n" + strings.Repeat("a", 63)
	for name, value := range map[string]string{"api": "a b/c&d-1234", "api_url": "other-value-55", long: "third value/77"} {
		if err := v.store(name, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.store("api__url", "whatever-1"); err == nil {
		t.Fatal("a name that reads as a form of another was taken")
	}
	text := url.QueryEscape("a b/c&d-1234") + " other-value-55 " + url.QueryEscape("third value/77")
	masked := mask(v, mask(v, text))
	if back, err := v.FromModel(modelio.Output{Text: masked}); err != nil || back != text || strings.Contains(masked, "third") {
		t.Fatalf("%q came back as %q, %v", masked, back, err)
	}
}

func TestANewValueOfANameDoesNotChangeTheOldOne(t *testing.T) {
	v, _ := testKeeper("")
	for _, value := range []string{"old-value-1", "new-value-2"} {
		if err := v.store("pw", value); err != nil {
			t.Fatal(err)
		}
	}
	const text = "old-value-1 new-value-2"
	masked := mask(v, text)
	if back, err := v.FromModel(modelio.Output{Text: masked}); err != nil || back != text || strings.Contains(masked, "value") {
		t.Fatalf("%q came back as %q, %v", masked, back, err)
	}
	if value, ok := v.Value("pw"); !ok || value != "new-value-2" {
		t.Fatalf("Value = %q, %v", value, ok)
	}
}

func TestAnEnteredSecretOfAnEarlierSessionIsAskedForAgain(t *testing.T) {
	dir := t.TempDir()
	before, _ := testKeeper(dir)
	if err := before.store("db_pw", "tr0ub4dor-3x"); err != nil {
		t.Fatal(err)
	}
	after, _ := testKeeper(dir)
	if out, err := after.FromModel(modelio.Output{Text: "pw={{secret:db_pw}}", File: "x"}); err == nil {
		t.Fatalf("written: %q", out)
	}
	names, err := os.ReadFile(filepath.Join(dir, namesFile))
	if err != nil || strings.Contains(string(names), "tr0ub4dor") {
		t.Fatalf("names %s, %v", names, err)
	}
}
