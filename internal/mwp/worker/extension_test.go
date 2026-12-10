package worker_test

import (
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker"
)

const (
	ollamaTestPackage = "pi-ollama-cloud"
	ollamaTestGitPath = "github.com/fgrehm/pi-ollama-cloud"
)

func ollamaNpmDir(dir string) string {
	return filepath.Join(dir, "npm", "node_modules", ollamaTestPackage)
}

func ollamaGitDir(dir string) string {
	return filepath.Join(dir, "git", filepath.FromSlash(ollamaTestGitPath))
}

func ollamaLocalDir(dir string) string {
	return filepath.Join(dir, "local", ollamaTestPackage)
}

func installEntry(t *testing.T, dir, entry string) {
	t.Helper()
	write(t, filepath.Join(dir, filepath.FromSlash(entry)), "")
}

func TestResolvePackageEntry(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, dir string)
		want  func(dir string) string
	}{
		{
			name: "nothing installed",
			want: func(dir string) string {
				return filepath.Join(ollamaGitDir(dir), "index.ts")
			},
		},
		{
			name: "npm only",
			setup: func(t *testing.T, dir string) {
				installEntry(t, ollamaNpmDir(dir), "index.ts")
			},
			want: func(dir string) string {
				return filepath.Join(ollamaNpmDir(dir), "index.ts")
			},
		},
		{
			name: "git only",
			setup: func(t *testing.T, dir string) {
				installEntry(t, ollamaGitDir(dir), "index.ts")
			},
			want: func(dir string) string {
				return filepath.Join(ollamaGitDir(dir), "index.ts")
			},
		},
		{
			name: "npm settings entry wins over both installs",
			setup: func(t *testing.T, dir string) {
				installEntry(t, ollamaNpmDir(dir), "index.ts")
				installEntry(t, ollamaGitDir(dir), "index.ts")
				write(t, filepath.Join(dir, "settings.json"), `{"packages":["npm:pi-ollama-cloud@0.13.1"]}`)
			},
			want: func(dir string) string {
				return filepath.Join(ollamaNpmDir(dir), "index.ts")
			},
		},
		{
			name: "git settings entry wins over both installs",
			setup: func(t *testing.T, dir string) {
				installEntry(t, ollamaNpmDir(dir), "index.ts")
				installEntry(t, ollamaGitDir(dir), "index.ts")
				write(t, filepath.Join(dir, "settings.json"), `{"packages":[{"source":"git:github.com/fgrehm/pi-ollama-cloud@v1"}]}`)
			},
			want: func(dir string) string {
				return filepath.Join(ollamaGitDir(dir), "index.ts")
			},
		},
		{
			name: "npm package.json extensions entry",
			setup: func(t *testing.T, dir string) {
				installEntry(t, ollamaNpmDir(dir), "index.ts")
				installEntry(t, ollamaNpmDir(dir), "src/main.ts")
				write(t, filepath.Join(ollamaNpmDir(dir), "package.json"), `{"pi":{"extensions":["./src/main.ts"]}}`)
			},
			want: func(dir string) string {
				return filepath.Join(ollamaNpmDir(dir), "src", "main.ts")
			},
		},
		{
			name: "local settings entry",
			setup: func(t *testing.T, dir string) {
				installEntry(t, ollamaNpmDir(dir), "index.ts")
				installEntry(t, ollamaLocalDir(dir), "index.ts")
				write(t, filepath.Join(dir, "settings.json"), `{"packages":["./local/pi-ollama-cloud"]}`)
			},
			want: func(dir string) string {
				return filepath.Join(ollamaLocalDir(dir), "index.ts")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.setup != nil {
				tt.setup(t, dir)
			}
			if got, want := worker.ResolvePackageEntry(dir, ollamaTestPackage, ollamaTestGitPath), tt.want(dir); got != want {
				t.Fatalf("ResolvePackageEntry = %q, want %q", got, want)
			}
		})
	}
}

func TestGitSourcePath(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   string
	}{
		{name: "git scheme", source: "git:github.com/fgrehm/pi-ollama-cloud", want: ollamaTestGitPath},
		{name: "git scheme with ref", source: "git:github.com/fgrehm/pi-ollama-cloud@v1.2", want: ollamaTestGitPath},
		{name: "https", source: "https://github.com/fgrehm/pi-ollama-cloud.git", want: ollamaTestGitPath},
		{name: "git scheme with scp syntax", source: "git:git@github.com:fgrehm/pi-ollama-cloud", want: ollamaTestGitPath},
		{name: "ssh", source: "ssh://git@github.com/fgrehm/pi-ollama-cloud", want: ollamaTestGitPath},
		{name: "npm", source: "npm:pi-ollama-cloud", want: ""},
		{name: "escaping path", source: "git:github.com/../etc", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := worker.GitSourcePath(tt.source); got != tt.want {
				t.Fatalf("GitSourcePath(%q) = %q, want %q", tt.source, got, tt.want)
			}
		})
	}
}
