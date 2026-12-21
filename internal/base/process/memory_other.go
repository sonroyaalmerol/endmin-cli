//go:build !linux

package process

func memoryRoom() (free, total uint64, ok bool) { return 0, 0, false }

func treeMemory(int) uint64 { return 0 }
