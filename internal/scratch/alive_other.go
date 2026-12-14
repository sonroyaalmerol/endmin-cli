//go:build !unix && !windows

package scratch

func processAlive(int) bool {
	return true
}
