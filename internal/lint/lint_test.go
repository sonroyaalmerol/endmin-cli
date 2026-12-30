package lint

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

const modulePath = "github.com/sonroyaalmerol/endmin-cli"

var allow = map[string]string{
	"internal/agent/acp/conn.go:Conn.Wait:R6":                           "bounded by the conn read and write loops",
	"internal/ui/daemon/client/screen.go:Client.RPC:R6":                 "os.Stdin cannot be unblocked; the process exits after",
	"internal/workflow/types/declared/servers.go:connect:R3":            "a driver is built without a context; each request has the time limit of its server",
	"core/core.go:New:R3":                                               "New has no context; trace setup starts from a background context",
	"core/run.go:Run.Close:R6":                                          "done closer bounded by the run wg",
	"internal/llm/mcp/server.go:Serve:R6":                               "bounded by the session, which Serve closes before it returns",
	"internal/base/jsonrpc/conn.go:NewConn:R3":                          "a connection outlives the call that opens it and ends with its stream",
	"internal/workflow/external/process.go:childProcess.callTimeout:R3": "describing and closing a driver have no context; the call has a time limit",
	"internal/ui/daemon/rpc/rpc.go:Server.stop:R6":                      "done closer bounded by the handler wg",
	"core/internal/toolbridge/bridge.go:RunBridge:R6":                   "os.Stdin cannot be unblocked; the result is drained on return",
	"core/internal/toolbridge/bridge.go:Bridge.Close:R6":                "done closer bounded by the bridge wg",
	"core/workflow.go:Host.Close:R6":                                    "done closer bounded by the host wg",
	"internal/llm/toolloop/gorun/frame.go:frameSink.take:R5":            "buffered call queue drained by serveHost until the child exits",
}

type violation struct {
	pos  token.Position
	fn   string
	rule string
}

type bufInfo struct {
	make ast.Node
	cap  int64
}

type analyzer struct {
	fset     *token.FileSet
	info     *types.Info
	errType  types.Type
	errIface *types.Interface
	buffered map[types.Object]bufInfo
	sends    map[types.Object]int64
	parents  map[ast.Node]ast.Node
	body     ast.Node
	hasGoto  bool
}

func newAnalyzer(fset *token.FileSet, info *types.Info) *analyzer {
	errType := types.Universe.Lookup("error").Type()
	iface, ok := errType.Underlying().(*types.Interface)
	if !ok {
		panic("error is not an interface type")
	}
	return &analyzer{fset: fset, info: info, errType: errType, errIface: iface}
}

type inspector struct {
	stack []ast.Node
	fn    func(ast.Node, []ast.Node)
}

func (i *inspector) Visit(n ast.Node) ast.Visitor {
	if n == nil {
		i.stack = i.stack[:len(i.stack)-1]
		return nil
	}
	i.fn(n, i.stack)
	i.stack = append(i.stack, n)
	return i
}

func (a *analyzer) scanFile(file *ast.File, rel string) []violation {
	var out []violation
	isMain := file.Name != nil && file.Name.Name == "main"
	a.parents = parentMap(file)
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			a.collect(d)
			a.scan(d, funcName(d), isMain, &out)
		case *ast.GenDecl:
			a.buffered = nil
			a.body = nil
			a.hasGoto = false
			a.scan(d, "", isMain, &out)
		}
	}
	return out
}

func parentMap(root ast.Node) map[ast.Node]ast.Node {
	parents := map[ast.Node]ast.Node{}
	walk := &inspector{fn: func(n ast.Node, stack []ast.Node) {
		if len(stack) > 0 {
			parents[n] = stack[len(stack)-1]
		}
	}}
	ast.Walk(walk, root)
	return parents
}

func (a *analyzer) scan(root ast.Node, fn string, isMain bool, out *[]violation) {
	report := func(n ast.Node, rule string) {
		*out = append(*out, violation{pos: a.fset.Position(n.Pos()), fn: fn, rule: rule})
	}
	walk := &inspector{fn: func(n ast.Node, stack []ast.Node) {
		switch s := n.(type) {
		case *ast.AssignStmt:
			a.checkAssign(s, report)
		case *ast.ExprStmt:
			a.checkCallResult(s.X, report)
		case *ast.DeferStmt:
			a.checkCallResult(s.Call, report)
		case *ast.GoStmt:
			a.checkCallResult(s.Call, report)
			if !a.tracked(s, stack) {
				report(s, "R6")
			}
		case *ast.SelectorExpr:
			if !isMain && a.isContextGlobal(s) {
				report(s, "R3")
			}
		case *ast.CallExpr:
			a.checkTimeCall(s, stack, report)
		case *ast.SendStmt:
			a.checkSend(s, stack, report)
		case *ast.UnaryExpr:
			a.checkReceive(s, stack, report)
		}
	}}
	ast.Walk(walk, root)
}

