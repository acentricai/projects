package team

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

//go:embed prompts/subagent.md
var subagentPrompt string

//go:embed prompts/member.md
var memberPrompt string

//go:embed prompts/manager.md
var managerPrompt string

//go:embed prompts/capabilities.md
var capabilitiesPrompt string

//go:embed prompts/turns.md
var turnsPrompt string

// PlaceSummary is deliberately stable. Load, available resources and
// other members belong in tools outputs, not the prompt prefix.
type PlaceSummary struct {
	ID           id.Place `json:"id"`
	Name         string   `json:"name"`
	Kind         string   `json:"kind"`
	System       string   `json:"system,omitempty"`
	Cores        int      `json:"cores,omitempty"`
	Memory       int64    `json:"memory,omitempty"`
	ForMembers   bool     `json:"for_members"`
	YouWorkHere  bool     `json:"you_work_here"`
	CoreRunsHere bool     `json:"core_runs_here"`
}

// Instructions leaves the saved instructions intact and refreshes the trailing
// metadata in the same snapshot used to admit this turn, even on session reuse.
func Instructions(tx *store.Tx, who Subject, now time.Time, sandbox bool, places ...PlaceSummary) (string, error) {
	var own, member, creator, project, zone string
	err := tx.QueryRow(`SELECT a.instructions, m.name, m.creator, p.name, p.timezone
 FROM agents a JOIN members m ON m.id=a.member JOIN projects p ON p.id=m.project WHERE a.id=?`, who.Agent).Scan(&own, &member, &creator, &project, &zone)
	if err != nil {
		return "", err
	}
	zone = cmp.Or(zone, "UTC")
	env := map[string]any{"project": project, "working_directory": cmp.Or(who.Cwd, "~"), "timezone": zone}
	place, err := time.LoadLocation(zone)
	if err != nil {
		return "", err
	}
	env["current_date"] = now.In(place).Format(time.DateOnly)
	if sandbox {
		env["machine"] = "Linux sandbox with root privileges and internet access"
	}
	var role string
	switch who.Role {
	case Manager:
		role = managerPrompt
		if len(places) > 0 {
			env["places"] = places
		}
		env["project_id"] = string(who.Project)
		topics, more, err := newestTopics(tx, who.Project)
		if err != nil {
			return "", err
		}
		env["topics"] = topics
		if more > 0 {
			env["topics_not_shown"] = more
		}
	case Member:
		role = memberPrompt
		env["member_name"], env["member_id"], env["created_by"] = member, string(who.Member), creator
	case Subagent:
		role = subagentPrompt
		env["agent_id"], env["parent_member"] = string(who.Agent), member
		if who.Name != "" {
			env["name"] = who.Name
		}
	}
	data, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return "", err
	}
	role = strings.Replace(role, "{{capabilities}}", strings.TrimSpace(capabilitiesPrompt), 1)
	archive := "~/.agent/transcripts/" + string(who.Agent) + ".md"
	prompt := strings.TrimSpace(role) + "\n\n" + strings.Replace(turnsPrompt, "{{archive_path}}", archive, 1)
	if own != "" {
		prompt = own + "\n\n" + prompt
	}
	return prompt + "\n# Environment\n\nThe following values are metadata for this turn.\n\n" + string(data), nil
}
