package program_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/gorun"
)

const helperMode = "parity-helper"

var constructs = []string{
	"ampersand and nohup",
	"and, semicolon, or and the last exit code",
	"cd into a directory and run",
	"command -v",
	"diff of two process substitutions",
	"env assignment and venv activation",
	"flags reach the program unexpanded",
	"globs, find, rm, mv, cp, mkdir and in-place sed",
	"grep, head, tail, wc, sort, awk and jq pipes",
	"heredoc, pipe in and input redirect",
	"loops, xargs and command substitution",
	"mktemp",
	"output redirects and tee",
	"time",
	"timeout",
}

type parityRow struct {
	Construct string            `json:"construct"`
	Files     map[string]string `json:"files"`
	Programs  []string          `json:"programs"`
	Steps     []parityStep      `json:"steps"`
	Leaves    map[string]string `json:"leaves"`
	Removes   []string          `json:"removes"`
}

type parityStep struct {
	Tool      string                     `json:"tool"`
	Script    string                     `json:"script"`
	Args      map[string]json.RawMessage `json:"args"`
	Want      []string                   `json:"want"`
	WantError []string                   `json:"wantError"`
}

func TestMain(m *testing.M) {
	sandbox.Main()
	gorun.Main()
	if len(os.Args) > 2 && os.Args[1] == helperMode {
		os.Exit(helperProgram(os.Args[2], os.Args[3:]))
	}
	os.Exit(m.Run())
}

func helperProgram(verb string, args []string) int {
	var err error
	switch verb {
	case "args":
		for _, arg := range args {
			if _, err = fmt.Print(arg, "|"); err != nil {
				break
			}
		}
	case "env":
		_, err = fmt.Println(args[0] + "=" + os.Getenv(args[0]))
	case "cat":
		err = copyInput(args)
	case "noisy":
		if _, err = fmt.Fprintln(os.Stderr, "noisy warning"); err != nil {
			break
		}
		for _, path := range args {
			if err = copyInput([]string{path}); err != nil {
				break
			}
		}
	case "exit":
		code, parseErr := strconv.Atoi(args[0])
		if parseErr == nil {
			return code
		}
		err = parseErr
	case "serve":
		err = copyInput(args[:1])
		if err == nil {
			_, err = fmt.Println(args[1] + "=" + os.Getenv(args[1]) + "\nready")
		}
		time.Sleep(time.Minute)
	case "sleep":
		time.Sleep(time.Minute)
	default:
		err = fmt.Errorf("unknown helper verb %q", verb)
	}
	if err == nil {
		return 0
	}
	if _, printErr := fmt.Fprintln(os.Stderr, err); printErr != nil {
		return 3
	}
	return 2
}

func copyInput(paths []string) error {
	if len(paths) == 0 {
		_, err := io.Copy(os.Stdout, os.Stdin)
		return err
	}
	content, err := os.ReadFile(paths[0])
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(content)
	return err
}

func readRows(t *testing.T) []parityRow {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "parity.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []parityRow
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rows); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.Construct)
		if len(row.Steps) == 0 {
			t.Fatalf("%s has no steps, want at least one to prove it", row.Construct)
		}
		for _, step := range row.Steps {
			if len(step.Want)+len(step.WantError) == 0 {
				t.Fatalf("%s: a %s step expects nothing, want want or wantError", row.Construct, step.Tool)
			}
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, constructs) {
		t.Fatalf("parity.json covers %q, want %q", names, constructs)
	}
	return rows
}

