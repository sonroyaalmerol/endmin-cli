package toolloop_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestLoopAsksAgainWithoutAForcedToolWhenTheModelRefusesIt(t *testing.T) {
	var mu sync.Mutex
	var choices []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var request map[string]any
		if err := json.Unmarshal(body, &request); err != nil {
			t.Errorf("decode body: %v", err)
		}
		mu.Lock()
		choices = append(choices, request["tool_choice"])
		index := len(choices) - 1
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if _, forced := request["tool_choice"].(map[string]any); forced {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"tool_choice: type \"tool\" and \"any\" are not supported for this model."}}`)
			return
		}
		reply := submitValueReply(discoverMarkdown(), "advance", discoverValue)
		if index < 2 {
			reply = textReply("I am done thinking.")
		}
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	output, err := testLoop(t, srv.URL, t.TempDir(), spec.StageDiscover, nil).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if output.Outcome != spec.OutcomeAdvance {
		t.Fatalf("output = %+v", output)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(choices) != 4 || choices[0] != "auto" || choices[1] != "auto" || choices[3] != "auto" {
		t.Fatalf("tool_choice per request = %v, want auto, auto, forced, then auto", choices)
	}
}
