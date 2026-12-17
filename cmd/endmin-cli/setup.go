package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"

	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/desktop"
	"github.com/sonroyaalmerol/endmin-cli/internal/setup"
	tuipkg "github.com/sonroyaalmerol/endmin-cli/internal/tui"
)

// runSetup goes through the daemon's setup in plain text, line by line. It is
// all a frontend has to do for it: show the steps, draw a question by its
// kind, send the answer.
func runSetup(args []string, in io.Reader, out io.Writer) (err error) {
	flags := flag.NewFlagSet("endmin-cli setup", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	dir := flags.String("agent-dir", "", "agent state directory")
	remote := flags.String("remote", "", remoteUsage)
	if err := flags.Parse(args); err != nil {
		return err
	}
	agentDir, err := resolveAgentDir(*dir)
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
	if err := c.Watch(ctx, wire.TopicSetup, ""); err != nil {
		return err
	}
	p := &plainSetup{setup: c.Setup(), out: out, want: make(chan bool, 1), lines: make(chan string)}
	var wg sync.WaitGroup
	wg.Go(func() { p.read(ctx, in) })
	if err := p.run(ctx); err != nil {
		return err
	}
	close(p.want)
	wg.Wait()
	return nil
}

type plainSetup struct {
	setup tuipkg.Setup
	out   io.Writer
	// want asks for a line, which is true for a secret, and lines brings it.
	// waiting says one is asked for already.
	want    chan bool
	lines   chan string
	waiting bool
}

// read brings the lines asked for, and closes lines at the end. A secret is
// not shown while it is typed.
func (p *plainSetup) read(ctx context.Context, in io.Reader) {
	defer close(p.lines)
	lines := bufio.NewReader(in)
	for secret := range p.want {
		var line string
		var err error
		file, ok := in.(*os.File)
		if hide := secret && ok && term.IsTerminal(int(file.Fd())); hide {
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

// ask has the next line read, unless one is being read already.
func (p *plainSetup) ask(secret bool) {
	if !p.waiting {
		p.waiting = true
		select {
		case p.want <- secret:
		default: // the reader is at the end
		}
	}
}

func (p *plainSetup) say(format string, args ...any) error {
	_, err := fmt.Fprintf(p.out, format, args...)
	return err
}

var errLeft = errors.New("left")

func (p *plainSetup) run(ctx context.Context) error {
	for {
		status, err := p.settled(ctx)
		if err != nil {
			return err
		}
		if err := p.list(status); err != nil {
			return err
		}
		p.ask(false)
		var answer string
		var ok bool
		select {
		case answer, ok = <-p.lines:
		case <-ctx.Done():
			return ctx.Err()
		}
		p.waiting = false
		if !ok || answer == "" || answer == "q" {
			p.setup.Seen()
			return nil
		}
		at, err := strconv.Atoi(answer)
		if err != nil || at < 1 || at > len(status.Steps) {
			continue
		}
		step := status.Steps[at-1]
		p.setup.Start(step.ID)
		if err := p.take(ctx, step.ID); err != nil && !errors.Is(err, errLeft) {
			return err
		}
	}
}

// settled is the setup once the daemon knows how every step stands, or soon
// after.
func (p *plainSetup) settled(ctx context.Context) (setup.Status, error) {
	late := time.NewTimer(5 * time.Second)
	defer late.Stop()
	for {
		status := p.setup.Status()
		working := slices.ContainsFunc(status.Steps, func(s setup.Step) bool { return s.State == setup.Working })
		if len(status.Steps) > 0 && !working {
			return status, nil
		}
		select {
		case <-p.setup.Changes():
		case <-late.C:
			return status, nil
		case <-ctx.Done():
			return status, ctx.Err()
		}
	}
}

func (p *plainSetup) list(status setup.Status) error {
	err := p.say("\nGetting started\n\n")
	for i, step := range status.Steps {
		mark, note := " ", step.Why
		if step.State == setup.Done {
			mark, note = "✓", step.Detail
		} else if step.Detail != "" {
			note = step.Detail
		}
		if step.Required && step.State != setup.Done {
			note = "(needed) " + note
		}
		err = errors.Join(err, p.say(" %s %d. %s\n      %s\n", mark, i+1, step.Title, note))
	}
	return errors.Join(err, p.say("\nNumber of a step, or enter to finish: "))
}

// take follows a step until it is over. An empty line puts it off.
func (p *plainSetup) take(ctx context.Context, id string) error {
	drawn, doing := "", ""
	started := false
	for {
		var step setup.Step
		for _, s := range p.setup.Status().Steps {
			if s.ID == id {
				step = s
			}
		}
		q := step.Question
		switch {
		case q != nil:
			started = true
			if q.ID != drawn {
				drawn = q.ID
				if err := p.draw(ctx, id, *q); err != nil {
					return err
				}
			}
		case step.State == setup.Working:
			started = true
			if step.Detail != doing {
				doing = step.Detail
				if err := p.say("%s…\n", doing); err != nil {
					return err
				}
			}
		case started || step.State == setup.Done && drawn != "":
			return p.say("%s\n", strings.TrimSuffix(step.Title+": "+step.Detail, ": "))
		}
		var typed chan string
		if q != nil {
			p.ask(q.Kind == setup.Secret || q.PasteSecret)
			typed = p.lines
		}
		select {
		case <-p.setup.Changes():
		case answer, ok := <-typed:
			p.waiting = false
			if !ok || answer == "" && q.Default == "" && (q.Kind != setup.Link || q.Paste != "") {
				p.setup.Leave(id)
				return errLeft
			}
			if q.Kind == setup.Link && q.Paste == "" {
				continue // it goes on by itself
			}
			if answer == "" {
				answer = q.Default
			}
			if at, err := strconv.Atoi(answer); q.Kind == setup.Choice && err == nil && at >= 1 && at <= len(q.Options) {
				answer = q.Options[at-1].ID
			}
			p.setup.Answer(id, q.ID, answer)
		}
	}
}

func (p *plainSetup) draw(ctx context.Context, id string, q setup.Question) error {
	err := p.say("\n%s\n", q.Prompt)
	if q.Error != "" {
		err = errors.Join(err, p.say("! %s\n", q.Error))
	}
	if q.Note != "" {
		err = errors.Join(err, p.say("%s\n", q.Note))
	}
	if q.URL != "" {
		err = errors.Join(err, p.say("\n  %s\n", q.URL))
	}
	if q.Code != "" {
		err = errors.Join(err, p.say("  Code: %s\n", q.Code))
	}
	for i, option := range q.Options {
		err = errors.Join(err, p.say(" %d. %s  %s\n", i+1, option.Label, option.Note))
	}
	switch {
	case q.Kind == setup.Link && q.Error == "":
		p.setup.Opened(ctx, id, q)
		if openErr := desktop.OpenURL(ctx, q.URL); openErr != nil {
			err = errors.Join(err, p.say("Open the page in a browser.\n"))
		}
		if q.Paste != "" {
			err = errors.Join(err, p.say("Paste %s, or enter to put it off: ", q.Paste))
		}
	case q.Default != "":
		err = errors.Join(err, p.say("[%s]: ", q.Default))
	default:
		err = errors.Join(err, p.say("Enter to put it off: "))
	}
	return err
}
