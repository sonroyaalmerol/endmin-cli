package lsp

import (
	"path/filepath"
	"strings"
)

type language struct {
	id, command string
}

var languages = map[string]language{
	".go":   {"go", "gopls serve"},
	".py":   {"python", "pyright-langserver --stdio"},
	".pyi":  {"python", "pyright-langserver --stdio"},
	".rs":   {"rust", "rust-analyzer"},
	".ts":   {"typescript", "typescript-language-server --stdio"},
	".mts":  {"typescript", "typescript-language-server --stdio"},
	".cts":  {"typescript", "typescript-language-server --stdio"},
	".tsx":  {"typescriptreact", "typescript-language-server --stdio"},
	".js":   {"javascript", "typescript-language-server --stdio"},
	".mjs":  {"javascript", "typescript-language-server --stdio"},
	".cjs":  {"javascript", "typescript-language-server --stdio"},
	".jsx":  {"javascriptreact", "typescript-language-server --stdio"},
	".c":    {"c", "clangd"},
	".h":    {"c", "clangd"},
	".cc":   {"cpp", "clangd"},
	".cpp":  {"cpp", "clangd"},
	".cxx":  {"cpp", "clangd"},
	".hpp":  {"cpp", "clangd"},
	".hh":   {"cpp", "clangd"},
	".java": {"java", "jdtls"},
	".rb":   {"ruby", "ruby-lsp"},
	".php":  {"php", "intelephense --stdio"},
	".sh":   {"shellscript", "bash-language-server start"},
	".cs":   {"csharp", "csharp-ls"},
	".kt":   {"kotlin", "kotlin-language-server"},
}

func languageOf(path string) language {
	return languages[strings.ToLower(filepath.Ext(path))]
}

func Server(path string) []string {
	return strings.Fields(languageOf(path).command)
}

func sourceFile(name, command string) bool {
	if lang := languageOf(name); lang.id != "" {
		return lang.command == command
	}
	switch name {
	case "go.mod", "go.sum", "go.work", "Cargo.toml", "Cargo.lock", "pyproject.toml", "pyrightconfig.json", "package.json", "tsconfig.json", "jsconfig.json", "compile_commands.json", "compile_flags.txt", "pom.xml", "build.gradle", "Gemfile", "composer.json":
		return true
	}
	return strings.HasSuffix(name, ".csproj")
}
