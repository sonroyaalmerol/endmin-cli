package base_test

import (
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"io"
	"net"
	"os"
	"strings"
	"testing"
)

func TestIgnoreClosed(t *testing.T) {
	unrelated := errors.New("unrelated")
	tests := []struct {
		name    string
		in      error
		wantNil bool
	}{
		{name: "nil", in: nil, wantNil: true},
		{name: "os.ErrClosed", in: os.ErrClosed, wantNil: true},
		{name: "wrapped os.ErrClosed", in: fmt.Errorf("close: %w", os.ErrClosed), wantNil: true},
		{name: "net.ErrClosed", in: net.ErrClosed, wantNil: true},
		{name: "wrapped net.ErrClosed", in: fmt.Errorf("close: %w", net.ErrClosed), wantNil: true},
		{name: "io.ErrClosedPipe", in: io.ErrClosedPipe, wantNil: true},
		{name: "wrapped io.ErrClosedPipe", in: fmt.Errorf("close: %w", io.ErrClosedPipe), wantNil: true},
		{name: "os.ErrProcessDone", in: os.ErrProcessDone, wantNil: true},
		{name: "wrapped os.ErrProcessDone", in: fmt.Errorf("signal: %w", os.ErrProcessDone), wantNil: true},
		{name: "unrelated", in: unrelated},
		{name: "wrapped unrelated", in: fmt.Errorf("do: %w", unrelated)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := base.IgnoreClosed(tt.in)
			if tt.wantNil {
				if got != nil {
					t.Fatalf("IgnoreClosed(%v) = %v, want nil", tt.in, got)
				}
				return
			}
			if !errors.Is(got, tt.in) {
				t.Fatalf("IgnoreClosed(%v) = %v, want the same error", tt.in, got)
			}
		})
	}
}

func TestJoin(t *testing.T) {
	prior := errors.New("prior")
	next := errors.New("next")
	tests := []struct {
		name  string
		prior error
		fnErr error
		want  []error
	}{
		{name: "both nil", prior: nil, fnErr: nil},
		{name: "prior only", prior: prior, fnErr: nil, want: []error{prior}},
		{name: "fn only", prior: nil, fnErr: next, want: []error{next}},
		{name: "both", prior: prior, fnErr: next, want: []error{prior, next}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.prior
			base.JoinErr(&err, func() error { return tt.fnErr })
			if len(tt.want) == 0 {
				if err != nil {
					t.Fatalf("Join = %v, want nil", err)
				}
				return
			}
			for _, want := range tt.want {
				if !errors.Is(err, want) {
					t.Fatalf("Join = %v, want it to contain %v", err, want)
				}
			}
		})
	}
}

func TestRecover(t *testing.T) {
	var caught error
	func() {
		defer base.Recover(func(err error) { caught = err })
		panic("boom")
	}()
	if caught == nil {
		t.Fatal("Recover did not report the panic")
	}
	if !strings.Contains(caught.Error(), "boom") {
		t.Fatalf("reported error = %v", caught)
	}
	if !strings.Contains(caught.Error(), "goroutine") {
		t.Fatalf("reported error is missing the stack: %v", caught)
	}
	called := false
	func() {
		defer base.Recover(func(error) { called = true })
	}()
	if called {
		t.Fatal("Recover reported a nil panic")
	}
	func() {
		defer base.Recover(nil)
		panic("no reporter")
	}()
}
