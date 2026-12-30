package loop

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

// transfer continues a conversation in another session, because the account, the
// model or the tools have changed. If this choice has had the conversation before,
// it gets its old session back with the turns that it missed. Otherwise a new
// session gets as much of the history as fits. The rest is in the archive, so
// nothing is sent before that is written.
func (s *Service) transfer(ctx context.Context, a admission, p accounts.Sessions, want provider.SessionConfig, out *plan) error {
	var session, last string
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		err := tx.QueryRow(`SELECT session, run FROM turns WHERE agent=? AND state IN ('committed', 'adopted') AND account=? AND model=?
 AND session NOT IN (SELECT session FROM turns WHERE abandoned=1) ORDER BY number DESC LIMIT 1`,
			a.Agent, out.turn.choice.Account, out.turn.choice.Model).Scan(&session, &last)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return err
	}
	h, through, err := s.history(ctx, a.Agent, session)
	if err != nil {
		return err
	}
	if err := s.archiveHistory(ctx, a.Agent, through); err != nil {
		return errors.Join(errArchive, err)
	}
	fault.Point("loop/transfer/after-archive")
	req := provider.RunRequest{Input: out.batch.text, Images: out.batch.images, Layout: out.batch.layout}
	opts := provider.HandoffOptions{IncludeTools: true, IncludeInterim: true}

	if session != "" {
		out.turn.session = session
		out.session, err = reopen(ctx, p, session, last, want)
		if err == nil {
			out.handoff, err = out.session.PrepareReturn(ctx, req, h, opts)
		}
		if err == nil || !needsNewSession(err) {
			return err
		}
	}
	want.ID = "session-" + rand.Text()
	out.turn.session = want.ID
	if out.session, err = p.Create(ctx, want); err != nil {
		return err
	}
	fault.Point("loop/transfer/after-create")
	out.handoff, err = freshHandoff(ctx, out.session, req, h, opts, ArchivePath(a.Agent))
	return err
}

// needsNewSession says that an old session cannot be continued, although nothing is
// wrong with it. A session that is lost or not settled is a different matter. This
// is only asked before the provider sees the input.
func needsNewSession(err error) bool {
	for _, target := range []error{
		errTools, provider.ErrReturnUnavailable, provider.ErrHistoryDiverged, provider.ErrHistoryTooLarge,
		provider.ErrUnsupported, provider.ErrConfigChanged, provider.ErrSessionNotFound,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// history returns all turns that the conversation remembers, and the position of
// the last event in them. An ordinary turn never needs it.
func (s *Service) history(ctx context.Context, a id.Agent, returning string) (h provider.History, through int64, err error) {
	err = s.db.Read(ctx, func(tx *store.Tx) error {
		h = provider.History{}
		rows, err := tx.Query(`SELECT e.position, e.event, t.final, t.session FROM transcript e JOIN turns t ON t.run=e.run
 WHERE e.agent=? AND t.state IN ('committed', 'adopted') ORDER BY e.position`, a)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var body, session string
			var final uint64
			var e provider.Event
			if err := rows.Scan(&through, &body, &final, &session); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(body), &e); err != nil {
				return err
			}
			// The return anchor hashes the original image digests on this
			// session's own turns, and omission notices for imported turns.
			// Reconstruct that same prefix and omit images in the new suffix.
			if session != returning {
				e.Item = withoutImages(e.Item)
			}
			if e.Sequence == 0 {
				h.Turns = append(h.Turns, provider.HistoryTurn{FinalSequence: final})
			}
			if len(h.Turns) == 0 {
				return provider.ErrInvalidHistory
			}
			t := &h.Turns[len(h.Turns)-1]
			t.Events = append(t.Events, e)
		}
		return rows.Err()
	})
	return h, through, err
}

// excerptBytes is how much of each side of the last exchange a new session gets if
// not even that exchange fits.
const excerptBytes = 4096

// freshHandoff plans what a new session learns: the newest turns that fit, then
// those without tools and interim messages, then only an excerpt of the last one.
// It changes h.
func freshHandoff(ctx context.Context, s provider.Session, req provider.RunRequest, h provider.History, opts provider.HandoffOptions, archive string) (*provider.Handoff, error) {
	opts.AllowTrim = true
	for _, t := range h.Turns {
		for i, e := range t.Events {
			t.Events[i].Item = withoutImages(e.Item)
		}
	}
	for _, all := range []bool{true, false} {
		opts.IncludeTools, opts.IncludeInterim = all, all
		if plan, err := s.PrepareHandoff(ctx, req, h, opts); !errors.Is(err, provider.ErrHistoryTooLarge) {
			return plan, err
		}
	}
	t := h.Turns[len(h.Turns)-1]
	var asked, answered string
	for _, e := range t.Events {
		switch v := e.Item.(type) {
		case provider.UserMessage:
			asked = v.Text
		case provider.SteerMessage:
			asked = v.Text
		case provider.AssistantMessage:
			if e.Sequence == t.FinalSequence {
				answered = v.Text
			}
		}
	}
	summary := "Earlier history is in " + archive + ". Truncated excerpts from the last turn follow.\nUser\n" +
		tail(asked, excerptBytes, "…") + "\nAssistant\n" + tail(answered, excerptBytes, "…")
	return s.PrepareHandoff(ctx, req, provider.History{Summary: summary}, opts)
}

// withoutImages says that there was an image. Only the session that got it has the
// image itself.
func withoutImages(item provider.Item) provider.Item {
	const omitted = "\n[Historical image omitted during session transfer.]"
	switch v := item.(type) {
	case provider.UserMessage:
		if v.ImageDigest != "" {
			v.Text, v.ImageDigest = v.Text+omitted, ""
		}
		return v
	case provider.SteerMessage:
		if v.ImageDigest != "" {
			v.Text, v.ImageDigest = v.Text+omitted, ""
		}
		return v
	case provider.ToolFinished:
		if v.ImageDigest != "" {
			v.Result.Text, v.ImageDigest = v.Result.Text+omitted, ""
		}
		return v
	}
	return item
}
