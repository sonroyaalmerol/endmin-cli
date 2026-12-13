package anim

import (
	"testing"
	"time"
)

func TestFrameSequenceAndCadence(t *testing.T) {
	base := time.Unix(1700000000, 0).UTC()
	first := Frame(base)
	for i := 0; i < len(Frames)*2; i++ {
		got := Frame(base.Add(time.Duration(i) * frameDelay))
		want := Frames[i%len(Frames)]
		if got != want {
			t.Fatalf("frame %d = %q, want %q", i, got, want)
		}
	}
	if Frame(base.Add(frameDelay/2)) != first {
		t.Fatal("the frame changed before the cadence elapsed")
	}
}

func TestSpinnerAdvance(t *testing.T) {
	base := time.Unix(1700000000, 0).UTC()
	var spinner Spinner
	spinner.Advance(base)
	if got, want := spinner.Render(), Frame(base); got != want {
		t.Fatalf("render = %q, want %q", got, want)
	}
	if len(Frames) != 10 {
		t.Fatalf("frames = %d, want 10", len(Frames))
	}
}
