package places

import "strings"

// Excerpt returns only a fixed phrase, never provider or command text.
func Excerpt(output string) string {
	for _, phrase := range []string{
		"stdin_too_large", "invalid_stdin", "payload_too_large", "request_too_large", "body_too_large", "stdin",
		"Permission denied", "No space left on device", "Read-only file system", "No such file or directory",
		"command not found", "not been booted with systemd", "Failed to connect to bus", "not in gzip format",
		"installation in progress", "already connected to another Core", "install root must belong to the service user",
	} {
		if strings.Contains(output, phrase) {
			return phrase
		}
	}
	return ""
}