func (a *analyzer) checkAssign(s *ast.AssignStmt, report func(ast.Node, string)) {
	blanks := 0
	for _, lhs := range s.Lhs {
		if id, ok := lhs.(*ast.Ident); ok && id.Name == "_" {
			blanks++
		}
	}
	if blanks == 0 {
		return
	}
	if blanks == len(s.Lhs) && containsCall(s.Rhs) {
		report(s, "R1")
		return
	}
	for i, lhs := range s.Lhs {
		id, ok := lhs.(*ast.Ident)
		if !ok || id.Name != "_" {
			continue
		}
		if a.rhsIsError(s, i) {
			report(lhs, "R1")
			return
		}
	}
}

func containsCall(exprs []ast.Expr) bool {
	found := false
	for _, expr := range exprs {
		ast.Inspect(expr, func(n ast.Node) bool {
			if _, ok := n.(*ast.CallExpr); ok {
				found = true
			}
			return !found
		})
	}
	return found
}

func (a *analyzer) rhsIsError(s *ast.AssignStmt, i int) bool {
	if len(s.Rhs) == 1 {
		tv, ok := a.info.Types[s.Rhs[0]]
		if !ok {
			return false
		}
		if tuple, ok := tv.Type.(*types.Tuple); ok {
			if i >= tuple.Len() {
				return false
			}
			return a.isError(tuple.At(i).Type())
		}
		if i != 0 {
			return false
		}
		return a.isError(tv.Type)
	}
	if i >= len(s.Rhs) {
		return false
	}
	return a.isError(a.info.Types[s.Rhs[i]].Type)
}

func (a *analyzer) checkCallResult(x ast.Expr, report func(ast.Node, string)) {
	call, ok := x.(*ast.CallExpr)
	if !ok {
		return
	}
	tv, ok := a.info.Types[call]
	if !ok {
		return
	}
	if tuple, ok := tv.Type.(*types.Tuple); ok {
		for v := range tuple.Variables() {
			if a.isError(v.Type()) {
				report(call, "R2")
				return
			}
		}
		return
	}
	if a.isError(tv.Type) {
		report(call, "R2")
	}
}

func (a *analyzer) isContextGlobal(sel *ast.SelectorExpr) bool {
	if sel.Sel.Name != "Background" && sel.Sel.Name != "TODO" {
		return false
	}
	fn, ok := a.info.Uses[sel.Sel].(*types.Func)
	if !ok {
		return false
	}
	if fn.Pkg() == nil || fn.Pkg().Path() != "context" {
		return false
	}
	return fn.Name() == sel.Sel.Name
}

func (a *analyzer) checkTimeCall(call *ast.CallExpr, stack []ast.Node, report func(ast.Node, string)) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || a.packagePath(sel.X) != "time" {
		return
	}
	switch sel.Sel.Name {
	case "Sleep":
		report(call, "R4")
	case "After", "Tick":
		if !a.guardedByDone(stack) {
			report(call, "R4")
		}
	}
}

func (a *analyzer) packagePath(x ast.Expr) string {
	id, ok := x.(*ast.Ident)
	if !ok {
		return ""
	}
	pkg, ok := a.info.Uses[id].(*types.PkgName)
	if !ok {
		return ""
	}
	return pkg.Imported().Path()
}

func (a *analyzer) guardedByDone(stack []ast.Node) bool {
	for i, s := range slices.Backward(stack) {
		clause, ok := s.(*ast.CommClause)
		if !ok {
			continue
		}
		sel := enclosingSelect(stack[:i])
		if sel == nil {
			return false
		}
		for _, other := range sel.Body.List {
			other, ok := other.(*ast.CommClause)
			if !ok || other == clause {
				continue
			}
			if receivesDone(other) {
				return true
			}
		}
		return false
	}
	return false
}

func enclosingSelect(stack []ast.Node) *ast.SelectStmt {
	for _, s := range slices.Backward(stack) {
		if sel, ok := s.(*ast.SelectStmt); ok {
			return sel
		}
	}
	return nil
}

