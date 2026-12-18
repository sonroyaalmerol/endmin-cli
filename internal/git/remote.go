package git

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	transporthttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/plumbing/transport/ssh"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Credentials, when set, is how to sign in to a host where git itself is not
// there to ask its helpers.
var Credentials func(host string) (user, password string, ok bool)

// noPrompt keeps git from waiting on a password prompt nobody sees.
var noPrompt = []string{"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=" + os.DevNull, "SSH_ASKPASS=" + os.DevNull}

func (g *Git) quiet() []string {
	env := g.Env
	if env == nil {
		env = os.Environ()
	}
	return append(append([]string(nil), env...), noPrompt...)
}

func (g *Git) runQuiet(ctx context.Context, args ...string) ([]byte, error) {
	return g.exec(ctx, g.Dir, g.quiet(), nil, args...)
}

// ValidBranch says whether name may be a branch, by the rules of git
// check-ref-format --branch.
func ValidBranch(name string) bool {
	if name == "" || name == "@" || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock") {
		return false
	}
	if strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.Contains(name, "//") || strings.ContainsAny(name, " ~^:?*[\\\x7f") {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	for _, r := range name {
		if r < 0x20 {
			return false
		}
	}
	return true
}

// Clone clones url into Dir, on branch when it is given.
func Clone(ctx context.Context, rawURL, dir, branch string, opts ...Option) error {
	g := Open(filepath.Dir(dir), opts...)
	if g.cli {
		args := []string{"clone"}
		if branch != "" {
			args = append(args, "--branch", branch)
		}
		_, err := g.runQuiet(ctx, append(args, "--", rawURL, dir)...)
		return err
	}
	auth := authFor(rawURL)
	options := &gogit.CloneOptions{URL: rawURL, Auth: auth}
	if branch != "" {
		options.ReferenceName = plumbing.NewBranchReferenceName(branch)
	}
	repo, err := gogit.PlainCloneContext(ctx, dir, false, options)
	if err != nil {
		return err
	}
	// As git clone does, the clone notes which branch the remote checks out.
	remote, err := repo.Remote("origin")
	if err != nil {
		return err
	}
	refs, err := remote.ListContext(ctx, &gogit.ListOptions{Auth: auth})
	if err != nil {
		return err
	}
	for _, ref := range refs {
		if ref.Name() == plumbing.HEAD && ref.Type() == plumbing.SymbolicReference {
			target := plumbing.NewRemoteReferenceName("origin", ref.Target().Short())
			return repo.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.NewRemoteReferenceName("origin", "HEAD"), target))
		}
	}
	return nil
}

// Fetch fetches every branch of remote and drops those it no longer has.
func (g *Git) Fetch(ctx context.Context, remote string) error {
	if g.cli {
		_, err := g.runQuiet(ctx, "fetch", "--prune", "--", remote)
		return err
	}
	repo, _, err := g.repo()
	if err != nil {
		return err
	}
	err = repo.FetchContext(ctx, &gogit.FetchOptions{RemoteName: remote, Prune: true, Auth: authFor(g.goRemote(remote))})
	if errors.Is(err, gogit.NoErrAlreadyUpToDate) {
		return nil
	}
	return err
}

// Checkout switches to a branch, which may be one only the remote origin has
// yet.
func (g *Git) Checkout(ctx context.Context, ref string) error {
	if strings.HasPrefix(ref, "-") {
		return fmt.Errorf("git: %q is not a branch", ref)
	}
	if g.cli {
		_, err := g.runQuiet(ctx, "checkout", ref, "--")
		return err
	}
	repo, _, err := g.repo()
	if err != nil {
		return err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}
	branch := plumbing.NewBranchReferenceName(ref)
	if _, err := repo.Reference(branch, false); err == nil {
		return wt.Checkout(&gogit.CheckoutOptions{Branch: branch})
	}
	remote, err := repo.Reference(plumbing.NewRemoteReferenceName("origin", ref), true)
	if err != nil {
		hash, err := repo.ResolveRevision(plumbing.Revision(ref))
		if err != nil {
			return err
		}
		return wt.Checkout(&gogit.CheckoutOptions{Hash: *hash})
	}
	if err := wt.Checkout(&gogit.CheckoutOptions{Branch: branch, Hash: remote.Hash(), Create: true}); err != nil {
		return err
	}
	return repo.CreateBranch(&config.Branch{Name: ref, Remote: "origin", Merge: branch})
}

