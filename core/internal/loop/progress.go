package loop

import (
	"database/sql"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

// The whole transcript stays in Core. This is only what goes into the next prompt.
const maxProgress = 32 << 10

func readProgress(tx *store.Tx, a id.Agent) (progress string, err error) {
	err = tx.QueryRow(`SELECT progress FROM loops WHERE agent=?`, a).Scan(&progress)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return progress, err
}

// rememberProgress writes down what a turn did before it was interrupted. It also
// closes each tool call without a result in the transcript. The provider never
// sees these entries, only the text in the next prompt.
func rememberProgress(tx *store.Tx, a id.Agent, run id.Run, found map[string]Evidence) error {
	progress, err := readProgress(tx, a)
	if err != nil {
		return err
	}
	events, err := readEvents(tx, run)
	if err != nil {
		return err
	}
	for _, c := range openCalls(events) {
		text := "Turn interrupted. The action may already have run. Inspect the environment before deciding whether to repeat it."
		if e := found[c.ID]; e != "" {
			text = "Turn interrupted. Check existing effects before repeating this action.\n" + string(e)
		}
		closed := provider.Event{RunID: string(run), Sequence: uint64(len(events)), Item: provider.ToolFinished{CallID: c.ID, Result: provider.ToolResult{IsError: true, Text: text}}}
		if err := insertEvent(tx, a, closed, batch{}); err != nil {
			return err
		}
		events = append(events, closed)
	}
	for _, e := range events {
		switch e.Item.(type) {
		case provider.UserMessage, provider.SteerMessage:
			continue // Those inputs are delivered again.
		}
		line, err := json.Marshal(e.Item)
		if err != nil {
			return err
		}
		progress = tail(progress+"\n"+string(line), maxProgress, "[older progress omitted]\n")
	}
	if progress == "" {
		progress = "The previous attempt ended before any tool activity was recorded."
	}
	_, err = tx.Exec(`INSERT INTO loops(agent, progress) VALUES(?, ?) ON CONFLICT(agent) DO UPDATE SET progress=excluded.progress`, a, progress)
	return err
}

// openCalls returns the tool calls that have no result, in order.
func openCalls(events []provider.Event) (open []provider.ToolCall) {
	done := map[string]bool{}
	for _, e := range events {
		if v, ok := e.Item.(provider.ToolFinished); ok {
			done[v.CallID] = true
		}
	}
	for _, e := range events {
		if v, ok := e.Item.(provider.ToolCall); ok && !done[v.ID] {
			open = append(open, v)
		}
	}
	return open
}

// tail keeps the end of a long text, without cutting a character.
func tail(s string, limit int, mark string) string {
	if len(s) <= limit {
		return s
	}
	s = s[len(s)-limit:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return mark + s
}