func receivesDone(clause *ast.CommClause) bool {
	expr, ok := clause.Comm.(*ast.ExprStmt)
	if !ok {
		return false
	}
	unary, ok := expr.X.(*ast.UnaryExpr)
	if !ok || unary.Op != token.ARROW {
		return false
	}
	return isDoneCall(unary.X)
}

func isDoneCall(x ast.Expr) bool {
	call, ok := x.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Done"
}

func (a *analyzer) checkSend(s *ast.SendStmt, stack []ast.Node, report func(ast.Node, string)) {
	if inCommClause(stack) {
		return
	}
	if a.bufferedSendExempt(s, stack) {
		return
	}
	report(s, "R5")
}

func (a *analyzer) checkReceive(u *ast.UnaryExpr, stack []ast.Node, report func(ast.Node, string)) {
	if u.Op != token.ARROW || !a.isReceiveStatement(u, stack) {
		return
	}
	if isDoneCall(u.X) || inCommClause(stack) {
		return
	}
	report(u, "R5")
}

func (a *analyzer) bufferedSendExempt(s *ast.SendStmt, stack []ast.Node) bool {
	id, ok := s.Chan.(*ast.Ident)
	if !ok {
		return false
	}
	obj := a.info.Uses[id]
	info, ok := a.buffered[obj]
	if !ok || a.hasGoto || a.sends[obj] > info.cap {
		return false
	}
	for i, n := range stack {
		switch node := n.(type) {
		case *ast.ForStmt:
			if !nodeContains(node.Body, info.make) {
				return false
			}
		case *ast.RangeStmt:
			if !nodeContains(node.Body, info.make) {
				return false
			}
		case *ast.FuncLit:
			if nodeContains(node.Body, info.make) {
				continue
			}
			if i == 0 {
				return false
			}
			call, ok := stack[i-1].(*ast.CallExpr)
			if !ok {
				return false
			}
			if call.Fun == ast.Expr(node) {
				continue
			}
			if !a.waitGroupGo(call, node) {
				return false
			}
		}
	}
	return !a.escapes(obj)
}

func (a *analyzer) waitGroupGo(call *ast.CallExpr, lit *ast.FuncLit) bool {
	if len(call.Args) != 1 || call.Args[0] != ast.Expr(lit) {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Go" {
		return false
	}
	return a.isWaitGroup(sel.X)
}

func nodeContains(parent, child ast.Node) bool {
	if parent == nil || child == nil {
		return false
	}
	return child.Pos() >= parent.Pos() && child.End() <= parent.End()
}

func (a *analyzer) escapes(obj types.Object) bool {
	if a.body == nil || obj == nil {
		return true
	}
	escaped := false
	ast.Inspect(a.body, func(n ast.Node) bool {
		if n == nil || escaped {
			return false
		}
		id, ok := n.(*ast.Ident)
		if !ok || a.info.Uses[id] != obj {
			return true
		}
		escaped = a.escapesAt(id)
		return !escaped
	})
	return escaped
}

func (a *analyzer) escapesAt(id *ast.Ident) bool {
	var expr ast.Expr = id
	parent := a.parents[expr]
	for {
		paren, ok := parent.(*ast.ParenExpr)
		if !ok {
			break
		}
		expr = paren
		parent = a.parents[expr]
	}
	switch parent := parent.(type) {
	case *ast.CallExpr:
		if slices.Contains(parent.Args, expr) {
			return !a.isSafeBuiltin(parent.Fun)
		}
		return false
	case *ast.AssignStmt:
		return slices.Contains(parent.Rhs, expr)
	case *ast.ValueSpec:
		return slices.Contains(parent.Values, expr)
	case *ast.SendStmt:
		return parent.Value == expr
	case *ast.KeyValueExpr:
		return parent.Value == expr
	case *ast.CompositeLit, *ast.ReturnStmt:
		return true
	case *ast.UnaryExpr:
		return parent.Op == token.AND
	}
	return false
}

func (a *analyzer) isSafeBuiltin(fun ast.Expr) bool {
	id, ok := fun.(*ast.Ident)
	if !ok {
		return false
	}
	switch id.Name {
	case "close", "len", "cap":
		_, ok := a.info.Uses[id].(*types.Builtin)
		return ok
	}
	return false
}

