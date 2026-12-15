//go:build !unix && !windows

package llm

// shellCommand returns the argv prefix that runs command. Platforms that are
// neither Unix nor Windows only provide bash in practice, so the POSIX form is
// used there too.
func shellCommand(command string) []string {
	return []string{"bash", "-c", command}
}
