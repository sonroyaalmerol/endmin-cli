//go:build windows

package spec

// syncDir is a no-op on Windows: directories cannot be fsynced and NTFS
// metadata updates are journaled by the operating system.
func syncDir(string) error {
	return nil
}
