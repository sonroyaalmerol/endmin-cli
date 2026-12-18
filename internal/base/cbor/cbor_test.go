package cbor

import "testing"

func TestInvalidUTF8RoundTrips(t *testing.T) {
	type event struct {
		Text string `json:"text"`
	}
	in := event{Text: "head -5 /usr/bin/greet: \x9b\xff\x00ELF"}
	data, err := Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out event
	if err := Unmarshal(data, &out); err != nil {
		t.Fatalf("typed decode: %v", err)
	}
	if out != in {
		t.Fatalf("out = %q, want %q", out.Text, in.Text)
	}
	var loose any
	if err := Unmarshal(data, &loose); err != nil {
		t.Fatalf("untyped decode: %v", err)
	}
}
