package sandbox

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Policy keeps a command to what a build does: it writes only within Write,
// reads anything but Hide, and may use the network.
type Policy struct {
	Write []string `json:"write"`
	Hide  []string `json:"hide"`
}

const confined mode = "confined"

type policyKey struct{}

// Confine has commands that run with the context follow the policy get gives
// when they start; get reports false for none. A mode of WithMode wins, as it
// is stricter. Where the system cannot enforce a policy, commands run without.
func Confine(ctx context.Context, get func() (Policy, bool)) context.Context {
	if get == nil {
		return ctx
	}
	return context.WithValue(ctx, policyKey{}, get)
}

// Unconfined undoes Confine, for what the user allowed or the host runs itself.
func Unconfined(ctx context.Context) context.Context {
	if ctx.Value(policyKey{}) == nil {
		return ctx
	}
	return context.WithValue(ctx, policyKey{}, (func() (Policy, bool))(nil))
}

func policyArgs(ctx context.Context, dir string, argv []string) ([]string, error) {
	get, _ := ctx.Value(policyKey{}).(func() (Policy, bool))
	if get == nil || !Enforced() {
		return argv, nil
	}
	policy, ok := get()
	if !ok {
		return argv, nil
	}
	data, err := json.Marshal(policy)
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if dir == "" {
		dir = "."
	}
	return append([]string{exe, sandboxCommand, string(confined), string(data), dir}, argv...), nil
}

// DeniedNote explains a failure the policy of ctx may have caused.
const DeniedNote = "[sandbox] This command may write only in the project, temporary directories and the caches of build tools, and cannot read stored credentials. If the task needs more, say so in the report: the user can turn the setting workflow.sandbox off."

// Denied says whether a failed command that ran as actual, for argv, printed
// that it was refused access.
func Denied(actual []string, output ...string) bool {
	if len(actual) < 3 || actual[1] != sandboxCommand || actual[2] != string(confined) {
		return false
	}
	return slices.ContainsFunc(output, func(text string) bool {
		return strings.Contains(text, "ermission denied") || strings.Contains(text, "EACCES")
	})
}

// caches are what build tools keep in the home directory, and the program
// that makes each. A missing one is made when its program is installed, as the
// program itself could not.
var caches = []struct{ dir, program string }{
	{".cache", ""}, {"go", "go"}, {".cargo", "cargo"}, {".rustup", "rustup"}, {".npm", "npm"},
	{".yarn", "yarn"}, {".pnpm-store", ""}, {".local/share/pnpm", "pnpm"}, {".local/state/pnpm", "pnpm"},
	{".bun", "bun"}, {".deno", ""}, {".local/share/uv", "uv"}, {".local/share/virtualenv", ""}, {".gradle", "gradle"},
	{".m2", "mvn"}, {".ivy2", ""}, {".sbt", "sbt"}, {".konan", ""}, {".android", ""}, {".nuget", "dotnet"},
	{".dotnet", "dotnet"}, {".local/share/NuGet", "dotnet"}, {".templateengine", ""}, {".gem", "gem"}, {".local/share/gem", "gem"}, {".bundle", "bundle"},
	{".composer", ""}, {".pub-cache", "dart"}, {".dart-tool", ""}, {".mix", "mix"}, {".hex", "mix"},
	{".stack", "stack"}, {".cabal", "cabal"}, {".local/state/cabal", "cabal"}, {".ghcup", ""}, {".opam", ""}, {".julia", "julia"}, {".elan", ""},
	{".config/go", "go"}, {".docker/buildx", ""}, {".terraform.d/plugin-cache", ""},
}

var cacheEnv = []string{
	"GOPATH", "GOCACHE", "GOMODCACHE", "GOTMPDIR", "CARGO_HOME", "CARGO_TARGET_DIR", "RUSTUP_HOME", "XDG_CACHE_HOME",
	"npm_config_cache", "YARN_CACHE_FOLDER", "PNPM_HOME", "UV_CACHE_DIR", "PIP_CACHE_DIR", "GRADLE_USER_HOME",
	"NUGET_PACKAGES", "PLAYWRIGHT_BROWSERS_PATH", "CCACHE_DIR", "SCCACHE_DIR", "TMPDIR", "TMP", "TEMP",
}

// credentials open servers, clouds and accounts. What build tools read to
// fetch private dependencies, such as .npmrc, .netrc and .git-credentials, is
// left readable: hiding it would break builds.
var credentials = []string{
	".aws/credentials", ".aws/sso", ".aws/cli", ".azure", ".config/gcloud", ".config/doctl", ".config/hcloud", ".oci",
	".kube", ".vault-token", ".terraform.d/credentials.tfrc.json", ".config/op", ".config/sops", ".password-store",
	".gnupg/private-keys-v1.d", ".gnupg/secring.gpg", ".local/share/keyrings", ".local/share/kwalletd",
	".mozilla", ".config/google-chrome", ".config/chromium", ".config/BraveSoftware", ".config/microsoft-edge",
	".claude/.credentials.json", ".codex/auth.json", ".gemini/oauth_creds.json",
}

