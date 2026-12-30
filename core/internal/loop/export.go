package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

// Format is how an export looks.
type Format string

const (
	Markdown Format = "markdown"
	JSONL    Format = "jsonl" // One entry for each line, with the names that the API uses.
)

const exportPage = 32

// Export writes the entries of an agent that are in the window now, or only the
// newest of them if last is not zero. It reads them page by page, so a slow reader
// holds no transaction. An error can come after a part is written.
func (s *Service) Export(ctx context.Context, a id.Agent, w Window, last int, f Format, dst io.Writer) error {
	if f != Markdown && f != JSONL || w.After < 0 || w.Through < 0 || last < 0 {
		return problem.Invalid
	}
	_, done, err := s.exporting(ctx, a, func(tx *store.Tx) error {
		var end int64
		if err := tx.QueryRow(`SELECT coalesce(max(position), 0) FROM transcript WHERE agent=?`, a).Scan(&end); err != nil {
			return err
		}
		if w.Through == 0 || w.Through > end {
			w.Through = end
		}
		if last == 0 {
			return nil
		}
		// Positions have gaps, because all agents share them.
		return tx.QueryRow(`SELECT coalesce((SELECT position FROM transcript WHERE agent=?1 AND position>?2 AND position<=?3 ORDER BY position DESC LIMIT 1 OFFSET ?4), ?2)`,
			a, w.After, w.Through, last).Scan(&w.After)
	})
	if err != nil {
		return err
	}
	defer done()
	return s.export(ctx, a, w, false, f, dst)
}

func (s *Service) export(ctx context.Context, a id.Agent, w Window, settled bool, f Format, dst io.Writer) error {
	lines := json.NewEncoder(dst)
	lines.SetEscapeHTML(false)
	for w.After < w.Through {
		var page []Entry
		err := s.db.Read(ctx, func(tx *store.Tx) (err error) { page, err = entries(tx, a, w, settled, exportPage); return err })
		if err != nil || len(page) == 0 {
			return err
		}
		for _, e := range page {
			if f == JSONL {
				err = lines.Encode(e.line())
			} else {
				_, err = io.WriteString(dst, e.markdown())
			}
			if err != nil {
				return err
			}
			w.After = e.Position
		}
	}
	return nil
}

// line has the names and the order of api.Entry. A test in core/internal/api
// compares the two.
func (e Entry) line() any {
	return struct {
		Position   int64           `json:"position"`
		At         time.Time       `json:"at"`
		Run        string          `json:"run"`
		Provider   string          `json:"provider"`
		Session    string          `json:"session"`
		Choice     accounts.Choice `json:"choice"`
		Outcome    string          `json:"outcome"`
		Final      uint64          `json:"final,omitzero"`
		Event      provider.Event  `json:"event"`
		Origins    []Origin        `json:"origins,omitempty"`
		Compaction bool            `json:"compaction,omitzero"`
	}{e.Position, e.At, e.Event.RunID, e.Provider, e.Session, e.Choice, e.Outcome, e.Final, e.Event, e.Origins, e.Compaction}
}

func (e Entry) markdown() string {
	var title, body string
	var digest provider.ImageDigest
	switch v := e.Event.Item.(type) {
	case provider.UserMessage:
		title, body, digest = "Input", v.Text, v.ImageDigest
	case provider.SteerMessage:
		title, body, digest = "Steer", v.Text, v.ImageDigest
	case provider.AssistantMessage:
		title, body = "Assistant", v.Text
	case provider.ToolCall:
		title, body = "Tool call · "+v.Name+" · "+v.ID, codeBlock(string(v.Arguments))
	case provider.ToolFinished:
		title, body, digest = "Tool result · "+v.CallID, codeBlock(v.Result.Text), v.ImageDigest
		if v.Result.IsError {
			title += " · error"
		}
	}
	if n := len(e.Origins); n > 1 {
		title += fmt.Sprintf(" · %d inputs", n)
	} else if n == 1 {
		title += " · " + string(e.Origins[0].Kind)
		if from := e.Origins[0].From; from != "" {
			title += " · " + from
		}
	}
	if e.Outcome != "committed" && e.Outcome != "adopted" {
		title += " · " + e.Outcome
	}
	if digest != "" {
		body += "\n\nImage digest · " + string(digest)
	}
	out := fmt.Sprintf("## %s · %s · %s/%s · #%d\n\n%s\n\n", title, e.At.Format(time.RFC3339Nano), e.Provider, e.Choice.Model, e.Position, body)
	if e.Compaction {
		out += "---\n\n**Compaction**\n\n"
	}
	return out
}

// codeBlock fences a text so that no backticks in it can end the block.
func codeBlock(text string) string {
	width, n := 3, 0
	for _, c := range text {
		if c == '`' {
			n++
			width = max(width, n+1)
		} else {
			n = 0
		}
	}
	fence := strings.Repeat("`", width)
	return fence + "\n" + text + "\n" + fence
}
