package tools

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/automations"
	"github.com/acentricai/projects/core/internal/id"
)

// Keep definitions, delivery keys and command IDs private. The only operation
// that can return a secret is the one that generated it.
type automationView struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Member      string         `json:"member"`
	When        map[string]any `json:"when"`
	Action      any            `json:"action"`
	Enabled     bool           `json:"enabled"`
	Archived    bool           `json:"archived,omitempty"`
	NextAt      time.Time      `json:"next_at,omitzero"`
	Overlap     string         `json:"overlap,omitempty"`
	WebhookURL  string         `json:"webhook_url,omitempty"`
	WebhookPath string         `json:"webhook_path,omitempty"`
	Secret      string         `json:"webhook_secret,omitempty"`
}

func automationDuration(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	value := d.String()
	if d%time.Minute == 0 {
		value = strings.TrimSuffix(value, "0s")
	}
	if d%time.Hour == 0 {
		value = strings.TrimSuffix(value, "0m")
	}
	return value
}

func automationSummary(d automations.Summary) automationView {
	w := d.When
	when := map[string]any{}
	switch {
	case w.Webhook != "":
		when["webhook"] = w.Webhook
	case w.Cron != "":
		when["cron"], when["timezone"] = w.Cron, w.Timezone
	case w.EveryMS > 0:
		when["every"] = automationDuration(w.EveryMS)
	case !w.At.IsZero():
		when["at"] = w.At
	case len(w.Events) > 0:
		when["events"] = w.Events
		if w.MemberID != "" {
			when["member"] = w.MemberID
		}
	default:
		when["manual"] = true
	}
	kind := d.Kind
	if kind == "path" {
		kind = "bash"
	}
	return automationView{ID: string(d.ID), Name: d.Name, Member: string(d.MemberID), When: when, Action: kind, Enabled: d.Enabled, Archived: d.Archived, NextAt: d.NextAt}
}

func (s automationCLI) automationView(d automations.Definition, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	out := automationSummary(d.Summary)
	out.Overlap = d.Overlap
	if d.WebhookPath != "" {
		if s.origin != "" {
			out.WebhookURL = strings.TrimSuffix(s.origin, "/") + d.WebhookPath
		} else {
			out.WebhookPath = d.WebhookPath
		}
		out.Secret = d.GeneratedSecret
	}
	a := d.Action
	if a.Wake != "" {
		out.Action = map[string]string{"wake": a.Wake}
	} else {
		// A legacy file action must remain safe to copy back to --bash.
		if a.Path != "" {
			file, home := strings.CutPrefix(a.Path, "~/")
			prefix := ""
			if home {
				prefix = `"$HOME"/`
			}
			a.Bash = "bash -- " + prefix + "'" + strings.ReplaceAll(file, "'", `'\''`) + "'"
		}
		out.Action = map[string]string{"bash": a.Bash, "timeout": automationDuration(a.TimeoutMS)}
	}
	return out, nil
}

type automationRun struct {
	Member   string          `json:"member,omitempty"`
	ID       string          `json:"id"`
	Status   string          `json:"status"`
	Trigger  string          `json:"trigger,omitempty"`
	Time     time.Time       `json:"time,omitzero"`
	ExitCode *int            `json:"exit_code,omitempty"`
	Reason   string          `json:"reason,omitempty"`
	Started  time.Time       `json:"started_at,omitzero"`
	Finished time.Time       `json:"finished_at,omitzero"`
	Message  string          `json:"message,omitempty"`
	LogPath  string          `json:"log_path,omitempty"`
	Data     json.RawMessage `json:"data,omitempty"`
}

func runView(f automations.Firing) automationRun {
	status := f.Status
	if status == "dispatching" {
		status = "pending"
	}
	return automationRun{ID: f.RunID(), Status: status, Reason: f.Reason}
}

func historyView(f automations.Firing) automationRun {
	out := runView(f)
	out.Trigger, out.Time, out.ExitCode = f.Trigger, f.CreatedAt.Truncate(time.Second), f.ExitCode
	return out
}

type automationHistory struct {
	Runs   []automationRun `json:"runs"`
	Cursor string          `json:"cursor"`
}

func readAutomationHistory(a automations.Access, key id.Automation, args []string) (any, error) {
	if len(args) == 1 && !strings.HasPrefix(args[0], "-") {
		run, logPath, err := a.Run(key, args[0])
		if err != nil {
			return nil, err
		}
		out := historyView(run)
		out.Member = string(run.MemberID)
		out.Data, out.Message, out.LogPath = run.Data, run.MessageID, logPath
		out.Started, out.Finished = run.StartedAt, run.FinishedAt
		return out, nil
	}
	f := automationFlags()
	cursor := f.String("after", "r0", "")
	limit := f.Int("limit", 20, "")
	if f.Parse(args) != nil || f.NArg() != 0 {
		return nil, automations.ErrInvalid
	}
	after, err := automations.RunPosition(*cursor)
	if err != nil {
		return nil, err
	}
	rows, err := a.Runs(key, after, *limit, !automationOptions(f)["after"])
	if err != nil {
		return nil, err
	}
	h := automationHistory{Runs: make([]automationRun, 0, len(rows)), Cursor: *cursor}
	for _, row := range rows {
		h.Runs = append(h.Runs, historyView(row))
		h.Cursor = row.RunID()
	}
	return h, nil
}