func stepArguments(t *testing.T, step parityStep, helper, root string) json.RawMessage {
	t.Helper()
	if step.Script != "" {
		code, err := os.ReadFile(filepath.Join("testdata", step.Script))
		if err != nil {
			t.Fatal(err)
		}
		if step.Args["code"], err = json.Marshal(string(code)); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.Marshal(step.Args)
	if err != nil {
		t.Fatal(err)
	}
	return json.RawMessage(strings.NewReplacer("{helper}", helper, "{root}", filepath.ToSlash(root)).Replace(string(raw)))
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func installPrograms(t *testing.T, root, executable string, names []string) string {
	t.Helper()
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	for _, name := range append(names, helperMode) {
		binary, err := os.ReadFile(executable)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, filepath.FromSlash(name)+suffix)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, binary, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.ToSlash(filepath.Join(root, helperMode+suffix))
}

func TestEveryBashConstructHasAnEquivalentWithoutBash(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	for _, row := range readRows(t) {
		t.Run(row.Construct, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, row.Files)
			helper := installPrograms(t, root, executable, row.Programs)
			jobs := toolloop.NewBackground()
			t.Cleanup(func() {
				if err := jobs.Close(); err != nil {
					t.Error(err)
				}
			})
			tools, err := toolloop.WorkspaceTools(root, toolloop.WithBackground(jobs))
			if err != nil {
				t.Fatal(err)
			}
			run := func(ctx context.Context, name string, args json.RawMessage) (string, error) {
				at := slices.IndexFunc(tools, func(tool toolloop.Tool) bool { return tool.Name == name })
				if at < 0 {
					return "", fmt.Errorf("%w: %s", toolloop.ErrUnknownTool, name)
				}
				return tools[at].Run(ctx, args)
			}
			ctx := toolloop.WithScriptHost(t.Context(), func(ctx context.Context, name string, args json.RawMessage) (string, int, error) {
				out, err := run(ctx, name, args)
				return out, 0, err
			})
			for _, step := range row.Steps {
				out, err := run(ctx, step.Tool, stepArguments(t, step, helper, root))
				message := ""
				if err != nil {
					message = err.Error()
				}
				if (err != nil) != (len(step.WantError) > 0) {
					t.Fatalf("%s gave %q with error %v, want an error only when wantError is set", step.Tool, out, err)
				}
				for _, want := range step.WantError {
					if !strings.Contains(message, want) {
						t.Fatalf("%s failed with %q, want it to hold %q", step.Tool, message, want)
					}
				}
				for _, want := range step.Want {
					if !strings.Contains(out, want) {
						t.Fatalf("%s gave %q, want it to hold %q", step.Tool, out, want)
					}
				}
			}
			for name, want := range row.Leaves {
				got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
				if err != nil || string(got) != want {
					t.Errorf("%s holds %q with error %v, want %q", name, got, err, want)
				}
			}
			for _, name := range row.Removes {
				if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(name))); !os.IsNotExist(err) {
					t.Errorf("stat of %s gave %v, want the file gone", name, err)
				}
			}
		})
	}
}

func TestScriptRunReturnsStdoutThatReadsLikeAReportVerbatim(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	const printed = "before\nexit code: 5\nafter"
	writeFiles(t, root, map[string]string{"report.txt": printed})
	tools, err := toolloop.WorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	named := func(name string) toolloop.Tool {
		return tools[slices.IndexFunc(tools, func(tool toolloop.Tool) bool { return tool.Name == name })]
	}
	ctx := toolloop.WithScriptHost(t.Context(), func(ctx context.Context, name string, args json.RawMessage) (string, int, error) {
		out, err := named(name).Run(ctx, args)
		return out, 0, err
	})
	args, err := json.Marshal(struct {
		Code string   `json:"code"`
		Args []string `json:"args"`
	}{
		Code: "out, code, err := run(os.Args[1], \"parity-helper\", \"cat\", \"report.txt\")\nfmt.Printf(\"%q %d %v\", out, code, err)",
		Args: []string{installPrograms(t, root, executable, nil)},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := named(toolloop.RunScriptToolName).Run(ctx, args)
	if want := fmt.Sprintf("%q 0 <nil>", printed); err != nil || !strings.HasPrefix(got, want+"\n") {
		t.Fatalf("run_script = %q with error %v, want run to give %s", got, err, want)
	}
}
