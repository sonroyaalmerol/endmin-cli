package base

import (
	"strconv"
	"strings"
)

// CompareVersions orders two X.Y.Z versions numerically.
func CompareVersions(a, b string) int {
	aparts, bparts := strings.Split(a, "."), strings.Split(b, ".")
	for index := range min(len(aparts), len(bparts)) {
		aPart, aErr := strconv.Atoi(aparts[index])
		bPart, bErr := strconv.Atoi(bparts[index])
		if aErr != nil || bErr != nil {
			return 0
		}
		if aPart != bPart {
			if aPart > bPart {
				return 1
			}
			return -1
		}
	}
	return 0
}
