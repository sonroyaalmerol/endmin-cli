package core

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

const (
	handoverFmt = "\n\n<handover>\nWhat the %s workflow knows that this one needs, gathered by the harness:\n%s\n</handover>"
	// handoverBudget bounds the handover, which every turn reads.
	handoverBudget = 8 << 10
	maxShipping    = 24
	shippingDepth  = 4
	gitFacts       = 3 * time.Second
)

// handover is what the next workflow needs of this session: the project, and
// what the workflow it leaves did.
func (h *Host) handover(ctx context.Context) string {
	var parts []string
	if project := projectFacts(ctx, h.opts.Cwd, h.opts.Env); project != "" {
		parts = append(parts, project)
	}
	if done, ok := h.driver.current().(adapter.Handover); ok {
		if text := done.Handover(ctx); text != "" {
			parts = append(parts, text)
		}
	}
	return clipBytes(strings.Join(parts, "\n\n"), handoverBudget)
}

// shipping are the files that say how a project is built, packaged and
// deployed: what ops needs to deploy it, and coding to change how it is.
var shipping = []string{
	"Dockerfile", "Containerfile", "docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml",
	"Chart.yaml", "values.yaml", "kustomization.yaml", "kustomization.yml", "skaffold.yaml", "Tiltfile",
	"Makefile", "Taskfile.yml", "justfile", "Procfile", "fly.toml", "app.yaml", "vercel.json", "netlify.toml",
	"go.mod", "package.json", "pyproject.toml", "Cargo.toml", "pom.xml", "build.gradle", "build.gradle.kts", "Gemfile", "composer.json",
	".env.example", "terraform.tfvars", "main.tf",
}

// projectFacts names the project, its Git state and its shipping files. They
// are named, not read: the next model reads what it needs.
func projectFacts(ctx context.Context, cwd string, env []string) string {
	if cwd == "" {
		return ""
	}
	var b base.TextBuffer
	b.Addf("Project: %s\n", cwd)
	if branch := git(ctx, cwd, env, "rev-parse", "--abbrev-ref", "HEAD"); branch != "" {
		b.Addf("Git: branch %s at %s", branch, git(ctx, cwd, env, "log", "-1", "--format=%h %s"))
		if changed := git(ctx, cwd, env, "status", "--porcelain"); changed != "" {
			b.Addf(", %d files changed and not committed", strings.Count(changed, "\n")+1)
		}
		if remote := git(ctx, cwd, env, "remote", "get-url", "origin"); remote != "" {
			b.Addf(", origin %s", remote)
		}
		b.Add("\n")
	}
	if found := shippingFiles(cwd); len(found) > 0 {
		b.Addf("Files that say how it is built and deployed: %s\n", strings.Join(found, ", "))
	}
	return strings.TrimSpace(b.String())
}

func git(ctx context.Context, cwd string, env []string, args ...string) string {
	ctx, cancel := context.WithTimeout(ctx, gitFacts)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsmonitor=false"}, args...)...)
	cmd.Dir, cmd.Env = cwd, append(os.Environ(), env...)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// shippingFiles finds the shipping files and Kubernetes manifests near the top
// of the project.
func shippingFiles(root string) []string {
	var found []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || len(found) >= maxShipping {
			return filepath.SkipDir
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		name := entry.Name()
		if entry.IsDir() {
			if rel != "." && (strings.HasPrefix(name, ".") && name != ".github" || slices.Contains([]string{"node_modules", "vendor", "target", "dist", "build", "testdata"}, name) || strings.Count(rel, string(filepath.Separator)) >= shippingDepth) {
				return filepath.SkipDir
			}
			return nil
		}
		slashed := filepath.ToSlash(rel)
		switch {
		case slices.Contains(shipping, name) || strings.HasPrefix(name, "Dockerfile."):
		case strings.HasPrefix(slashed, ".github/workflows/"):
		case (strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml")) && manifest(path):
		default:
			return nil
		}
		found = append(found, slashed)
		return nil
	})
	if err != nil {
		// What was found before the walk failed is still worth naming.
		return found
	}
	return found
}

// manifest says whether a YAML file is a Kubernetes object, by its first
// lines.
func manifest(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	head := make([]byte, 512)
	n, readErr := file.Read(head)
	if closeErr := file.Close(); closeErr != nil || readErr != nil {
		return false
	}
	text := string(head[:n])
	return strings.Contains(text, "apiVersion:") && strings.Contains(text, "kind:")
}
