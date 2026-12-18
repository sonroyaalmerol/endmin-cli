package anthropic

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// ClaudeCodeVersionEnv names the environment variable that overrides the
// Claude Code version unconditionally, escaping the learned minimum.
const ClaudeCodeVersionEnv = "ENDMIN_ANTHROPIC_CLAUDE_CODE_VERSION"

var (
	versionFloorMu    sync.Mutex
	versionFloor      string
	requiredVersionRe = regexp.MustCompile(`version (\d+\.\d+\.\d+) or newer is required`)
)

// LearnVersionFloor raises the process-wide minimum Claude Code version the
// billing header reports. Lower, equal and malformed versions are ignored.
func LearnVersionFloor(floor string) {
	floor = strings.TrimSpace(floor)
	if !claudeCodeVersionRe.MatchString(floor) {
		return
	}
	versionFloorMu.Lock()
	defer versionFloorMu.Unlock()
	if versionFloor == "" || compareVersions(floor, versionFloor) > 0 {
		versionFloor = floor
	}
}

// resetVersionFloor forgets the learned floor so package tests stay isolated,
// since the floor is process-wide.
func resetVersionFloor() {
	versionFloorMu.Lock()
	defer versionFloorMu.Unlock()
	versionFloor = ""
}

func learnedVersionFloor() string {
	versionFloorMu.Lock()
	defer versionFloorMu.Unlock()
	return versionFloor
}

// compareVersions orders two X.Y.Z versions numerically.
func compareVersions(a, b string) int {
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

// VersionRejection reports whether an Anthropic error body says the Claude
// Code version is too old and, if so, the version it requires. A body that is
// not valid JSON is scanned raw for the same code and message.
func VersionRejection(body []byte) (string, bool) {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
			Details struct {
				ErrorCode string `json:"error_code"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil {
		if parsed.Error.Details.ErrorCode != "claude_code_version_too_old" {
			return "", false
		}
		return requiredVersion(parsed.Error.Message)
	}
	if !strings.Contains(string(body), "claude_code_version_too_old") {
		return "", false
	}
	return requiredVersion(string(body))
}

func requiredVersion(text string) (string, bool) {
	match := requiredVersionRe.FindStringSubmatch(text)
	if len(match) != 2 {
		return "", false
	}
	return match[1], true
}
