package a

import "testing"

func TestRun(t *testing.T) {
	if Run(1) != 3 {
		t.Fatalf("unexpected result")
	}
}
