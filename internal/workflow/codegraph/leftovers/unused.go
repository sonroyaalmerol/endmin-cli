package leftovers

import (
	"bytes"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

type node struct {
	codegraph.Decl
	dir      string
	names    []int32
	test     bool
	made     bool
	root     bool
	public   bool
	declared bool
}

// unused goes from what runs or is offered to others along the names each
// declaration mentions, and reports what it does not reach. A name reaches
// every declaration that bears it and that its file can see, so an unrelated
// namesake hides a leftover but never invents one.
func unused(g *codegraph.Graph, files []file) []Declaration {
	ids := map[string]int32{}
	for _, d := range g.Decls {
		if _, ok := ids[d.Name]; !ok {
			ids[d.Name] = int32(len(ids))
		}
	}
	bearers := make([][]int, len(ids))
	var nodes []node
	for _, f := range files {
		first := len(nodes)
		dir := path.Dir(f.rel)
		rest := node{dir: dir, test: f.test, made: f.made, root: true}
		lines := bytes.Split(f.src, []byte("\n"))
		for _, d := range f.decls {
			id := ids[d.Name]
			bearers[id] = append(bearers[id], len(nodes))
			n := node{Decl: d, dir: dir, test: f.test || d.Test, made: f.made, declared: true}
			n.root = entry(d) || decorated(lines, d.Line)
			n.public = importable(d)
			nodes = append(nodes, n)
		}
		mine := nodes[first:]
		mention := func(line int, name []byte) {
			id, ok := ids[string(name)]
			if !ok {
				return
			}
			at := &rest
			for i := range mine {
				if mine[i].Line <= line && line <= mine[i].EndLine && (at == &rest || mine[i].Line >= at.Line) {
					at = &mine[i]
				}
			}
			if !slices.Contains(at.names, id) {
				at.names = append(at.names, id)
			}
		}
		inStrings := !strings.HasSuffix(f.rel, ".go")
		syntaxOf(f.rel).scan(f.src, func(t token) {
			switch {
			case t.kind == word:
				mention(t.line, t.src)
			case t.kind == text && inStrings:
				words(t.src, func(name []byte) { mention(t.line, name) })
			}
		})
		nodes = append(nodes, rest)
	}

	methods := map[string][]int{}
	types := map[string]bool{}
	for i := range nodes {
		switch n := &nodes[i]; {
		case n.Recv != "":
			methods[n.dir+"\x00"+n.Recv] = append(methods[n.dir+"\x00"+n.Recv], i)
		case n.Kind == codegraph.DeclType:
			types[n.dir+"\x00"+n.Name] = true
		}
	}

	live := make([]bool, len(nodes))
	named := make([]bool, len(nodes))
	reach := func(starts func(*node) bool) {
		var next []int
		for i := range nodes {
			if !live[i] && starts(&nodes[i]) {
				live[i] = true
				next = append(next, i)
			}
		}
		for len(next) > 0 {
			from := &nodes[next[len(next)-1]]
			next = next[:len(next)-1]
			if from.Kind == codegraph.DeclType {
				for _, method := range methods[from.dir+"\x00"+from.Name] {
					if !live[method] {
						live[method] = true
						next = append(next, method)
					}
				}
			}
			for _, id := range from.names {
				for _, to := range bearers[id] {
					if &nodes[to] == from || !visible(from, &nodes[to]) || receiver(from, &nodes[to]) {
						continue
					}
					named[to] = true
					if !live[to] {
						live[to] = true
						next = append(next, to)
					}
				}
			}
		}
	}
	reach(func(n *node) bool {
		return !n.test && (n.root || n.public || n.Recv != "" && !types[n.dir+"\x00"+n.Recv])
	})
	shipped := slices.Clone(named)
	reach(func(n *node) bool { return n.test })

	dead := map[string]bool{}
	var out []Declaration
	for i := range nodes {
		n := &nodes[i]
		if !n.declared || n.test || n.made || n.root || shipped[i] || n.Recv != "" && protocol[n.Name] {
			continue
		}
		use := Unused
		switch {
		case n.public:
			use = Public
		case named[i]:
			use = TestsOnly
		case n.Recv != "":
			use = Method
		}
		if n.Recv == "" && use != Public {
			dead[n.dir+"\x00"+n.Name] = true
		}
		out = append(out, Declaration{Decl: n.Decl, Use: use})
	}
	// The methods of a type go with it.
	return slices.DeleteFunc(out, func(d Declaration) bool {
		return d.Recv != "" && dead[path.Dir(d.File)+"\x00"+d.Recv]
	})
}

func visible(from, to *node) bool {
	return from.dir == to.dir || !strings.HasSuffix(to.File, ".go") || exported(to.Name)
}

// receiver says whether from is a method of to, whose head names its type.
func receiver(from, to *node) bool {
	return from.Recv != "" && from.Recv == to.Name && from.dir == to.dir && to.Kind == codegraph.DeclType
}

func exported(name string) bool {
	r, _ := utf8.DecodeRuneInString(name)
	return unicode.IsUpper(r)
}

// entry says whether a language or its runtime calls the declaration itself.
func entry(d codegraph.Decl) bool {
	switch d.Name {
	case "main", "init", "_", "constructor", "initialize", "deinit", "Main", "":
		return true
	}
	return strings.HasPrefix(d.Name, "__") || d.Recv != "" && d.Name == d.Recv
}

// importable says whether Go code of another project can use the
// declaration. Other languages do not tell.
func importable(d codegraph.Decl) bool {
	if !strings.HasSuffix(d.File, ".go") || d.PkgName == "main" || !exported(d.Name) || d.Recv != "" && !exported(d.Recv) {
		return false
	}
	return !slices.Contains(strings.Split(path.Dir(d.File), "/"), "internal")
}

// decorated says whether an annotation stands over the line, which often
// hands the declaration to a framework.
func decorated(lines [][]byte, line int) bool {
	if line < 2 || line > len(lines) {
		return false
	}
	above := bytes.TrimSpace(lines[line-2])
	return bytes.HasPrefix(above, []byte("@")) || bytes.HasPrefix(above, []byte("#[")) || bytes.HasPrefix(above, []byte("//export ")) ||
		bytes.HasPrefix(bytes.TrimSpace(lines[line-1]), []byte("@"))
}

// protocol are the methods the standard libraries call by interface.
var protocol = func() map[string]bool {
	set := map[string]bool{}
	for name := range strings.FieldsSeq(`String GoString Error Unwrap Is As Format Read Write Close Seek ReadAt WriteAt ReadFrom WriteTo ReadByte
		WriteByte WriteString Len Less Swap Push Pop MarshalJSON UnmarshalJSON MarshalJSONTo UnmarshalJSONFrom MarshalText UnmarshalText AppendText
		MarshalBinary UnmarshalBinary MarshalYAML UnmarshalYAML MarshalCBOR UnmarshalCBOR ServeHTTP RoundTrip Flush Hijack Header WriteHeader Scan
		Value Set Handle Enabled WithAttrs WithGroup LogValue Lock Unlock Open ReadDir ReadFile Stat Name Size Mode ModTime IsDir Sys Info Type
		Deadline Done Err Timeout Temporary Accept Addr LocalAddr RemoteAddr SetDeadline SetReadDeadline SetWriteDeadline Network
		toString equals hashCode compareTo toJSON fmt drop clone eq hash cmp partial_cmp next deref from into default to_s each inspect`) {
		set[name] = true
	}
	return set
}()
