//go:build !unix

package filesystem

import "io/fs"

func ownerOf(fs.FileInfo) Owner { return Owner{} }
