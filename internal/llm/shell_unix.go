//go:build unix

package llm

// shellCommand returns the argv prefix that runs command through the POSIX
// shell the bash tool is named after.
func shellCommand(command string) []string {
	return []string{"bash", "-c", command}
}