func (a *analyzer) isReceiveStatement(u *ast.UnaryExpr, stack []ast.Node) bool {
	if len(stack) == 0 {
		return false
	}
	switch parent := stack[len(stack)-1].(type) {
	case *ast.ExprStmt:
		return parent.X == u
	case *ast.AssignStmt:
		for _, rhs := range parent.Rhs {
			if rhs == u {
				return true
			}
		}
	}
	return false
}

func inCommClause(stack []ast.Node) bool {
	for i, s := range slices.Backward(stack) {
		if _, ok := s.(*ast.CommClause); !ok {
			continue
		}
		sel := enclosingSelect(stack[:i])
		return sel != nil && selectExempt(sel)
	}
	return false
}

func selectExempt(sel *ast.SelectStmt) bool {
	clauses := 0
	for _, item := range sel.Body.List {
		clause, ok := item.(*ast.CommClause)
		if !ok {
			continue
		}
		if clause.Comm == nil {
			return true
		}
		clauses++
	}
	return clauses >= 2
}

func (a *analyzer) collect(fd *ast.FuncDecl) {
	a.buffered = map[types.Object]bufInfo{}
	a.sends = map[types.Object]int64{}
	a.body = nil
	a.hasGoto = false
	if fd == nil || fd.Body == nil {
		return
	}
	a.body = fd.Body
	count := map[types.Object]int64{}
	found := map[types.Object]bufInfo{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.SendStmt:
			if id, ok := s.Chan.(*ast.Ident); ok {
				if obj := a.info.Uses[id]; obj != nil {
					a.sends[obj]++
				}
			}
		case *ast.BranchStmt:
			if s.Tok == token.GOTO {
				a.hasGoto = true
			}
		case *ast.AssignStmt:
			for i, lhs := range s.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				obj := a.objectOf(id)
				if obj == nil {
					continue
				}
				count[obj]++
				if i < len(s.Rhs) {
					if info, ok := a.bufferedMake(s.Rhs[i]); ok {
						found[obj] = info
					}
				}
			}
		case *ast.ValueSpec:
			for i, name := range s.Names {
				obj := a.objectOf(name)
				if obj == nil {
					continue
				}
				count[obj]++
				if i < len(s.Values) {
					if info, ok := a.bufferedMake(s.Values[i]); ok {
						found[obj] = info
					}
				}
			}
		}
		return true
	})
	for obj, info := range found {
		if count[obj] == 1 {
			a.buffered[obj] = info
		}
	}
}

func (a *analyzer) objectOf(id *ast.Ident) types.Object {
	if obj := a.info.Defs[id]; obj != nil {
		return obj
	}
	return a.info.Uses[id]
}

func (a *analyzer) bufferedMake(expr ast.Expr) (bufInfo, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return bufInfo{}, false
	}
	id, ok := call.Fun.(*ast.Ident)
	if !ok || id.Name != "make" || len(call.Args) != 2 {
		return bufInfo{}, false
	}
	if _, ok := a.info.Uses[id].(*types.Builtin); !ok {
		return bufInfo{}, false
	}
	if _, ok := call.Args[0].(*ast.ChanType); !ok {
		return bufInfo{}, false
	}
	tv, ok := a.info.Types[call.Args[1]]
	if !ok || tv.Value == nil {
		return bufInfo{}, false
	}
	size, ok := constant.Int64Val(constant.ToInt(tv.Value))
	if !ok || size < 1 {
		return bufInfo{}, false
	}
	return bufInfo{make: call, cap: size}, true
}

func (a *analyzer) tracked(g *ast.GoStmt, stack []ast.Node) bool {
	inLit := false
	if lit, ok := g.Call.Fun.(*ast.FuncLit); ok && lit.Body != nil {
		inLit = a.hasTracking(lit.Body, token.NoPos)
	}
	fd := enclosingFunc(stack)
	if fd == nil || fd.Body == nil {
		return inLit
	}
	if !inLit && !a.hasTracking(fd.Body, g.Pos()) {
		return false
	}
	for _, obj := range a.localTrackers(fd, g.Pos()) {
		if !a.waited(fd.Body, obj, g) {
			return false
		}
	}
	return true
}

func (a *analyzer) localTrackers(fd *ast.FuncDecl, before token.Pos) []types.Object {
	var out []types.Object
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if n == nil || n.Pos() >= before {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if sel.Sel.Name != "Go" && (sel.Sel.Name != "Add" || !a.isWaitGroup(sel.X)) {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		obj := a.info.Uses[id]
		if obj != nil && a.localTo(obj, fd) {
			out = append(out, obj)
		}
		return true
	})
	return out
}

