package leases

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/lease"
)

type host struct {
	started []lease.Spec
	err     error
}

func (h *host) Start(_ context.Context, spec lease.Spec) (lease.Lease, error) {
	h.started = append(h.started, spec)
	return lease.Lease{ID: "lease-1", Spec: spec.Resolve("ops-1", "coding-1", true)}, h.err
}

func (h *host) Stop(context.Context, string) (lease.Lease, error) { return lease.Lease{}, h.err }
func (h *host) Held() []lease.Lease                                { return nil }

func TestLeaseStartChecksTheSpecAndSaysHowItEnds(t *testing.T) {
	if !json.Valid(startSchema) {
		t.Fatal("schema is not JSON")
	}
	h := &host{}
	tool := Start(h)
	res, err := tool.Run(t.Context(), json.RawMessage(`{"what":"pg","start":"docker run pg","stop":"docker run pg"}`), nil)
	if err != nil || !res.IsError || len(h.started) != 0 {
		t.Fatalf("a stop like the start went through: %+v", res)
	}
	res, err = tool.Run(t.Context(), json.RawMessage(`{"what":"pg","start":"docker run -d --name pg postgres","stop":"docker rm -f pg","stop_when":"once the tests pass"}`), nil)
	if err != nil || res.IsError || !strings.Contains(res.Text, "lease_stop once the tests pass") || !strings.Contains(res.Text, "run coding-1 ends") {
		t.Fatalf("start = %+v, %v", res, err)
	}
	h.err = errors.New("the user did not approve the lease")
	if res, _ := tool.Run(t.Context(), json.RawMessage(`{"what":"pg","start":"a","stop":"b"}`), nil); !res.IsError || !strings.Contains(res.Text, "did not approve") {
		t.Fatalf("refused start = %+v", res)
	}
	if res, _ := Start(nil).Run(t.Context(), json.RawMessage(`{"what":"pg","start":"a","stop":"b"}`), nil); !res.IsError {
		t.Fatalf("no host = %+v", res)
	}
}
