// Package conversation is what the host keeps around a conversation: the
// queue of what is said to the agent, attachments, typed secrets, and the
// project facts a workflow starts with.
package conversation

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

const (
	handoverFmt = "\n\n<handover>\nWhat the %s workflow knows that this one needs, gathered by the harness:\n%s\n</handover>"
	// HandoverBudget bounds the handover, which every turn reads.
	HandoverBudget = 8 << 10
	maxShipping    = 24
	shippingDepth  = 4
	gitFacts       = 3 * time.Second
)

// handover is what the next workflow needs of this session: the project, and
// what the workflow it leaves did.
func Handover(ctx context.Context, title, cwd string, env []string, driver adapter.Driver) string {
	var parts []string
	if project := ProjectFacts(ctx, cwd, env); project != "" {
		parts = append(parts, project)
	}
	if done, ok := driver.(adapter.Handover); ok {
		if text := done.Handover(ctx); text != "" {
			parts = append(parts, text)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf(handoverFmt, title, base.ClipBytes(strings.Join(parts, "\n\n"), HandoverBudget))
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

// ProjectFacts names the project, its Git state and its shipping files. They
// are named, not read: the next model reads what it needs.
func ProjectFacts(ctx context.Context, cwd string, env []string) string {
	if cwd == "" {
		return ""
	}
	var b base.TextBuffer
	b.Addf("Project: %s\n", cwd)
	ctx, cancel := context.WithTimeout(ctx, gitFacts)
	defer cancel()
	g := git.Open(cwd, git.WithEnv(append(os.Environ(), env...)))
	if branch, err := g.Branch(ctx); err == nil && branch != "" {
		at := ""
		if commits, err := g.Log(ctx, "", 1); err == nil && len(commits) == 1 {
			at = commits[0].Hash[:min(len(commits[0].Hash), 7)] + " " + commits[0].Subject
		}
		b.Addf("Git: branch %s at %s", branch, at)
		if changed, err := g.Status(ctx); err == nil && len(changed) > 0 {
			b.Addf(", %d files changed and not committed", len(changed))
		}
		if remote := g.Remote(ctx, "origin"); remote != "" {
			b.Addf(", origin %s", remote)
		}
		b.Add("\n")
	}
	if found := shippingFiles(cwd); len(found) > 0 {
		b.Addf("Files that say how it is built and deployed: %s\n", strings.Join(found, ", "))
	}
	return strings.TrimSpace(b.String())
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
