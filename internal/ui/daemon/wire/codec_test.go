package wire

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

var sink []byte

func TestValueFrameMatchesFrameForPushes(t *testing.T) {
	changes := Changes{Seq: 7, Patches: []view.Patch{{Op: view.Grow, ID: "title", Text: "hello"}}, Run: "run-1"}
	changesRaw, err := Marshal(changes)
	if err != nil {
		t.Fatal(err)
	}
	bytesRaw, err := Marshal([]byte{1, 2, 3})
	if err != nil {
		t.Fatal(err)
	}
	emptyRaw, err := Marshal([]byte{})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		value ValueFrame
		raw   Frame
	}{
		{"changes", ValueFrame{Push: PushScreen, Key: "s", Data: changes}, Frame{Push: PushScreen, Key: "s", Data: changesRaw}},
		{"bytes", ValueFrame{Push: PushScreen, Key: "s", Data: []byte{1, 2, 3}}, Frame{Push: PushScreen, Key: "s", Data: bytesRaw}},
		{"empty bytes", ValueFrame{Push: PushScreen, Key: "s", Data: []byte{}}, Frame{Push: PushScreen, Key: "s", Data: emptyRaw}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Marshal(tc.value)
			if err != nil {
				t.Fatalf("encode ValueFrame: %v", err)
			}
			want, err := Marshal(tc.raw)
			if err != nil {
				t.Fatalf("encode Frame: %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("ValueFrame encoded %x, want Frame bytes %x", got, want)
			}
		})
	}
}

func TestValueFrameMatchesFrameForReplies(t *testing.T) {
	hello := HelloResult{Version: 2, Build: "dev", AgentDir: "/home/user/.endmin", Home: "/home/user", Local: true, Runs: 3, Web: "http://127.0.0.1:8080", Tailnet: &Tailnet{Up: true, Name: "box", URL: "https://box.tailnet"}}
	helloRaw, err := Marshal(hello)
	if err != nil {
		t.Fatal(err)
	}
	fail := Fail(ErrDisconnected)
	cases := []struct {
		name  string
		value ValueFrame
		raw   Frame
	}{
		{"result", ValueFrame{ID: 1, Result: hello}, Frame{ID: 1, Result: helloRaw}},
		{"error", ValueFrame{ID: 2, Error: fail}, Frame{ID: 2, Error: fail}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Marshal(tc.value)
			if err != nil {
				t.Fatalf("encode ValueFrame: %v", err)
			}
			want, err := Marshal(tc.raw)
			if err != nil {
				t.Fatalf("encode Frame: %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("ValueFrame encoded %x, want Frame bytes %x", got, want)
			}
		})
	}
}

func TestValueFrameTypedNilResultEncodesNull(t *testing.T) {
	got, err := Marshal(ValueFrame{ID: 1, Result: (*struct{})(nil)})
	if err != nil {
		t.Fatalf("encode ValueFrame: %v", err)
	}
	want, err := Marshal(Frame{ID: 1, Result: Raw{0xf6}})
	if err != nil {
		t.Fatalf("encode Frame: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("ValueFrame encoded %x, want Frame bytes %x", got, want)
	}
	var frame Frame
	if err := Unmarshal(got, &frame); err != nil {
		t.Fatalf("decode Frame: %v", err)
	}
	if !bytes.Equal(frame.Result, []byte{0xf6}) {
		t.Fatalf("decoded Result = %x, want cbor null f6", frame.Result)
	}
}

func TestValueFrameDecodesPushPayload(t *testing.T) {
	changes := Changes{Seq: 7, Patches: []view.Patch{{Op: view.Grow, ID: "title", Text: "hello"}}, Run: "run-1"}
	encoded, err := Marshal(ValueFrame{Push: PushScreen, Key: "s", Data: changes})
	if err != nil {
		t.Fatal(err)
	}
	var frame Frame
	if err := Unmarshal(encoded, &frame); err != nil {
		t.Fatal(err)
	}
	if frame.Push != PushScreen || frame.Key != "s" {
		t.Fatalf("decoded push = %q on %q, want %q on s", frame.Push, frame.Key, PushScreen)
	}
	var got Changes
	if err := Unmarshal(frame.Data, &got); err != nil {
		t.Fatalf("decode Data: %v", err)
	}
	if !reflect.DeepEqual(got, changes) {
		t.Fatalf("decoded changes = %+v, want %+v", got, changes)
	}
}

func TestValueFrameDecodesReplyResult(t *testing.T) {
	hello := HelloResult{Version: 2, Build: "dev", AgentDir: "/home/user/.endmin", Home: "/home/user", Local: true, Runs: 3, Web: "http://127.0.0.1:8080", Tailnet: &Tailnet{Up: true, Name: "box", URL: "https://box.tailnet"}}
	encoded, err := Marshal(ValueFrame{ID: 1, Result: hello})
	if err != nil {
		t.Fatal(err)
	}
	var frame Frame
	if err := Unmarshal(encoded, &frame); err != nil {
		t.Fatal(err)
	}
	if frame.ID != 1 {
		t.Fatalf("decoded ID = %d, want 1", frame.ID)
	}
	var got HelloResult
	if err := Unmarshal(frame.Result, &got); err != nil {
		t.Fatalf("decode Result: %v", err)
	}
	if !reflect.DeepEqual(got, hello) {
		t.Fatalf("decoded result = %+v, want %+v", got, hello)
	}
}

func TestValueFrameDecodesRequestParams(t *testing.T) {
	params := HelloParams{Version: Version, Client: "tui"}
	encoded, err := Marshal(ValueFrame{ID: 2, Method: Hello, Params: params})
	if err != nil {
		t.Fatal(err)
	}
	var frame Frame
	if err := Unmarshal(encoded, &frame); err != nil {
		t.Fatal(err)
	}
	if frame.ID != 2 || frame.Method != Hello {
		t.Fatalf("decoded request = id %d method %q, want id 2 method %q", frame.ID, frame.Method, Hello)
	}
	var got HelloParams
	if err := Unmarshal(frame.Params, &got); err != nil {
		t.Fatalf("decode Params: %v", err)
	}
	if got != params {
		t.Fatalf("decoded params = %+v, want %+v", got, params)
	}
}

func BenchmarkFrameEncodePush(b *testing.B) {
	changes := Changes{Seq: 7, Patches: []view.Patch{{Op: view.Grow, ID: "title", Text: "hello"}}, Run: "run-1"}
	b.ReportAllocs()
	for b.Loop() {
		line, err := Marshal(ValueFrame{Push: PushScreen, Key: "s", Data: changes})
		if err != nil {
			b.Fatal(err)
		}
		sink = line
	}
}

func BenchmarkFrameEncodeReply(b *testing.B) {
	hello := HelloResult{Version: 2, Build: "dev", AgentDir: "/home/user/.endmin", Home: "/home/user", Local: true, Runs: 3, Web: "http://127.0.0.1:8080", Tailnet: &Tailnet{Up: true, Name: "box", URL: "https://box.tailnet"}}
	b.ReportAllocs()
	for b.Loop() {
		line, err := Marshal(ValueFrame{ID: 1, Result: hello})
		if err != nil {
			b.Fatal(err)
		}
		sink = line
	}
}
