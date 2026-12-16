// Package command is how the harness runs programs. Its parts:
//
//   - execrun starts processes on this machine
//   - remote runs shell commands on a target, this machine or an ssh host
//   - shell reads command lines into the programs they run, and judges
//     whether they only read and how risky they are
package command

import (
	"context"
	"io"
	"time"
)

// RunOpts configures one command a Runner starts.
type RunOpts struct {
	Env       []string
	Cwd       string
	Stdin     io.Reader
	Timeout   time.Duration
	Idle      time.Duration
	MaxBuffer int
}

// Result is how a command a Runner started ended.
type Result struct {
	Stdout    string
	Stderr    string
	Code      int
	Killed    bool
	Truncated bool
}

// Runner starts the commands a workflow needs, such as git and test runs.
type Runner interface {
	Run(ctx context.Context, name string, args []string, opts RunOpts, onLine func(string)) (Result, error)
}
