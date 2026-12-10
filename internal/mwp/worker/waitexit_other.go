//go:build !linux

package worker

func waitExited(int) {}
