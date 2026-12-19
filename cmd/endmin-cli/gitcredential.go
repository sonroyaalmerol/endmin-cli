package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/cli"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/client"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/wire"
	setupsteps "github.com/sonroyaalmerol/endmin-cli/internal/ui/setup/steps"
)

// gitCredentialCommand is what git runs to sign in (see gitcredentials(7)).
const gitCredentialCommand = "git-credential"

// signInGit has every git that the daemon or its agents run sign in through
// the daemon, after the user's own helpers had their turn. The setting goes
// by the environment, so nothing is written to the user's git configuration.
func signInGit(ctx context.Context, agentDir string, credentials *setupsteps.Credentials) error {
	git.Credentials = func(host string) (user, password string, ok bool) {
		user, password, err := credentials.Get(ctx, host, "")
		return user, password, err == nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	quote := func(text string) string {
		return "'" + strings.ReplaceAll(filepath.ToSlash(text), "'", `'\''`) + "'"
	}
	helper := "!" + quote(exe) + " " + gitCredentialCommand + " --agent-dir " + quote(agentDir)
	count, err := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	if err != nil {
		count = 0
	}
	for i := range count {
		// A daemon started again in place set it already.
		if os.Getenv("GIT_CONFIG_VALUE_"+strconv.Itoa(i)) == helper {
			return nil
		}
	}
	at := strconv.Itoa(count)
	return errors.Join(
		os.Setenv("GIT_CONFIG_KEY_"+at, "credential.helper"),
		os.Setenv("GIT_CONFIG_VALUE_"+at, helper),
		os.Setenv("GIT_CONFIG_COUNT", strconv.Itoa(count+1)),
	)
}

// gitCredential answers git: it gets a password, or is told of one that did
// not work. It never starts a daemon, and says nothing when it knows none, so
// that git goes on as it would without.
func gitCredential(args []string, in io.Reader, out io.Writer) (err error) {
	flags := flag.NewFlagSet("endmin-cli "+gitCredentialCommand, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	dir := flags.String("agent-dir", "", "agent state directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	asked := map[string]string{}
	lines := bufio.NewScanner(in)
	for lines.Scan() {
		if key, value, ok := strings.Cut(lines.Text(), "="); ok {
			asked[key] = value
		}
	}
	if err := lines.Err(); err != nil {
		return err
	}
	action := flags.Arg(0)
	if asked["protocol"] != "https" || asked["host"] == "" || action != "get" && action != "erase" {
		return nil
	}
	agentDir, err := cli.AgentDir(*dir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	c, err := client.Dial(ctx, client.Options{Dial: dialer(agentDir), Name: "git"})
	if err != nil {
		return nil // no daemon, nothing to say
	}
	defer func() { err = errors.Join(err, c.Close()) }()
	if action == "erase" {
		return c.Call(ctx, wire.GitRefused, wire.GitCredential{Host: asked["host"], Password: asked["password"]}, nil)
	}
	signIn, err := c.GitCredential(ctx, asked["host"], asked["path"])
	if err != nil {
		return fmt.Errorf("endmin: %w", err)
	}
	_, err = fmt.Fprintf(out, "username=%s\npassword=%s\n", signIn.User, signIn.Password)
	return err
}
