package coding

import "testing"

func TestLargeLentTasksAreFoundForTheCodingWorkflow(t *testing.T) {
	for task, want := range map[string]bool{
		"Fix the typo in the Dockerfile's EXPOSE line and run docker build.":                                       false,
		"Bump the image tag in deploy/api.yaml to 1.4.2.":                                                          false,
		"Turn this library into a service.\n\n1. Library: add DoWithWait.\n2. New CLI in cmd/retryctl.\n3. Tests.": true,
		"Add a new CLI command that prints the config.":                                                            true,
		"Change retry.go, main.go, retry_test.go and README.md to read the wait from a flag.":                      true,
	} {
		if got := wholeCoding(task); got != want {
			t.Errorf("%q: %v, want %v", task, got, want)
		}
	}
}
