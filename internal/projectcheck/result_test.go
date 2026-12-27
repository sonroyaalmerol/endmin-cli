package projectcheck

import (
	"slices"
	"testing"
)

func readStream(stream string) (Result, string) {
	result := Result{Complete: true}
	text := result.ReadGoTests(stream)
	return result, text
}

func TestAPassOfAnEarlierEditGenerationDoesNotVerify(t *testing.T) {
	result := Result{Status: StatusPassed, Complete: true, Root: "/work", Generation: 1}
	if result.Verifies("/work", 2) {
		t.Error("a pass from before an edit verifies the edited files, want a new check")
	}
	if !result.Verifies("/work", 1) {
		t.Error("a complete pass of the current files does not verify, want it to")
	}
}

func TestGoTestStreamIsCountedAndKeepsOnlyUnpassedOutput(t *testing.T) {
	result, text := readStream(`{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestOK"}
{"Action":"output","Package":"p","Test":"TestOK","Output":"quiet log\n"}
{"Action":"pass","Package":"p","Test":"TestOK"}
{"Action":"run","Package":"p","Test":"TestSkip"}
{"Action":"skip","Package":"p","Test":"TestSkip"}
{"Action":"run","Package":"p","Test":"TestBad"}
{"Action":"output","Package":"p","Test":"TestBad","Output":"boom\n"}
{"Action":"fail","Package":"p","Test":"TestBad"}
{"Action":"output","Package":"p","Output":"FAIL p\n"}
{"Action":"fail","Package":"p"}
`)
	if result.Passed != 1 || result.Failed != 1 || result.Skipped != 1 || !slices.Equal(result.FailedTests, []TestID{{Package: "p", Name: "TestBad"}}) {
		t.Errorf("result = %+v, want one passed, one skipped and p.TestBad failed", result)
	}
	if !result.Complete {
		t.Error("a stream that ends every run is incomplete, want complete")
	}
	if text != "boom\nFAIL p\n" {
		t.Errorf("text = %q, want only the failing test and package output", text)
	}
}

func TestGoTestStreamCutBeforeATestEndedIsIncomplete(t *testing.T) {
	result, _ := readStream(`{"Action":"run","Package":"p","Test":"TestOK"}
`)
	if result.Complete {
		t.Error("a stream with an unfinished test is complete, want incomplete")
	}
}

func TestGoTestStreamWithAnUnreadableLineIsIncompleteAndKeepsIt(t *testing.T) {
	result, text := readStream(`{"Action":"pa`)
	if result.Complete || text != `{"Action":"pa` {
		t.Errorf("complete = %v, text = %q, want an incomplete parse that keeps the line", result.Complete, text)
	}
}
