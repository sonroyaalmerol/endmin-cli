package tui

import (
	"testing"
	"time"
)

func TestFrameSequenceAndCadence(t *testing.T) {
	base := time.Unix(1700000000, 0).UTC()
	first := SpinnerFrame(base)
	for i := 0; i < len(SpinnerFrames)*2; i++ {
		got := SpinnerFrame(base.Add(time.Duration(i) * frameDelay))
		want := SpinnerFrames[i%len(SpinnerFrames)]
		if got != want {
			t.Fatalf("frame %d = %q, want %q", i, got, want)
		}
	}
	if SpinnerFrame(base.Add(frameDelay/2)) != first {
		t.Fatal("the frame changed before the cadence elapsed")
	}
}

func TestSpinnerAdvance(t *testing.T) {
	base := time.Unix(1700000000, 0).UTC()
	var spinner Spinner
	spinner.Advance(base)
	if got, want := spinner.Render(), SpinnerFrame(base); got != want {
		t.Fatalf("render = %q, want %q", got, want)
	}
	if len(SpinnerFrames) != 10 {
		t.Fatalf("frames = %d, want 10", len(SpinnerFrames))
	}
}
