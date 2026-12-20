package cbor

import (
	"bytes"
	"testing"
)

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

func TestEncoderStreamsValues(t *testing.T) {
	type event struct {
		Seq  int    `json:"seq"`
		Text string `json:"text"`
	}
	want := []event{{Seq: 1, Text: "first"}, {Seq: 2, Text: "second"}}
	var buf bytes.Buffer
	enc := NewEncoder(&buf)
	for _, v := range want {
		if err := enc.Encode(v); err != nil {
			t.Fatalf("encode %+v: %v", v, err)
		}
	}
	dec := NewDecoder(&buf)
	for i, w := range want {
		var got event
		if err := dec.Decode(&got); err != nil {
			t.Fatalf("decode value %d: %v", i, err)
		}
		if got != w {
			t.Fatalf("value %d = %+v, want %+v", i, got, w)
		}
	}
}

func TestEncoderMatchesMarshal(t *testing.T) {
	in := struct {
		A int    `cbor:"a"`
		B string `cbor:"b"`
	}{A: 1, B: "two"}
	want, err := Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := NewEncoder(&buf).Encode(in); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("Encode wrote %x, want Marshal bytes %x", buf.Bytes(), want)
	}
	buf.Reset()
	if err := MarshalToBuffer(in, &buf); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("MarshalToBuffer wrote %x, want Marshal bytes %x", buf.Bytes(), want)
	}
}
