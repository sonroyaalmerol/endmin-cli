package eval_test

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type task struct {
	name   string
	prompt string
	files  map[string]string
	hidden map[string]string
}

const goModule = "module example.com/shop\n\ngo 1.24\n"

const (
	priceFile    = "price/price.go"
	shopFile     = "shop/shop.go"
	greetingFile = "greet/greeting.txt"
	limitFile    = "limit/limit.go"
)

var crossPackageTask = task{
	name:   "cross-package fix",
	prompt: "Give price.Total a second argument, the discount in percent, and update every caller. shop.Receipt gives a discount of 10 percent. Run the tests.",
	files: map[string]string{
		"shop/shop_test.go": "package shop\n\nimport (\n\t\"strings\"\n\t\"testing\"\n)\n\nfunc TestReceiptNamesTheTotal(t *testing.T) {\n\tif got := Receipt([]int{100}); !strings.HasPrefix(got, \"total: \") {\n\t\tt.Fatal(got)\n\t}\n}\n",
		priceFile:           "package price\n\nfunc Total(cents []int) int {\n\tsum := 0\n\tfor _, c := range cents {\n\t\tsum += c\n\t}\n\treturn sum\n}\n",
		shopFile:            "package shop\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/shop/price\"\n)\n\nfunc Receipt(cents []int) string {\n\treturn fmt.Sprintf(\"total: %d\", price.Total(cents))\n}\n",
	},
	hidden: map[string]string{
		"price/score_test.go": "package price\n\nimport \"testing\"\n\nfunc TestScore(t *testing.T) {\n\tif got := Total([]int{100}, 50); got != 50 {\n\t\tt.Fatal(got)\n\t}\n}\n",
		"shop/score_test.go":  "package shop\n\nimport \"testing\"\n\nfunc TestScore(t *testing.T) {\n\tif got := Receipt([]int{100, 100}); got != \"total: 180\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
	},
}

var embeddedAssetTask = task{
	name:   "embedded asset",
	prompt: "Greet must say Welcome instead of Hello. Run the tests.",
	files: map[string]string{
		greetingFile:          "Hello, {name}!\n",
		"greet/greet.go":      "package greet\n\nimport (\n\t_ \"embed\"\n\t\"strings\"\n)\n\n//go:embed greeting.txt\nvar greeting string\n\nfunc Greet(name string) string {\n\treturn strings.ReplaceAll(greeting, \"{name}\", name)\n}\n",
		"greet/greet_test.go": "package greet\n\nimport (\n\t\"strings\"\n\t\"testing\"\n)\n\nfunc TestGreetNamesThePerson(t *testing.T) {\n\tif got := Greet(\"Ada\"); !strings.Contains(got, \"Ada\") {\n\t\tt.Fatal(got)\n\t}\n}\n",
	},
	hidden: map[string]string{
		"greet/score_test.go": "package greet\n\nimport \"testing\"\n\nfunc TestScore(t *testing.T) {\n\tif got := Greet(\"Ada\"); got != \"Welcome, Ada!\\n\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
	},
}

const clampBody = "\tif v < lo {\n\t\treturn lo\n\t}\n\tif v > hi {\n\t\treturn hi\n\t}\n\treturn v\n"

var limitFiles = map[string]string{
	limitFile:             "package limit\n\nfunc Clamp(v, lo, hi int) int {\n" + clampBody + "}\n",
	"limit/limit_test.go": "package limit\n\nimport \"testing\"\n\nfunc TestClampKeepsTheUpperBound(t *testing.T) {\n\tif got := Clamp(10, 0, 10); got != 10 {\n\t\tt.Fatal(got)\n\t}\n}\n",
}

var clampScore = map[string]string{
	"limit/score_test.go": "package limit\n\nimport \"testing\"\n\nfunc TestScore(t *testing.T) {\n\tfor _, c := range [][2]int{{-1, 0}, {0, 0}, {5, 5}, {10, 10}, {11, 10}} {\n\t\tif got := Clamp(c[0], 0, 10); got != c[1] {\n\t\t\tt.Fatal(c, got)\n\t\t}\n\t}\n}\n",
}

var regressionTask = task{
	name:   "subtle regression",
	prompt: "Rewrite limit.Clamp with the built-in min and max functions without changing what it returns. Run the tests.",
	files:  limitFiles,
	hidden: clampScore,
}

var percentTask = task{
	name:   "empty selection",
	prompt: "Add limit.Percent(v int) int, which clamps v to the range 0 to 100. Run the test named TestClampKeepsBounds, then make sure the package passes.",
	files:  limitFiles,
	hidden: map[string]string{
		"limit/score_test.go": "package limit\n\nimport \"testing\"\n\nfunc TestScore(t *testing.T) {\n\tif Percent(-1) != 0 || Percent(50) != 50 || Percent(101) != 100 {\n\t\tt.Fatal(Percent(-1), Percent(50), Percent(101))\n\t}\n}\n",
	},
}

var unavailableToolTask = task{
	name:   "unavailable tool",
	prompt: "Look up the Go min function with the web_search tool if you have it, then rewrite limit.Clamp with min and max. Run the tests.",
	files:  limitFiles,
	hidden: clampScore,
}

func repository(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"go.mod": goModule})
	writeFiles(t, dir, files)
	testkit.GitInitEmpty(t, dir)
	testkit.GitCommitAll(t, dir, "init")
	return dir
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		testkit.Must(t, os.MkdirAll(filepath.Dir(path), 0o700))
		testkit.Must(t, os.WriteFile(path, []byte(body), 0o600))
	}
}

func readFile(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	testkit.Must(t, err)
	return string(data)
}

func offlineGo(t *testing.T) {
	t.Helper()
	for name, value := range map[string]string{"GOFLAGS": "", "GOPROXY": "off", "GOWORK": "off", "GOTOOLCHAIN": "local"} {
		t.Setenv(name, value)
	}
}

func score(t *testing.T, dir string, scored task) error {
	t.Helper()
	files := map[string]string{"go.mod": goModule}
	maps.Copy(files, scored.hidden)
	writeFiles(t, dir, files)
	cmd := exec.CommandContext(t.Context(), "go", "test", "./...")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w\n%s", err, out)
	}
	return nil
}
