package events

import (
	"errors"
	"strings"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// SetWork says whether a source keeps a member working, in the transaction that
// starts or ends that work. Sources are "loop:" with the ID of an agent,
// "command:" or "automation:" with the command ID, also for subagents. The first source of a
// member records MemberWorking, the end of the last one MemberIdle. Repeating a
// call changes nothing.
func (l *Log) SetWork(tx *store.Tx, project id.Project, member id.Member, source string, working bool) error {
	if project == "" || member == "" || source == "" {
		return errors.New("work needs a project, a member and a source")
	}
	query, remaining, event := `DELETE FROM work WHERE project=? AND member=? AND source=?`, 0, MemberIdle
	if working {
		query, remaining, event = `INSERT INTO work(project, member, source) VALUES(?, ?, ?) ON CONFLICT DO NOTHING`, 1, MemberWorking
	}
	result, err := tx.Exec(query, project, member, source)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return err
	}
	var now int
	if err := tx.QueryRow(`SELECT count(*) FROM work WHERE project=? AND member=?`, project, member).Scan(&now); err != nil || now != remaining {
		return err
	}
	return l.Record(tx, Event{Project: project, Member: member, Type: event, Automation: strings.HasPrefix(source, "automation:")})
}
