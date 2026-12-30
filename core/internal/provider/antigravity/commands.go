package antigravity

import (
	"regexp"
	"strings"

	"github.com/acentricai/projects/core/internal/provider/internal/session"
)

// agy can expand a slash command even in prose. Break the token with an
// invisible WORD JOINER, only on the ACP wire. Add one even if the user
// supplied joiners here so stripping one on replay is unambiguous.
const commandWord = `(plan|learn|usage|compact)\b`
const commandStart = `(^|[\s\v\p{Z}\x85])/`
const joiner = "\u2060"

var (
	commandToken = regexp.MustCompile(commandStart + `(` + joiner + `*)` + commandWord)
	quotedToken  = regexp.MustCompile(commandStart + joiner + `(` + joiner + `*)` + commandWord)
)

func quotePrompt(text string) string {
	if !strings.Contains(text, "/") {
		return text
	}
	return commandToken.ReplaceAllString(text, "${1}/"+joiner+"${2}${3}")
}

func unquotePrompt(text string) string {
	return quotedToken.ReplaceAllString(text, "${1}/${2}${3}")
}

// Pre-escape sessions may contain literal joiners. Never change evidence
// unless the result matches the original prompt/steer digest.
func originalPrompt(text, digest string) (string, bool) {
	if strings.Contains(text, "/"+joiner) {
		if original := unquotePrompt(text); original != text && session.Digest(original) == digest {
			return original, true
		}
	}
	return text, session.Digest(text) == digest
}
