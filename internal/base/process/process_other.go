//go:build !linux && !windows

package process

func WaitExited(int) {}
