package rfc_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/rfc"
)

func BenchmarkParse(b *testing.B) {
	raw, err := os.ReadFile(filepath.Join("testdata", "rfc8259.txt"))
	must.OK(b, err)
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		rfc.Parse(8259, raw)
	}
}

func BenchmarkReadSection(b *testing.B) {
	d := parse(b, 8259)
	s, ok := d.Find("8")
	if !ok {
		b.Fatal("no §8")
	}
	b.ReportAllocs()
	for b.Loop() {
		d.Text(s, true)
	}
}

func BenchmarkRequirements(b *testing.B) {
	d := parse(b, 8259)
	b.ReportAllocs()
	for b.Loop() {
		d.Requirements(nil, nil)
	}
}

func BenchmarkSearchText(b *testing.B) {
	d := parse(b, 8259)
	b.ReportAllocs()
	for b.Loop() {
		d.Search("duplicate names", 0)
	}
}

func BenchmarkGrammar(b *testing.B) {
	d := parse(b, 8259)
	d.Grammar("value")
	b.ReportAllocs()
	for b.Loop() {
		d.Grammar("value")
	}
}

func BenchmarkSearchIndex(b *testing.B) {
	x := index(b)
	b.ReportAllocs()
	for b.Loop() {
		x.Search("json data interchange", 10)
	}
}
