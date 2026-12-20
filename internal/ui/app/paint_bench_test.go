package app

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/chatlog"
)

func BenchmarkUnchangedPaint(b *testing.B) {
	now := time.Now()
	a, _ := newSkillsApp(b, &now)
	a.paint()
	a.take()
	b.ReportAllocs()
	for b.Loop() {
		a.paint()
		a.take()
	}
}

func BenchmarkStreamAnswer(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		var s screen
		s.init()
		log := NewLog(s.patch)
		for range 1024 {
			log.AppendAssistant("fragment")
		}
		s.take()
	}
}

func BenchmarkFullLog(b *testing.B) {
	var s screen
	s.init()
	log := NewLog(s.patch)
	for range chatlog.MaxLog {
		log.PushUser("hi")
	}
	s.take()
	b.ReportAllocs()
	for b.Loop() {
		log.PushUser("hi")
		s.take()
	}
}

func TestMergedTextAcrossFrames(t *testing.T) {
	var s screen
	s.init()
	log := NewLog(s.patch)
	log.AppendAssistant("first")
	s.take()
	for _, chunk := range []string{"a", "b", "c"} {
		log.AppendAssistant(chunk)
	}
	first := s.take()
	for _, chunk := range []string{"d", "e"} {
		log.AppendAssistant(chunk)
	}
	second := s.take()
	if len(first) != 1 || len(second) != 1 || first[0].Text != "abc" || second[0].Text != "de" {
		t.Fatalf("incorrect frames %v %v", first, second)
	}
}
