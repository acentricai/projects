package team

import (
	"encoding/json"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// Instructions returns the system prompt of an agent's next turn. Everything that
// changes from turn to turn is at the end, as data. The people piece brings the
// full prompt of each role.
func Instructions(tx *store.Tx, a id.Agent, now time.Time) (string, error) {
	who, err := Find(tx, a)
	if err != nil {
		return "", err
	}
	var own, project, zone string
	err = tx.QueryRow(`SELECT a.instructions, p.name, p.timezone FROM agents a JOIN members m ON m.id = a.member
 JOIN projects p ON p.id = m.project WHERE a.id=?`, a).Scan(&own, &project, &zone)
	if err != nil {
		return "", err
	}
	place, err := time.LoadLocation(zone)
	if err != nil {
		return "", err
	}
	if who.Cwd == "" {
		who.Cwd = "~"
	}
	data, err := json.MarshalIndent(map[string]string{
		"role": string(who.Role), "name": who.Name, "id": who.Address(), "project": project,
		"working_directory": who.Cwd, "current_date": now.In(place).Format(time.DateOnly), "timezone": zone,
	}, "", "  ")
	if err != nil {
		return "", err
	}
	if own != "" {
		own += "\n\n"
	}
	return own + turns + string(data), nil
}

const turns = `Other people and agents see only what you send with send_message. Your last message in a turn stays private. End your turn when you wait for something. New input wakes you.

# Environment

The following values are metadata for this turn.

`
