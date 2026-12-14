package acp

import "testing"

func TestRingBufferContents(t *testing.T) {
	cases := []struct {
		name   string
		max    int
		writes []string
		want   string
	}{
		{name: "empty", max: 8, want: ""},
		{name: "under capacity", max: 8, writes: []string{"ab", "cde"}, want: "abcde"},
		{name: "exact capacity", max: 8, writes: []string{"abcd", "efgh"}, want: "abcdefgh"},
		{name: "exact then overflow", max: 8, writes: []string{"abcdefgh", "ij"}, want: "cdefghij"},
		{name: "wraparound", max: 5, writes: []string{"ab", "cd", "ef"}, want: "bcdef"},
		{name: "many small writes", max: 5, writes: []string{"a", "b", "c", "d", "e", "f", "g"}, want: "cdefg"},
		{name: "single oversized write", max: 4, writes: []string{"abcdefg"}, want: "defg"},
		{name: "multiple oversized writes", max: 4, writes: []string{"abcdefg", "hijkl"}, want: "ijkl"},
		{name: "empty write", max: 4, writes: []string{"abc", "", "de"}, want: "bcde"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			ring := newRingBuffer(testCase.max)
			for _, write := range testCase.writes {
				n, err := ring.Write([]byte(write))
				if err != nil {
					t.Fatalf("write %q error = %v", write, err)
				}
				if n != len(write) {
					t.Fatalf("write %q returned %d, want %d", write, n, len(write))
				}
			}
			if got := ring.String(); got != testCase.want {
				t.Fatalf("string = %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestRingBufferDefaultLimit(t *testing.T) {
	ring := newRingBuffer(0)
	_, _ = ring.Write([]byte("boom"))
	if ring.String() != "boom" {
		t.Fatalf("string = %q", ring.String())
	}
	if len(ring.buf) != stderrLimit {
		t.Fatalf("buffer length = %d, want %d", len(ring.buf), stderrLimit)
	}
}