// AddAll stages every change of the working tree.
func (g *Git) AddAll(ctx context.Context) error {
	if g.cli {
		_, err := g.run(ctx, "add", "--all")
		return err
	}
	repo, _, err := g.repo()
	if err != nil {
		return err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}
	return wt.AddWithOptions(&gogit.AddOptions{All: true})
}

// CommitStaged commits what is staged and returns the new commit.
func (g *Git) CommitStaged(ctx context.Context, message string) (string, error) {
	if g.cli {
		if _, err := g.run(ctx, "commit", "--quiet", "--no-verify", "--message", message); err != nil {
			return "", err
		}
		return g.Head(ctx)
	}
	repo, _, err := g.repo()
	if err != nil {
		return "", err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return "", err
	}
	sig := g.signature(repo)
	hash, err := wt.Commit(message, &gogit.CommitOptions{Author: &sig, Committer: &sig})
	if err != nil {
		return "", err
	}
	return hash.String(), nil
}

// Push pushes refspec, such as HEAD:refs/heads/main, to remote.
func (g *Git) Push(ctx context.Context, remote, refspec string) (err error) {
	if g.cli {
		_, err := g.runQuiet(ctx, "push", "--", remote, refspec)
		return err
	}
	repo, _, err := g.repo()
	if err != nil {
		return err
	}
	if from, to, ok := strings.Cut(refspec, ":"); ok && from == "HEAD" {
		head, err := repo.Head()
		if err != nil {
			return err
		}
		refspec = head.Name().String() + ":" + to
		if head.Name() == plumbing.HEAD {
			// A detached HEAD is pushed by its commit, through a ref of its own.
			pushRef := plumbing.ReferenceName("refs/endmin/push")
			if err := repo.Storer.SetReference(plumbing.NewHashReference(pushRef, head.Hash())); err != nil {
				return err
			}
			defer base.JoinErr(&err, func() error { return repo.Storer.RemoveReference(pushRef) })
			refspec = pushRef.String() + ":" + to
		}
	}
	err = repo.PushContext(ctx, &gogit.PushOptions{RemoteName: remote, RefSpecs: []config.RefSpec{config.RefSpec(refspec)}, Auth: authFor(g.goRemote(remote))})
	if errors.Is(err, gogit.NoErrAlreadyUpToDate) {
		return nil
	}
	return err
}

// RemoteHead is the branch the remote origin checks out by default, as
// origin/main, or empty when the clone does not know it.
func (g *Git) RemoteHead(ctx context.Context) string {
	if g.cli {
		out, err := g.text(ctx, "rev-parse", "--abbrev-ref", "origin/HEAD")
		if err != nil || out == "origin/HEAD" {
			return ""
		}
		return out
	}
	repo, _, err := g.repo()
	if err != nil {
		return ""
	}
	ref, err := repo.Reference(plumbing.NewRemoteReferenceName("origin", "HEAD"), false)
	if err != nil || ref.Type() != plumbing.SymbolicReference {
		return ""
	}
	return ref.Target().Short()
}

