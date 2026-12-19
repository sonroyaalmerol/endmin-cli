// Package argv splits configured program names and flags without running a shell.
package argv

// Split splits a command line into argv. It is
// quote-aware, so editor paths that contain spaces — the normal case on Windows,
// where editors live under `C:\Program Files` — stay a single argument.
// Both single and double quotes group a token, and a backslash escapes the next
// character only when it precedes a quote or another backslash; that keeps
// Windows paths such as `C:\Tools\ed.exe` intact.
func Split(command string) []string {
	argv := make([]string, 0, 4)
	token := make([]byte, 0, 32)
	var quote byte
	started := false
	flush := func() {
		if started {
			argv = append(argv, string(token))
			token = token[:0]
			started = false
		}
	}
	for index := 0; index < len(command); index++ {
		ch := command[index]
		if quote != 0 {
			if ch == quote {
				quote = 0
				continue
			}
			if ch == '\\' && quote == '"' && index+1 < len(command) {
				next := command[index+1]
				if next == '"' || next == '\\' {
					index++
					token = append(token, next)
					continue
				}
			}
			token = append(token, ch)
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
			started = true
		case '\\':
			if index+1 < len(command) {
				next := command[index+1]
				if next == '\'' || next == '"' || next == '\\' || next == ' ' {
					index++
					token = append(token, next)
					started = true
					continue
				}
			}
			token = append(token, ch)
			started = true
		case ' ', '\t', '\n', '\r':
			flush()
		default:
			token = append(token, ch)
			started = true
		}
	}
	flush()
	return argv
}
