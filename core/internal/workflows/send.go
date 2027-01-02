package workflows

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/automations"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// Mail sends messages with everything that has to happen along with them.
type Mail struct {
	DB       *store.DB
	Log      *events.Log
	Accounts *accounts.Service
	Team     *team.Service
	Loop     *loop.Service
	Messages *messages.Service
	// Automations of an archived member rest.
	Automations *automations.Service
}

// OwnerMessage is what the owner sends to a member. The key makes a retry safe.
type OwnerMessage struct {
	Project     id.Project
	To          id.Member
	Key         string
	Content     string
	Attachments []id.Attachment
	Change      *Change
}

// Change is another choice for a member. Before is what the person saw.
type Change struct{ Before, Next accounts.Choice }

// SendOwner stores a message of the owner, after it has changed the choice of the
// member and reopened it. All of that happens, or nothing. It returns
// team.ErrChanged if the choice is not Change.Before any more, and problem.Busy if it
// has to stay for now, see move.
//
// A retry returns the first message, whatever has happened to the member, the
// choice or the uploads since.
func (m Mail) SendOwner(ctx context.Context, msg OwnerMessage) (sent messages.Message, err error) {
	if len(msg.Key) > 256 || strings.TrimSpace(msg.Key) == "" {
		return sent, problem.Invalid.Errorf("invalid message key")
	}
	d := messages.Draft{To: string(msg.To), Content: msg.Content, Key: "owner:" + msg.Key}
	for _, a := range msg.Attachments {
		d.Attachments = append(d.Attachments, string(a))
	}
	if msg.Change != nil {
		also, err := json.Marshal(msg.Change)
		if err != nil {
			return sent, err
		}
		d.Also = string(also)
	}
	replay := false
	if err := m.DB.Read(ctx, func(tx *store.Tx) (err error) {
		if d.From, err = team.Resolve(tx, team.Owner(msg.Project)); err != nil {
			return err
		}
		sent, replay, err = messages.Replay(tx, d)
		return err
	}); err != nil || replay {
		return sent, err
	}
	d.Files = m.Messages.Uploads(ctx, msg.Project, msg.Attachments)
	// The choice is checked outside the transaction, and again if it changed since.
	for range 3 {
		var plan move
		if msg.Change != nil {
			if plan, err = m.plan(ctx, msg, d.Key); err != nil {
				return sent, err
			}
		}
		stale := false
		err = m.DB.Write(ctx, func(tx *store.Tx) error {
			if d.From, err = team.Resolve(tx, team.Owner(msg.Project)); err != nil {
				return err
			}
			if err := d.Validate(); err != nil {
				return err
			}
			var replay bool
			if sent, replay, err = messages.Replay(tx, d); err != nil || replay {
				return err
			}
			if plan.next != nil {
				if err := m.move(tx, msg.To, plan); err != nil {
					stale = errors.Is(err, team.ErrChanged)
					return err
				}
			}
			sent, err = m.deliver(tx, d, nil, true)
			return err
		})
		if !stale {
			return sent, err
		}
	}
	return sent, err
}

func (m Mail) plan(ctx context.Context, msg OwnerMessage, key string) (p move, err error) {
	var grants accounts.Grants
	replay := false
	err = m.DB.Read(ctx, func(tx *store.Tx) error {
		from, err := team.Resolve(tx, team.Owner(msg.Project))
		if err != nil {
			return err
		}
		if _, replay, err = messages.Sent(tx, from, key); err != nil || replay {
			return err
		}
		if _, err = team.Route(tx, from, string(msg.To)); err != nil {
			return err
		}
		p.before, grants, err = team.Selections(tx, msg.To)
		return err
	})
	if err != nil || replay {
		return move{}, err
	}
	if p.before[0].Choice != msg.Change.Before {
		return move{}, team.ErrChanged
	}
	p.next, err = Choose(ctx, m.Accounts, p.before, grants, msg.Change.Next)
	return p, err
}

// move is a checked change of choices, for team.SetSelections. Without next there
// is nothing to change.
type move struct{ before, next []team.Selection }

// move saves a checked change. What stopped an agent because of its old choice does
// not stop it any more. It refuses while an agent has a turn that is not settled: only
// the old account can tell how that ended.
func (m Mail) move(tx *store.Tx, member id.Member, p move) error {
	if open, err := loop.Unsettled(tx, p.changed()); err != nil {
		return err
	} else if open {
		return problem.Busy.Errorf("it is not known yet how the last turn ended, try again when that is settled")
	}
	if err := m.Team.SetSelections(tx, member, p.before, p.next); err != nil {
		return err
	}
	return m.Loop.ChoiceChanged(tx, p.changed())
}

// changed returns the agents that get another choice.
func (p move) changed() (out []id.Agent) {
	for i, x := range p.next {
		if x.Choice != p.before[i].Choice {
			out = append(out, x.Agent)
		}
	}
	return out
}

// Choose returns the selections of a member and its subagents after the member
// got another choice, see team.Selections. A subagent keeps its own choice if it is
// possible with the account, and otherwise gets the one of the member.
func Choose(ctx context.Context, ac *accounts.Service, before []team.Selection, g accounts.Grants, next accounts.Choice) ([]team.Selection, error) {
	next, err := ac.ValidateChoice(ctx, next, g)
	if err != nil {
		return nil, unchecked(ctx, err)
	}
	after := append([]team.Selection(nil), before...)
	after[0].Choice = next
	if next.Account == before[0].Choice.Account {
		return after, nil
	}
	for i := range after[1:] {
		sub := &after[i+1]
		sub.Choice.Account = next.Account
		kept, err := ac.ValidateChoice(ctx, sub.Choice, g)
		if accounts.Refused(err) {
			kept, err = next, nil
		}
		if err != nil {
			return nil, unchecked(ctx, err) // Rather change nothing.
		}
		sub.Choice = kept
	}
	return after, nil
}

