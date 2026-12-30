package loop

import (
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// BashPreviews visits only previews of Bash calls, newest first. Stop as
// soon as visit has located every active command. Never return other inputs.
func BashPreviews(tx *store.Tx, a id.Agent, visit func(id.Run, string, string) bool) error {
	rows, err := tx.Query(`SELECT run,json_extract(event,'$.item.id'),substr(json_extract(event,'$.item.arguments.command'),1,240)
 FROM transcript WHERE agent=? AND json_extract(event,'$.kind')='tool_call' AND json_extract(event,'$.item.name')='bash'
 AND json_type(event,'$.item.arguments.command')='text' ORDER BY position DESC`, a)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var run id.Run
		var call, preview string
		if err := rows.Scan(&run, &call, &preview); err != nil {
			return err
		}
		if !visit(run, call, preview) {
			break
		}
	}
	return rows.Err()
}