// agentOpen is what commands may read of the agent's own directory.
var agentOpen = []string{"tmp", "skills", "skill-sources", "playwright", "workflows", "workflow-worktrees", "ops-checkouts"}

// ForBuilds is the policy of commands that build and test the project in
// roots, for the agent whose own files are in agentDir.
func ForBuilds(home, agentDir string, env []string, roots ...string) Policy {
	if env == nil {
		env = os.Environ()
	}
	p := Policy{Write: []string{"/dev", "/proc", "/tmp", "/var/tmp", os.TempDir()}}
	for _, root := range roots {
		if root != "" {
			p.Write = append(p.Write, root, repository(root, home))
		}
	}
	project := slices.Clone(p.Write[5:])
	for _, cache := range caches {
		dir := filepath.Join(home, cache.dir)
		if _, err := os.Stat(dir); err != nil {
			if cache.program == "" {
				continue
			}
			if _, err := exec.LookPath(cache.program); err != nil || os.MkdirAll(dir, 0o755) != nil {
				continue
			}
		}
		p.Write = append(p.Write, dir)
	}
	settings := slices.Concat(goEnv(home), env)
	for _, entry := range settings {
		name, value, _ := strings.Cut(entry, "=")
		if slices.Contains(cacheEnv, name) {
			for _, dir := range filepath.SplitList(value) {
				if filepath.IsAbs(dir) && !contains(dir, home) {
					p.Write = append(p.Write, dir)
				}
			}
		}
	}
	if agentDir != "" {
		p.Write = append(p.Write, filepath.Join(agentDir, "tmp"))
	}
	p.Write = resolved(p.Write)

	for _, name := range credentials {
		p.Hide = append(p.Hide, filepath.Join(home, name))
	}
	p.Hide = append(p.Hide, entries(filepath.Join(home, ".ssh"), publicSSH)...)
	if agentDir != "" {
		p.Hide = append(p.Hide, entries(agentDir, func(name string) bool { return slices.Contains(agentOpen, name) })...)
	}
	p.Hide = resolved(p.Hide)
	project = resolved(project)
	p.Hide = slices.DeleteFunc(p.Hide, func(hidden string) bool {
		return slices.ContainsFunc(project, func(root string) bool { return contains(hidden, root) })
	})
	return p
}

func publicSSH(name string) bool {
	return strings.HasSuffix(name, ".pub") || strings.HasPrefix(name, "config") || strings.HasPrefix(name, "known_hosts") || strings.HasPrefix(name, "authorized_keys")
}

func entries(dir string, open func(string) bool) []string {
	found, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range found {
		if !open(entry.Name()) {
			out = append(out, filepath.Join(dir, entry.Name()))
		}
	}
	return out
}

// repository is the whole checkout root lies in, and for a linked worktree
// the directory it shares; never one that holds the home directory.
func repository(root, home string) string {
	for dir := root; ; dir = filepath.Dir(dir) {
		info, err := os.Stat(filepath.Join(dir, ".git"))
		switch {
		case err == nil && !info.IsDir():
			return sharedGit(filepath.Join(dir, ".git"))
		case err == nil && !contains(dir, home):
			return dir
		case err == nil || dir == filepath.Dir(dir):
			return root
		}
	}
}

func sharedGit(file string) string {
	data, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	target, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
	if !ok {
		return ""
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(file), target)
	}
	common, err := os.ReadFile(filepath.Join(target, "commondir"))
	if err != nil {
		return target
	}
	shared := strings.TrimSpace(string(common))
	if !filepath.IsAbs(shared) {
		shared = filepath.Join(target, shared)
	}
	return shared
}

// goEnv is what go env -w keeps.
func goEnv(home string) []string {
	file, err := os.Open(filepath.Join(home, ".config", "go", "env"))
	if err != nil {
		return nil
	}
	var out []string
	for lines := bufio.NewScanner(file); lines.Scan(); {
		out = append(out, lines.Text())
	}
	if file.Close() != nil {
		return nil
	}
	return out
}

// resolved resolves paths, leaving out those that do not exist and repeats.
func resolved(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		if path == "" {
			continue
		}
		target, err := filepath.EvalSymlinks(path)
		if err != nil || slices.Contains(out, target) {
			continue
		}
		out = append(out, target)
	}
	return out
}

// contains says whether path is dir or lies within it.
func contains(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

func confineChild(a []string) (int, error) {
	var policy Policy
	if err := json.Unmarshal([]byte(a[1]), &policy); err != nil {
		return 0, err
	}
	if err := os.Chdir(a[2]); err != nil {
		return 0, err
	}
	path, err := exec.LookPath(a[3])
	if err != nil {
		return 0, err
	}
	return 0, runConfined(path, a[3:], policy)
}
