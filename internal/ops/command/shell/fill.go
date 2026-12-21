package shell

import (
	"errors"
	"fmt"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// ErrNoFill says a value cannot be put where the command has it.
var ErrNoFill = errors.New("this shell cannot take a hidden value at this place; put it in double quotes")

// quoting is how the shell reads the text at one place of a script.
type quoting int

const (
	bareText quoting = iota
	doubleQuoted
	singleQuoted
	dollarQuoted
	plainText // a here-document that expands nothing
)

// Filler puts values into a script through variables, so that no character of
// a value means anything to the shell.
type Filler struct {
	dialect Dialect
	script  string
	spans   []span
}

type span struct {
	from, to int
	quoting  quoting
}

// NewFiller reads script to know its quotes.
func NewFiller(dialect Dialect, script string) (*Filler, error) {
	f := &Filler{dialect: dialect, script: script}
	switch dialect {
	case Sh:
	case PowerShell:
		return f, nil
	default:
		return nil, ErrNoFill
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(script), "")
	if err != nil {
		return nil, fmt.Errorf("the shell could not read this: %w", err)
	}
	add := func(node syntax.Node, q quoting) {
		f.spans = append(f.spans, span{int(node.Pos().Offset()), int(node.End().Offset()), q})
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.SglQuoted:
			if n.Dollar {
				add(n, dollarQuoted)
			} else {
				add(n, singleQuoted)
			}
		case *syntax.DblQuoted:
			add(n, doubleQuoted)
		case *syntax.CmdSubst:
			add(n, bareText)
		case *syntax.ArithmExp:
			add(n, doubleQuoted)
		case *syntax.ArithmCmd:
			add(n, doubleQuoted)
		case *syntax.Redirect:
			if n.Hdoc == nil {
				break
			}
			add(n.Hdoc, doubleQuoted)
			for _, part := range n.Word.Parts {
				if lit, ok := part.(*syntax.Lit); !ok || strings.Contains(lit.Value, `\`) {
					add(n.Hdoc, plainText)
					break
				}
			}
		}
		return true
	})
	return f, nil
}

// at is the quoting at an offset: that of the innermost part around it.
func (f *Filler) at(offset int) quoting {
	found, size := bareText, len(f.script)+1
	for _, s := range f.spans {
		if s.from <= offset && offset < s.to && s.to-s.from <= size {
			found, size = s.quoting, s.to-s.from
		}
	}
	return found
}

// Fill is what stands at offset for the value of the environment variable.
func (f *Filler) Fill(offset int, variable, value string) (string, error) {
	if f.dialect == PowerShell {
		single, double := false, false
		for i := 0; i < offset; i++ {
			switch c := f.script[i]; {
			case c == '`' && !single:
				i++
			case c == '\'' && !double:
				single = !single
			case c == '"' && !single:
				double = !double
			}
		}
		switch {
		case single:
			return "", ErrNoFill
		case double:
			return "${env:" + variable + "}", nil
		}
		return `"${env:` + variable + `}"`, nil
	}
	switch f.at(offset) {
	case doubleQuoted:
		return "${" + variable + "}", nil
	case singleQuoted:
		return `'"${` + variable + `}"'`, nil
	case dollarQuoted:
		return `'"${` + variable + `}"$'`, nil
	case plainText:
		return value, nil
	}
	return `"${` + variable + `}"`, nil
}
