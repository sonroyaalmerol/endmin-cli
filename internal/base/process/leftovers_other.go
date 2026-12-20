//go:build !linux

package process

func KillLeftovers(int, string) error { return nil }

func KillMarked(string) error { return nil }
