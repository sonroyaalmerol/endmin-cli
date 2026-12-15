//go:build !linux && !windows

package execrun

func waitExited(int) {}
