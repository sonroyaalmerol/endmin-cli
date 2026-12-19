package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/term"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/cli"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/desktop"
	tuipkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// runSetup goes through the daemon's setup in plain text, line by line, such
// as over a connection that has no real terminal.
func runSetup(args []string, in io.Reader, out io.Writer) (err error) {
	flags := flag.NewFlagSet("endmin-cli setup", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	dir := flags.String("agent-dir", "", "agent state directory")
	remote := flags.String("remote", "", remoteUsage)
	if err := flags.Parse(args); err != nil {
		return err
	}
	agentDir, err := cli.AgentDir(*dir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, err := connect(ctx, where{agentDir: agentDir, remote: *remote}, "setup", nil)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, c.Close()) }()
	screen := c.Screen(view.Begin{})
	defer screen.Close()
	screen.Do(view.Event{Do: "/setup"})
	return runPlain(ctx, screen, in, out)
}

// runPlain follows the screen until it is done. A read still blocked on stdin
// is left to return once the input ends, so a dialog that closes on its own
// does not hold the exit.
func runPlain(ctx context.Context, screen tuipkg.Screen, in io.Reader, out io.Writer) error {
	p := &plain{screen: screen, out: out, want: make(chan bool, 1), lines: make(chan string)}
	var wg sync.WaitGroup
	wg.Go(func() { p.read(ctx, in) })
	err := p.follow(ctx)
	close(p.want)
	if err == nil && !p.waiting {
		wg.Wait()
	}
	return err
}

// plain is the smallest frontend there can be: it draws the question on the
// daemon's screen as text and sends what was typed. That it does for the
// setup is the daemon's doing.
type plain struct {
	screen tuipkg.Screen
	out    io.Writer
	// want asks for a line, which is true for a secret, and lines brings it.
	// waiting says one is asked for already.
	want    chan bool
	lines   chan string
	waiting bool
}

// read brings the lines asked for, and closes lines at the end. A secret is
// not shown while it is typed.
func (p *plain) read(ctx context.Context, in io.Reader) {
	defer close(p.lines)
	lines := bufio.NewReader(in)
	for secret := range p.want {
		var line string
		var err error
		if file, ok := in.(*os.File); ok && secret && term.IsTerminal(int(file.Fd())) {
			var typed []byte
			typed, err = term.ReadPassword(int(file.Fd()))
			line = string(typed)
		} else {
			line, err = lines.ReadString('\n')
		}
		if err != nil && line == "" {
			return
		}
		select {
		case p.lines <- strings.TrimSpace(line):
		case <-ctx.Done():
			return
		}
	}
}

func (p *plain) follow(ctx context.Context) error {
	page := view.NewScreen()
	var drawn view.Node
	opened := false
	for {
		select {
		case <-p.screen.Wake():
			for _, patch := range p.screen.Patches() {
				page.Apply(patch)
				for _, node := range patch.Nodes {
					if node.Kind != view.Notice {
						continue
					}
					if err := p.say("%s\n", node.Text); err != nil {
						return err
					}
				}
			}
			var node view.Node
			if nodes := page.Slots[view.Dialog]; len(nodes) > 0 {
				node = nodes[0]
			}
			if node.ID == "" && opened {
				return nil
			}
			if node.ID == "" || view.Same([]view.Node{node}, []view.Node{drawn}) {
				continue
			}
			opened, drawn = true, node
			if err := p.draw(ctx, node); err != nil {
				return err
			}
		case line, ok := <-p.lines:
			p.waiting = false
			if !ok {
				return nil
			}
			p.answer(drawn, line)
			drawn = view.Node{ID: drawn.ID}
		case <-ctx.Done():
			return nil
		}
	}
}

func (p *plain) say(format string, args ...any) error {
	_, err := fmt.Fprintf(p.out, format, args...)
	return err
}

func (p *plain) draw(ctx context.Context, node view.Node) error {
	err := p.say("\n%s\n", node.Label)
	for _, text := range []string{node.Text, node.Detail, node.URL} {
		if text != "" {
			err = errors.Join(err, p.say("%s\n", text))
		}
	}
	for _, child := range node.Children {
		err = errors.Join(err, p.say("! %s\n", child.Text))
	}
	for i, option := range node.Options {
		err = errors.Join(err, p.say("%3d. %s  %s\n", i+1, option.Label, option.Detail))
		if option.Doc != "" {
			err = errors.Join(err, p.say("     %s\n", option.Doc))
		}
	}
	if node.Open {
		p.screen.CatchReturn(node.URL, node.Do)
		if openErr := desktop.OpenURL(ctx, node.URL); openErr != nil {
			err = errors.Join(err, p.say("Open the page in a browser.\n"))
		}
	}
	if node.Kind == view.List && len(node.Options) == 0 {
		return errors.Join(err, p.say("%s\n", node.Empty))
	}
	hint := "Number, or enter to go back: "
	if node.Kind == view.Field {
		hint = "Answer, or enter to go back: "
		if node.Value != "" {
			hint = "[" + node.Value + "]: "
		} else if node.Hint != "" {
			hint = node.Hint + ", or enter to go back: "
		}
	}
	if !p.waiting {
		p.waiting = true
		select {
		case p.want <- node.Secret:
		default: // the reader is at the end
		}
	}
	return errors.Join(err, p.say("%s", hint))
}

func (p *plain) answer(node view.Node, line string) {
	if line == "" && node.Kind == view.Field {
		line = node.Value
	}
	if line == "" {
		for _, action := range node.Actions {
			if action.Key == "esc" {
				p.screen.Do(view.Event{Do: action.Do})
			}
		}
		return
	}
	if at, err := strconv.Atoi(line); node.Kind == view.List && err == nil && at >= 1 && at <= len(node.Options) {
		line = node.Options[at-1].ID
	}
	p.screen.Do(view.Event{Do: node.Do, Value: line})
}