// CommitFiles are the files a commit changed against its first parent.
func (g *Git) CommitFiles(ctx context.Context, rev string) ([]string, error) {
	if strings.HasPrefix(rev, "-") {
		return nil, fmt.Errorf("git: %q is not a revision", rev)
	}
	if g.cli {
		out, err := g.run(ctx, "show", "--format=", "--name-only", "--no-renames", "-z", rev, "--")
		return split(out), err
	}
	repo, _, err := g.repo()
	if err != nil {
		return nil, err
	}
	hash, err := repo.ResolveRevision(plumbing.Revision(rev))
	if err != nil {
		return nil, err
	}
	commit, err := repo.CommitObject(*hash)
	if err != nil {
		return nil, err
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}
	var parentTree *object.Tree
	if parent, err := commit.Parent(0); err == nil {
		if parentTree, err = parent.Tree(); err != nil {
			return nil, err
		}
	}
	changes, err := object.DiffTree(parentTree, tree)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, c := range changes {
		files = append(files, cmpName(c))
	}
	return files, nil
}

// OnRemote are the branches of remotes whose history has the commit rev.
func (g *Git) OnRemote(ctx context.Context, rev string) ([]string, error) {
	if strings.HasPrefix(rev, "-") {
		return nil, fmt.Errorf("git: %q is not a revision", rev)
	}
	if g.cli {
		out, err := g.text(ctx, "branch", "--remotes", "--contains", rev)
		var branches []string
		for line := range strings.SplitSeq(out, "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.Contains(line, " -> ") {
				branches = append(branches, line)
			}
		}
		return branches, err
	}
	repo, _, err := g.repo()
	if err != nil {
		return nil, err
	}
	hash, err := repo.ResolveRevision(plumbing.Revision(rev))
	if err != nil {
		return nil, err
	}
	target, err := repo.CommitObject(*hash)
	if err != nil {
		return nil, err
	}
	refs, err := repo.References()
	if err != nil {
		return nil, err
	}
	var branches []string
	err = refs.ForEach(func(r *plumbing.Reference) error {
		if !r.Name().IsRemote() || r.Type() != plumbing.HashReference {
			return nil
		}
		tip, err := repo.CommitObject(r.Hash())
		if err != nil {
			return nil
		}
		if tip.Hash == target.Hash {
			branches = append(branches, r.Name().Short())
			return nil
		}
		if is, err := target.IsAncestor(tip); err == nil && is {
			branches = append(branches, r.Name().Short())
		}
		return nil
	})
	return branches, err
}

// authFor is how go-git signs in to a remote: the SSH agent or the usual key
// files for SSH, what git's store helper saved for HTTPS. git itself uses its
// own configuration instead.
func authFor(rawURL string) transport.AuthMethod {
	endpoint, err := transport.NewEndpoint(rawURL)
	if err != nil {
		return nil
	}
	switch endpoint.Protocol {
	case "ssh":
		user := endpoint.User
		if user == "" {
			user = "git"
		}
		if os.Getenv("SSH_AUTH_SOCK") != "" {
			if auth, err := ssh.NewSSHAgentAuth(user); err == nil {
				return auth
			}
		}
		if home, err := os.UserHomeDir(); err == nil {
			for _, name := range []string{"id_ed25519", "id_ecdsa", "id_rsa"} {
				if auth, err := ssh.NewPublicKeysFromFile(user, filepath.Join(home, ".ssh", name), ""); err == nil {
					return auth
				}
			}
		}
	case "http", "https":
		if endpoint.User != "" && endpoint.Password != "" {
			return &transporthttp.BasicAuth{Username: endpoint.User, Password: endpoint.Password}
		}
		if Credentials != nil {
			if user, password, ok := Credentials(endpoint.Host); ok {
				return &transporthttp.BasicAuth{Username: user, Password: password}
			}
		}
		return storedCredentials(endpoint.Host)
	}
	return nil
}

// storedCredentials are what git credential-store saved for host.
func storedCredentials(host string) transport.AuthMethod {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(home, ".git-credentials"))
	if err != nil {
		return nil
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		u, err := url.Parse(strings.TrimSpace(line))
		if err != nil || u.User == nil || u.Hostname() != host {
			continue
		}
		password, _ := u.User.Password()
		return &transporthttp.BasicAuth{Username: u.User.Username(), Password: password}
	}
	return nil
}
