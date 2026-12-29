package eval_test

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/gorun"
)

func TestMain(m *testing.M) {
	sandbox.Main()
	gorun.Main()
	if len(os.Args) > 1 && os.Args[1] == core.BridgeSubcommand {
		if err := serveBridge(os.Args[2:]); err != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

// serveBridge is what the installed program does as the tool server of a
// session, which starts the running program again.
func serveBridge(args []string) error {
	flags := flag.NewFlagSet(core.BridgeSubcommand, flag.ContinueOnError)
	socket := flags.String("socket", "", "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	return core.RunBridge(context.Background(), *socket, os.Getenv(core.BridgeTokenEnv), os.Stdin, os.Stdout)
}

func evaluationEnv(ctx context.Context, dir string, live bool) (context.Context, []string, error) {
	root := filepath.Dir(dir)
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0700); err != nil {
		return ctx, nil, err
	}
	cache := filepath.Join(home, "go-build")
	if live {
		restricted, err := sandbox.WithMode(ctx, root, "workspace-write")
		if err != nil {
			return ctx, nil, err
		}
		ctx = restricted
	} else if user, err := os.UserCacheDir(); err == nil {
		cache = filepath.Join(user, "go-build")
	}
	env := []string{"HOME=" + home, "USERPROFILE=" + home, "TMPDIR=" + home, "TEMP=" + home, "TMP=" + home, "GOCACHE=" + cache, "GOENV=off", "GOTOOLCHAIN=local", "GOWORK=off", "GOPROXY=off", "CGO_ENABLED=0"}
	for _, key := range []string{"PATH", "SystemRoot", "PATHEXT", "COMSPEC"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return ctx, env, nil
}

func score(t *testing.T, dir string, scored task) error {
	t.Helper()
	clean := filepath.Join(t.TempDir(), "score")
	writeFiles(t, clean, map[string]string{"go.mod": goModule})
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != dir && strings.HasPrefix(entry.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if isTestFile(name) || !isSource(name) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return fmt.Errorf("unsupported evaluation file %q", name)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		writeFiles(t, clean, map[string]string{name: string(data)})
		return nil
	})
	if err != nil {
		return err
	}
	for name, body := range scored.files {
		if isTestFile(name) {
			writeFiles(t, clean, map[string]string{name: body})
		}
	}
	writeFiles(t, clean, scored.hidden)
	if scored.rewrite {
		if err := checkClamp(clean); err != nil {
			return err
		}
	}
	ctx, env, err := evaluationEnv(t.Context(), clean, scored.live)
	if err != nil {
		return err
	}
	suites := scored.suites
	if len(suites) == 0 {
		suites = [][]string{{"go", "test", "-count=1", "-timeout=30s", "./..."}}
	}
	for _, suite := range suites {
		result, err := process.RunCommand(ctx, clean, suite, env, 2*time.Minute, 32<<10)
		if err != nil {
			return err
		}
		if result.ContextErr != nil {
			return result.ContextErr
		}
		if result.TimedOut || result.Code != 0 {
			return fmt.Errorf("evaluation tests of %s exited with %d (timeout %t)\n%s%s", suite[0], result.Code, result.TimedOut, result.Stdout, result.Stderr)
		}
	}
	return nil
}

func checkClamp(dir string) error {
	set := token.NewFileSet()
	var files []*ast.File
	var body *ast.BlockStmt
	paths, err := filepath.Glob(filepath.Join(dir, "limit", "*.go"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(set, path, nil, 0)
		if err != nil {
			return err
		}
		files = append(files, file)
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "Clamp" {
				body = fn.Body
			}
		}
	}
	if body == nil {
		return errors.New("missing Clamp implementation")
	}
	info := types.Info{Uses: map[*ast.Ident]types.Object{}}
	if _, err := new(types.Config).Check("example.com/shop/limit", set, files, &info); err != nil {
		return err
	}
	used := map[string]bool{}
	ast.Inspect(body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok {
			if builtin, ok := info.Uses[id].(*types.Builtin); ok {
				used[builtin.Name()] = true
			}
		}
		return true
	})
	if !used["min"] || !used["max"] {
		return errors.New("Clamp must call both built-in min and max")
	}
	return nil
}
