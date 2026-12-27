package segment

import (
	"errors"
	"io/fs"
	"testing"
)

func currentAt(numbers ...uint64) func() (uint64, error) {
	return func() (uint64, error) {
		number := numbers[0]
		if len(numbers) > 1 {
			numbers = numbers[1:]
		}
		return number, nil
	}
}

func prunedBelow(oldest uint64) func(uint64) (Manifest, error) {
	return func(number uint64) (Manifest, error) {
		if number < oldest {
			return Manifest{}, fs.ErrNotExist
		}
		return Manifest{Number: number}, nil
	}
}

func TestReaderFollowsCurrentPastAManifestPrunedUnderIt(t *testing.T) {
	manifest, err := followCurrent(currentAt(1, 9, 17), prunedBelow(10))
	if err != nil || manifest.Number != 17 {
		t.Errorf("manifest = %d, %v, want 17, because CURRENT moved past each pruned manifest", manifest.Number, err)
	}
}

func TestReaderReportsAMissingManifestThatCurrentStillNames(t *testing.T) {
	_, err := followCurrent(currentAt(1), prunedBelow(2))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error = %v, want fs.ErrNotExist, because no newer manifest is there to read", err)
	}
}
