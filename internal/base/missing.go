package base

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
)

// ProgramGetter gets a program that is not installed, such as by asking the
// user to install it. It returns nil once the program can be run.
type ProgramGetter func(ctx context.Context, program string) error

const NotOnPath = "is not installed, or not on PATH"

type getterKey struct{}

// WithProgramGetter has commands that run with the context ask get for their
// program when it is missing. A nil get stops that.
func WithProgramGetter(ctx context.Context, get ProgramGetter) context.Context {
	return context.WithValue(ctx, getterKey{}, get)
}

// GetProgram handles err, which starting program with ctx gave. It reports
// whether the program was missing and is there now, so that starting it again
// is worth it; otherwise the error to pass on, which says in plain words when
// the program is missing.
func GetProgram(ctx context.Context, program string, err error) (again bool, _ error) {
	if !errors.Is(err, exec.ErrNotFound) {
		return false, err
	}
	get, ok := ctx.Value(getterKey{}).(ProgramGetter)
	if !ok || get == nil {
		return false, fmt.Errorf("%s "+NotOnPath+": %w", program, err)
	}
	if getErr := get(ctx, program); getErr != nil {
		return false, fmt.Errorf("%w: %w", getErr, err)
	}
	return true, nil
}

// EnsureProgram resolves a runner without executing any project code.
func EnsureProgram(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := exec.LookPath(name)
	if err == nil {
		return nil
	}
	if again, err := GetProgram(ctx, name, err); !again {
		return err
	}
	_, err = exec.LookPath(name)
	return err
}