// unchecked hides the errors of providers, which can contain anything.
func unchecked(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, ok := problem.Of(err); ok {
		return err
	}
	if accounts.Refused(err) {
		return accounts.ErrDenied
	}
	return problem.Unavailable.Errorf("the account cannot be used now, check that it is signed in")
}

// SendAgent sends a message of an agent with files from its Machine. From says who
// that is, and fails if the agent may not send any more. Reading the files can take
// long, so afterwards both sender and recipient must still be the same.
func (m Mail) SendAgent(ctx context.Context, from func(*store.Tx) (team.Subject, error), d messages.Draft) (sent messages.Message, err error) {
	var to team.Recipient
	if len(d.Attachments) > 0 {
		replay := false
		if err := m.DB.Read(ctx, func(tx *store.Tx) (err error) {
			if d.From, err = from(tx); err != nil {
				return err
			}
			if sent, replay, err = messages.Replay(tx, d); err != nil || replay {
				return err
			}
			to, err = team.Route(tx, d.From, d.To)
			return err
		}); err != nil || replay {
			return sent, err
		}
		d.Files = m.Messages.Capture(ctx, d)
		defer m.discard(ctx, d.Files)
	}
	err = m.DB.Write(ctx, func(tx *store.Tx) error {
		who, err := from(tx)
		if err != nil {
			return err
		}
		var routed *team.Recipient
		if len(d.Attachments) > 0 {
			if who.Agent != d.From.Agent || who.Machine != d.From.Machine {
				return problem.Denied.Errorf("the sender has changed")
			}
			// A name can belong to another subagent by now.
			now, err := team.Route(tx, who, d.To)
			if err != nil {
				return err
			}
			if now.Agent != to.Agent || now.Delivery != to.Delivery {
				return problem.Conflict.Errorf("the recipient has changed")
			}
			routed = &now
		}
		d.From = who
		sent, err = m.deliver(tx, d, routed, false)
		return err
	})
	return sent, err
}

// discard removes files that no message has used. An error is no reason to doubt what
// was sent, and they expire anyway.
func (m Mail) discard(ctx context.Context, f messages.Files) {
	if err := m.Messages.Discard(ctx, f); err != nil {
		slog.Warn("unused attachments could not be removed", "error", err)
	}
}

// Deliver appends a message in tx. A direct message to an archived member reopens
// it, but nothing reopens a subagent.
func (m Mail) Deliver(tx *store.Tx, d messages.Draft) (messages.Message, error) {
	return m.deliver(tx, d, nil, false)
}

func (m Mail) deliver(tx *store.Tx, d messages.Draft, routed *team.Recipient, checked bool) (messages.Message, error) {
	if !checked {
		if err := d.Validate(); err != nil {
			return messages.Message{}, err
		}
		if sent, replay, err := messages.Replay(tx, d); err != nil || replay {
			return sent, err
		}
	}
	var to team.Recipient
	if routed != nil {
		to = *routed
	} else {
		var err error
		if to, err = team.Route(tx, d.From, d.To); err != nil {
			return messages.Message{}, err
		}
	}
	if to.Archived && to.Delivery == team.Direct && (to.Role == team.Member || to.Role == team.Manager) {
		if err := m.Reopen(tx, to.Subject); err != nil {
			return messages.Message{}, err
		}
		to.Archived = false
	}
	sent, err := m.Messages.AppendTo(tx, d, to)
	if err != nil {
		return messages.Message{}, err
	}
	// Whoever writes with the owner is one of the owner's topics.
	switch {
	case d.From.Role == team.Human && to.Role == team.Member:
		err = m.Team.AddTopic(tx, to.Subject, sent.At)
	case d.From.Role == team.Member && to.Role == team.Human:
		err = m.Team.AddTopic(tx, d.From, sent.At)
	}
	return sent, err
}

// DecideTopics makes up for what a release without topics has left: before the first
// upgrade, and after a failed one, when the previous release has worked for a while. Call
// it before Core takes requests. Without such a release it changes nothing, because then
// every message since a member was taken off has made it a topic already.
func (m Mail) DecideTopics(ctx context.Context) error {
	return m.DB.Write(ctx, func(tx *store.Tx) error {
		all, err := team.TopicStates(tx)
		if err != nil {
			return err
		}
		for _, st := range all {
			if st.Archived && st.Topic {
				if err := m.Team.DropTopic(tx, st.Subject); err != nil {
					return err
				}
			}
			if st.Archived || st.Topic {
				continue
			}
			since, err := messages.OwnerSince(tx, st.Member, st.Dropped)
			if err == nil && !since.IsZero() {
				err = m.Team.AddTopic(tx, st.Subject, since)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// Reopen continues an archived member, or one subagent. A subagent that was archived
// by itself stays archived when its member is reopened. A direct message
// can reopen the Manager after an interrupted project deletion.
func (m Mail) Reopen(tx *store.Tx, who team.Subject) error {
	if who.Role == team.Subagent {
		return m.Team.SetArchived(tx, who.Agent, false)
	}
	if !who.Archived || who.Role != team.Member && who.Role != team.Manager {
		return nil
	}
	return errors.Join(
		m.Team.SetArchived(tx, who.Agent, false),
		m.Automations.SetArchived(tx, who.Member, false),
		m.Log.Record(tx, events.Event{Project: who.Project, Member: who.Member, Type: events.MemberUnarchived}),
	)
}
