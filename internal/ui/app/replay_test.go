package app

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func BenchmarkFullReplay(b *testing.B) {
	now := time.Now()
	a, _ := newSkillsApp(b, &now)
	s := Session{app: a, whole: view.NewScreen(), wake: make(chan struct{})}
	for range maxKept {
		a.effect(view.Notify, "", "done")
	}
	s.show()
	b.ReportAllocs()
	for b.Loop() {
		a.effect(view.Notify, "", "done")
		s.show()
	}
}

func TestReplayWrapsInSequence(t *testing.T) {
	now := time.Now()
	a, _ := newSkillsApp(t, &now)
	s := Session{app: a, whole: view.NewScreen(), wake: make(chan struct{})}
	s.show()
	for i := range maxKept + 10 {
		a.effect(view.Notify, "", itoa(i))
	}
	s.show()
	for _, count := range []int{1, 20, maxKept} {
		got, _, _ := s.Since(s.seq - uint64(count))
		if len(got) != count {
			t.Fatalf("got %d patches, want %d", len(got), count)
		}
		for i, p := range got {
			if p.Text != itoa(maxKept+10-count+i) {
				t.Fatalf("patch %d out of order: %q", i, p.Text)
			}
		}
	}
}
