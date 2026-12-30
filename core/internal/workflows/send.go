package workflows

import (
	"strings"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// Send stores an owner message and delivers its input together. Append
// resolves the recipient in the sender's project, after checking for a replay.
func Send(tx *store.Tx, mail *messages.Service, p id.Project, to id.Member, key, content string) (messages.Message, error) {
	if len(key) > 256 || strings.TrimSpace(key) == "" {
		return messages.Message{}, problem.Invalid.Errorf("invalid message key")
	}
	from, err := team.Resolve(tx, team.Owner(p))
	if err != nil {
		return messages.Message{}, err
	}
	return mail.Append(tx, messages.Draft{From: from, To: string(to), Content: content, Key: "owner:" + key})
}
