//go:build !unix && !windows

package base

func processAlive(int) bool {
	return true
}
