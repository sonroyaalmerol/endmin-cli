package modelrow

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

var (
	fullRow = Row{ID: spec.DriverProvider + "/model", Name: "Model", Description: "Does things", Unavailable: true}
	docSink string
)

func TestDocOfAFullRowAllocatesOnlyItsStrings(t *testing.T) {
	const nameSentence, descriptionSentence, joined = 1, 1, 1
	want := float64(nameSentence + descriptionSentence + joined)
	if kind := Kind(fullRow.ID); kind != kindAgent {
		t.Fatalf("Kind(%q) = %q, want %q so that Doc builds every part", fullRow.ID, kind, kindAgent)
	}
	if got := testing.AllocsPerRun(100, func() { docSink = Doc(fullRow) }); got > want {
		t.Errorf("Doc allocated %v times, want at most %v because its parts are preallocated", got, want)
	}
}

func BenchmarkDoc(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		docSink = Doc(fullRow)
	}
}
