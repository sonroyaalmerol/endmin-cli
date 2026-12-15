//go:build !linux && !windows

package endmin

func waitExited(int) {}
