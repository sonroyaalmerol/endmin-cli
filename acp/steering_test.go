package acp_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
)

func TestSteeringRequestUnsupportedWithoutHandler(t *testing.T) {
	u := &updates{}
	_, fake := newAgent(t, handlerWith(u))
	var result acp.TakeSteeringResult
	err := fake.Call(context.Background(), acp.MethodTakeSteering, acp.TakeSteeringParams{SessionID: "s"}, &result)
	var rpcErr *acp.RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("error = %v", err)
	}
	if rpcErr.Code != acp.CodeMethodNotFound {
		t.Fatalf("code = %d", rpcErr.Code)
	}
}

func TestSteeringRequestReturnsMessages(t *testing.T) {
	var gotSession string
	_, fake := newAgent(t, acp.ClientHandlers{
		Steering: func(_ context.Context, req acp.TakeSteeringParams) (acp.TakeSteeringResult, error) {
			gotSession = req.SessionID
			return acp.TakeSteeringResult{Messages: []string{"steer A"}}, nil
		},
	})
	var result acp.TakeSteeringResult
	if err := fake.Call(context.Background(), acp.MethodTakeSteering, acp.TakeSteeringParams{SessionID: "session-7"}, &result); err != nil {
		t.Fatal(err)
	}
	if gotSession != "session-7" {
		t.Fatalf("session = %q, want session-7", gotSession)
	}
	if !slices.Equal(result.Messages, []string{"steer A"}) {
		t.Fatalf("messages = %q", result.Messages)
	}
}

func TestSteeringRequestMapsRPCError(t *testing.T) {
	_, fake := newAgent(t, acp.ClientHandlers{
		Steering: func(context.Context, acp.TakeSteeringParams) (acp.TakeSteeringResult, error) {
			return acp.TakeSteeringResult{}, &acp.RPCError{Code: acp.CodeCancelled, Message: "stopped"}
		},
	})
	var result acp.TakeSteeringResult
	err := fake.Call(context.Background(), acp.MethodTakeSteering, acp.TakeSteeringParams{SessionID: "s"}, &result)
	var rpcErr *acp.RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("error = %v", err)
	}
	if rpcErr.Code != acp.CodeCancelled || rpcErr.Message != "stopped" {
		t.Fatalf("rpc error = %+v", rpcErr)
	}
}
