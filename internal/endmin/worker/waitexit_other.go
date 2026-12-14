//go:build !linux && !windows

package worker

func waitExited(int) {}