func (a *analyzer) waited(root ast.Node, obj types.Object, g *ast.GoStmt) bool {
	found := false
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil || found {
			return false
		}
		switch s := n.(type) {
		case *ast.DeferStmt:
			found = a.waitsOn(s.Call, obj)
		case *ast.CallExpr:
			found = s.Pos() > g.End() && a.waitsOn(s, obj)
		}
		return !found
	})
	return found
}

func (a *analyzer) waitsOn(call *ast.CallExpr, obj types.Object) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Wait" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && a.info.Uses[id] == obj
}

func (a *analyzer) localTo(obj types.Object, fd *ast.FuncDecl) bool {
	if obj == nil || fd == nil || fd.Body == nil {
		return false
	}
	if obj.Pos() <= fd.Body.Pos() || obj.Pos() >= fd.Body.End() {
		return false
	}
	fn, ok := a.info.Scopes[fd.Type]
	if !ok || fn == nil {
		return false
	}
	for scope := obj.Parent(); scope != nil; scope = scope.Parent() {
		if scope == fn {
			return true
		}
	}
	return false
}

func enclosingFunc(stack []ast.Node) *ast.FuncDecl {
	for _, s := range slices.Backward(stack) {
		if fd, ok := s.(*ast.FuncDecl); ok {
			return fd
		}
	}
	return nil
}

func (a *analyzer) hasTracking(root ast.Node, before token.Pos) bool {
	found := false
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil || found {
			return false
		}
		if before != token.NoPos && n.Pos() >= before {
			return false
		}
		switch s := n.(type) {
		case *ast.CallExpr:
			sel, ok := s.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if sel.Sel.Name == "Go" || (sel.Sel.Name == "Add" && a.isWaitGroup(sel.X)) {
				found = true
			}
		case *ast.DeferStmt:
			sel, ok := s.Call.Fun.(*ast.SelectorExpr)
			if ok && sel.Sel.Name == "Done" {
				found = true
			}
		}
		return !found
	})
	return found
}

func (a *analyzer) isWaitGroup(x ast.Expr) bool {
	tv, ok := a.info.Types[x]
	if !ok {
		return false
	}
	t := tv.Type
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	if obj.Pkg() == nil || obj.Pkg().Path() != "sync" {
		return false
	}
	return obj.Name() == "WaitGroup"
}

func (a *analyzer) isError(t types.Type) bool {
	if t == nil {
		return false
	}
	if types.Identical(t, a.errType) {
		return true
	}
	if types.Implements(t, a.errIface) {
		return true
	}
	if _, ok := t.Underlying().(*types.Interface); ok {
		return false
	}
	return types.Implements(types.NewPointer(t), a.errIface)
}

func funcName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	return receiverName(fd.Recv.List[0].Type) + "." + fd.Name.Name
}

func receiverName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return receiverName(e.X)
	case *ast.IndexExpr:
		return receiverName(e.X)
	case *ast.IndexListExpr:
		return receiverName(e.X)
	case *ast.Ident:
		return e.Name
	}
	return ""
}

type listedPackage struct {
	ImportPath, Name, Doc string
	Dir                   string
	GoFiles, Imports      []string
	Export                string
	Module                *struct {
		Path string
	}
}

type listedModule struct {
	exports map[string]string
	ours    []listedPackage
}

var listOnce = sync.OnceValues(func() (listedModule, error) {
	module := listedModule{exports: map[string]string{}}
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Name,Doc,Dir,GoFiles,Imports,Export,Module", "./...")
	cmd.Dir = "../.."
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return module, fmt.Errorf("go list: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var pkg listedPackage
		if err := dec.Decode(&pkg); err == io.EOF {
			break
		} else if err != nil {
			return module, fmt.Errorf("decode go list output: %w", err)
		}
		if pkg.Export != "" {
			module.exports[pkg.ImportPath] = pkg.Export
		}
		if pkg.Module != nil && pkg.Module.Path == modulePath {
			module.ours = append(module.ours, pkg)
		}
	}
	if len(module.ours) == 0 {
		return module, fmt.Errorf("go list found no packages of %s", modulePath)
	}
	return module, nil
})

func listModule(t *testing.T) listedModule {
	t.Helper()
	module, err := listOnce()
	must.OK(t, err)
	return module
}

