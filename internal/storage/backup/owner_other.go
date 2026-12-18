//go:build !unix

package backup

import "io/fs"

func ownerOf(fs.FileInfo) Owner { return Owner{} }
