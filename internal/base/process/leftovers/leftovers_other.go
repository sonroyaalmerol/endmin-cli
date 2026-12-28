//go:build !linux

package leftovers

func KillLeftovers(int, string, func(int)) error { return nil }

func KillMarked(string) error { return nil }
