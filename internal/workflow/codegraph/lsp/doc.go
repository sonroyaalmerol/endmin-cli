// Package lsp asks a language server over stdio where a symbol is used, what
// implements it, what is wrong with a file and what a rename changes. It keeps
// at most one server, which it stops when it has been idle.
package lsp
