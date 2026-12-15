package settings

import "strings"

// hasScriptTools reports whether the host has everything the official installer
// script needs: a shell plus the download, checksum and archive helpers it calls
// internally. When one is missing the script would fail halfway through, so the
// caller installs from the release manifest instead.
func (m *AgyInstallManager) hasScriptTools() bool {
	switch m.GOOS {
	case goosLinux, goosDarwin:
		return m.hasTool("bash") &&
			(m.hasTool("curl") || m.hasTool("wget")) &&
			(m.hasTool("sha512sum") || m.hasTool("shasum")) &&
			m.hasTool("tar")
	case goosWindows:
		if m.powerShell() != "" {
			// The PowerShell installer downloads with curl and verifies the
			// checksum with certutil, so both are still required.
			return (m.hasTool("curl") || m.hasTool("curl.exe")) && m.hasTool("certutil")
		}
		return m.hasTool("cmd.exe") &&
			(m.hasTool("curl") || m.hasTool("curl.exe")) &&
			m.hasTool("findstr") &&
			m.hasTool("certutil")
	default:
		return false
	}
}

// hasTool reports whether name resolves on PATH.
func (m *AgyInstallManager) hasTool(name string) bool {
	path, err := m.LookPath(name)
	return err == nil && strings.TrimSpace(path) != ""
}
