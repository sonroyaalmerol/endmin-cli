//go:build !linux

package process

func KillLeftovers(int, string) {}

func KillMarked(string) {}
