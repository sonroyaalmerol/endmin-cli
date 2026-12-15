//go:build !linux && !windows

package coding

func waitExited(int) {}