type scan struct {
	analyzer *analyzer
	files    []*ast.File
	names    map[*ast.File]string
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatalf("go env GOMOD: %v", err)
	}
	gomod := strings.TrimSpace(string(out))
	if gomod == "" || gomod == os.DevNull {
		t.Fatalf("go env GOMOD returned %q", gomod)
	}
	return filepath.Dir(gomod)
}

func excluded(rel string) bool {
	switch {
	case rel == "e2e", strings.HasPrefix(rel, "e2e/"):
		return true
	case rel == "internal/lint", strings.HasPrefix(rel, "internal/lint/"):
		return true
	}
	return false
}

func loadModule(t *testing.T, root string) []*scan {
	t.Helper()
	module := listModule(t)
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "gc", func(name string) (io.ReadCloser, error) {
		file, ok := module.exports[name]
		if !ok {
			return nil, fmt.Errorf("no export data for %s", name)
		}
		return os.Open(file)
	})
	var scans []*scan
	for _, pkg := range module.ours {
		rel, err := filepath.Rel(root, pkg.Dir)
		if err != nil {
			t.Fatalf("rel %s: %v", pkg.Dir, err)
		}
		rel = filepath.ToSlash(rel)
		if excluded(rel) {
			continue
		}
		var files []*ast.File
		names := map[*ast.File]string{}
		for _, name := range pkg.GoFiles {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, filepath.Join(pkg.Dir, name), nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			files = append(files, file)
			names[file] = path.Join(rel, name)
		}
		if len(files) == 0 {
			continue
		}
		info := &types.Info{
			Types:      map[ast.Expr]types.TypeAndValue{},
			Uses:       map[*ast.Ident]types.Object{},
			Defs:       map[*ast.Ident]types.Object{},
			Scopes:     map[ast.Node]*types.Scope{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		}
		conf := types.Config{Importer: imp}
		if _, err := conf.Check(pkg.ImportPath, fset, files, info); err != nil {
			t.Fatalf("type-check %s: %v", pkg.ImportPath, err)
		}
		scans = append(scans, &scan{analyzer: newAnalyzer(fset, info), files: files, names: names})
	}
	if len(scans) == 0 {
		t.Fatalf("no packages of %s were parsed under %s", modulePath, root)
	}
	return scans
}

func TestRulesAreEnforced(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	scans := loadModule(t, root)
	used := map[string]bool{}
	var failures []string
	for _, loaded := range scans {
		for _, file := range loaded.files {
			rel := loaded.names[file]
			for _, v := range loaded.analyzer.scanFile(file, rel) {
				key := fmt.Sprintf("%s:%s:%s", rel, v.fn, v.rule)
				reason, ok := allow[key]
				if ok {
					if strings.TrimSpace(reason) == "" {
						t.Errorf("allowlist entry %s has no reason", key)
					}
					used[key] = true
					continue
				}
				failures = append(failures, fmt.Sprintf("%s:%d %s %s", rel, v.pos.Line, v.rule, v.fn))
			}
		}
	}
	sort.Strings(failures)
	for _, failure := range failures {
		t.Errorf("violation %s", failure)
	}
	for key := range allow {
		if !used[key] {
			t.Errorf("stale allowlist entry %s", key)
		}
	}
}

func TestCheckerCatchesFixture(t *testing.T) {
	t.Parallel()
	fset, file, info := parseFixture(t, "testdata/bad/bad.go")
	got := map[string]int{}
	for _, v := range newAnalyzer(fset, info).scanFile(file, "testdata/bad/bad.go") {
		got[v.rule]++
	}
	want := map[string]int{"R1": 2, "R2": 2, "R3": 1, "R4": 3, "R5": 17, "R6": 3}
	for rule, count := range want {
		if got[rule] != count {
			t.Errorf("%s violations = %d, want %d", rule, got[rule], count)
		}
	}
	for rule, count := range got {
		if want[rule] != count {
			t.Errorf("unexpected %s violations = %d", rule, count)
		}
	}
}

func parseFixture(t *testing.T, name string) (*token.FileSet, *ast.File, *types.Info) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Uses:       map[*ast.Ident]types.Object{},
		Defs:       map[*ast.Ident]types.Object{},
		Scopes:     map[ast.Node]*types.Scope{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	conf := types.Config{Importer: importer.Default()}
	if _, err := conf.Check("bad", fset, []*ast.File{file}, info); err != nil {
		t.Fatalf("type-check %s: %v", name, err)
	}
	return fset, file, info
}
