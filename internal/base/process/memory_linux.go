package process

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const cgroupRoot = "/sys/fs/cgroup"

// memoryRoom is the memory left to this process: the machine's, or that of
// the tightest control group around it.
func memoryRoom() (free, total uint64, ok bool) {
	info, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, false
	}
	free, freeOK := field(info, "MemAvailable:")
	total, totalOK := field(info, "MemTotal:")
	if !freeOK || !totalOK {
		return 0, 0, false
	}
	free, total = free<<10, total<<10
	for dir := cgroupDir(); ; dir = filepath.Dir(dir) {
		if left, limit, limited := groupRoom(dir); limited {
			free, total = min(free, left), min(total, limit)
		}
		if len(dir) <= len(cgroupRoot) {
			return free, total, true
		}
	}
}

func cgroupDir() string {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return cgroupRoot
	}
	for line := range strings.Lines(string(data)) {
		if path, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok {
			return filepath.Join(cgroupRoot, filepath.Clean("/"+path))
		}
	}
	return cgroupRoot
}

func groupRoom(dir string) (left, limit uint64, ok bool) {
	limit, ok = number(filepath.Join(dir, "memory.max"))
	if !ok {
		return 0, 0, false
	}
	used, ok := number(filepath.Join(dir, "memory.current"))
	if !ok {
		return 0, 0, false
	}
	// File pages are given back before anything is ended.
	if stat, err := os.ReadFile(filepath.Join(dir, "memory.stat")); err == nil {
		active, _ := field(stat, "active_file")
		inactive, _ := field(stat, "inactive_file")
		used -= min(used, active+inactive)
	}
	return limit - min(limit, used), limit, true
}

func number(path string) (uint64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	value, err := strconv.ParseUint(string(bytes.TrimSpace(data)), 10, 64)
	return value, err == nil && value < math.MaxInt64
}

// field is the number after name at the start of a line.
func field(data []byte, name string) (uint64, bool) {
	for line := range bytes.Lines(data) {
		rest, ok := bytes.CutPrefix(line, []byte(name))
		if !ok || len(rest) == 0 || rest[0] != ' ' {
			continue
		}
		words := bytes.Fields(rest)
		if len(words) == 0 {
			return 0, false
		}
		value, err := strconv.ParseUint(string(words[0]), 10, 64)
		return value, err == nil
	}
	return 0, false
}

// treeMemory is what pid and everything it started hold.
func treeMemory(pid int) uint64 {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	children := map[int][]int{}
	pages := map[int]uint64{}
	for _, entry := range entries {
		id, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		// The name, in parentheses, may have spaces; the parent is the second
		// field after it and the resident pages the twenty-second.
		fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
		if len(fields) < 22 {
			continue
		}
		parent, parentErr := strconv.Atoi(fields[1])
		resident, residentErr := strconv.ParseUint(fields[21], 10, 64)
		if parentErr != nil || residentErr != nil {
			continue
		}
		children[parent] = append(children[parent], id)
		pages[id] = resident
	}
	total := uint64(0)
	for tree := []int{pid}; len(tree) > 0; {
		id := tree[len(tree)-1]
		tree = append(tree[:len(tree)-1], children[id]...)
		total += pages[id]
	}
	return total * uint64(os.Getpagesize())
}
