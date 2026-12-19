//go:build unix

package filesystem

import (
	"io/fs"
	"syscall"
)

func ownerOf(info fs.FileInfo) Owner {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return Owner{}
	}
	return Owner{
		UID: stat.Uid, GID: stat.Gid, Inode: uint64(stat.Ino), Device: uint64(stat.Dev), Links: uint64(stat.Nlink),
		ChangeTime: changeTime(stat),
	}
}
