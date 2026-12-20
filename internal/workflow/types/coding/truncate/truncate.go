package truncate

import "strings"

const (
	defaultMaxLines = 2000
	defaultMaxBytes = 50 * 1024
)

type Truncation struct {
	Content   string
	Truncated bool
}

func TruncateHead(content string, maxBytes int) Truncation {
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}
	lines := splitLinesForCounting(content)
	if len(lines) <= defaultMaxLines && len(content) <= maxBytes {
		return Truncation{Content: content}
	}
	if len(lines) > 0 && len(lines[0]) > maxBytes {
		return Truncation{Truncated: true}
	}
	var kept []string
	count := 0
	for i := 0; i < len(lines) && i < defaultMaxLines; i++ {
		lineBytes := len(lines[i])
		if i > 0 {
			lineBytes++
		}
		if count+lineBytes > maxBytes {
			break
		}
		kept = append(kept, lines[i])
		count += lineBytes
	}
	return Truncation{Content: strings.Join(kept, "\n"), Truncated: true}
}

func splitLinesForCounting(content string) []string {
	if content == "" {
		return nil
	}
	lines := strings.Split(content, "\n")
	if strings.HasSuffix(content, "\n") {
		lines = lines[:len(lines)-1]
	}
	return lines
}
