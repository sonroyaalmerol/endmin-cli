//go:build !unix

package scratch

func processAlive(int) bool {
	return true
}
