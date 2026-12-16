// Package backup keeps backups in repositories that restic reads and writes
// as well: format version 2, with keys derived by scrypt, every file and blob
// encrypted with AES-256 in counter mode and authenticated with Poly1305-AES,
// files cut into chunks by content with restic's chunker, and blobs and
// metadata compressed with zstd.
//
// A repository and the files that are backed up or restored live on an FS,
// which is this machine or another one reached over SFTP, so that any of the
// three can be anywhere.
package backup
