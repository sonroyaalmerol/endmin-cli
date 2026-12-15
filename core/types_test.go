package core

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/agent"
)

func TestTypesReturnsCodingOnly(t *testing.T) {
	types := Types()
	names := make([]string, 0, len(types))
	for _, typ := range types {
		names = append(names, typ.Name)
	}
	if !reflect.DeepEqual(names, []string{"coding"}) {
		t.Fatalf("Types() = %v, want [coding]", names)
	}
}

func TestLookupType(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr error
	}{
		{name: "empty defaults to coding", input: "", want: TypeCoding},
		{name: "trims and lowercases", input: " Coding ", want: TypeCoding},
		{name: "coding", input: "coding", want: TypeCoding},
		{name: "unknown", input: "sysadmin", wantErr: ErrUnknownType},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			typ, err := LookupType(tt.input)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("LookupType(%q) error = %v, want %v", tt.input, err, tt.wantErr)
			}
			if tt.wantErr != nil {
				return
			}
			if typ.Name != tt.want {
				t.Fatalf("LookupType(%q) = %q, want %q", tt.input, typ.Name, tt.want)
			}
		})
	}
}

func TestNewRejectsUnknownWorkflowType(t *testing.T) {
	_, err := NewHost(context.Background(), &agent.Runtime{}, Options{
		AgentDir:     t.TempDir(),
		WorkflowType: "nope",
	})
	if !errors.Is(err, ErrUnknownType) {
		t.Fatalf("New error = %v, want ErrUnknownType", err)
	}
}

func TestHostDefaultsToCodingWorkflowType(t *testing.T) {
	fixture := newFixture(t, nil)
	if got := fixture.host.WorkflowType(); got != TypeCoding {
		t.Fatalf("WorkflowType() = %q, want %q", got, TypeCoding)
	}
	if got := fixture.host.State().WorkflowType; got != TypeCoding {
		t.Fatalf("State().WorkflowType = %q, want %q", got, TypeCoding)
	}
	if got := fixture.host.Snapshot().WorkflowType; got != TypeCoding {
		t.Fatalf("Snapshot().WorkflowType = %q, want %q", got, TypeCoding)
	}
}
