package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
)

// sendLimit ends a send whose model check takes too long, before the client gives up.
const sendLimit = 25 * time.Second

const memberPath = "/v1/projects/{project}/members/{member}"

// ownerMember checks the project and member together. A valid member ID of
// another project must not grant access to this conversation or transcript.
func ownerMember(tx *store.Tx, r *http.Request) (team.Subject, error) {
	owner, err := team.Resolve(tx, team.Owner(id.Project(r.PathValue("project"))))
	if err != nil {
		return team.Subject{}, err
	}
	to, err := team.Route(tx, owner, r.PathValue("member"))
	if err != nil {
		return team.Subject{}, err
	}
	if string(to.Member) != r.PathValue("member") {
		return team.Subject{}, problem.NotFound.Errorf("no such member")
	}
	return to.Subject, nil
}

func Messages(db *store.DB, log *events.Log, l *loop.Service, ms *machines.Service, mail workflows.Mail) Handlers {
	v := views{l, ms}
	return Handlers{
		"POST " + memberPath + "/messages": func(w http.ResponseWriter, r *http.Request) {
			var req api.SendMessage
			if err := decodeUpTo(w, r, &req, 4<<20); err != nil {
				fail(w, r, err)
				return
			}
			to, err := id.Parse[id.Member](r.PathValue("member"))
			if err != nil {
				fail(w, r, err)
				return
			}
			msg := workflows.OwnerMessage{Project: id.Project(r.PathValue("project")), To: to, Key: r.Header.Get(api.KeyHeader),
				Content: req.Content, Attachments: req.Attachments}
			if c := req.Change; c != nil {
				msg.Change = &workflows.Change{Before: choiceOf(c.Before), Next: choiceOf(c.Next)}
			}
			ctx, cancel := context.WithTimeout(r.Context(), sendLimit)
			defer cancel()
			m, err := mail.SendOwner(ctx, msg)
			if errors.Is(err, team.ErrChanged) {
				var current api.Member
				if err = db.Read(r.Context(), func(tx *store.Tx) error {
					who, err := ownerMember(tx, r)
					if err != nil {
						return err
					}
					current, err = v.member(tx, who)
					return err
				}); err == nil {
					failStale(w, current)
					return
				}
			}
			reply(w, r, messageView(m), err)
		},
		"GET " + memberPath + "/messages": func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			after, ok := position(q.Get("after"))
			before, valid := position(q.Get("before"))
			if !ok || !valid || q.Has("after") && q.Has("before") {
				fail(w, r, problem.Invalid.Errorf("expected one message number"))
				return
			}
			var head int64
			var page api.Conversation
			err := db.Read(r.Context(), func(tx *store.Tx) error {
				who, err := ownerMember(tx, r)
				if err != nil {
					return err
				}
				family, err := team.FindMember(tx, who.Project, who.Member)
				if err != nil {
					return err
				}
				views, err := v.members(tx, []team.Family{family})
				if err != nil {
					return err
				}
				page.Member = views[0]
				var list []messages.Message
				if q.Has("after") {
					list, page.More, err = messages.After(tx, who.Member, after)
				} else {
					list, page.More, err = messages.Before(tx, who.Member, before)
				}
				if err != nil {
					return err
				}
				for _, m := range list {
					page.Messages = append(page.Messages, messageView(m))
				}
				if page.Abandoned, err = abandoned(tx, family, page, q.Has("after"), after, before); err != nil {
					return err
				}
				head, err = log.Head(tx)
				return err
			})
			if err != nil {
				fail(w, r, err)
				return
			}
			replyAt(w, r, head, page)
		},
		"PUT " + memberPath + "/read": func(w http.ResponseWriter, r *http.Request) {
			var req api.MarkRead
			if err := decode(w, r, &req); err != nil {
				fail(w, r, err)
				return
			}
			reply(w, r, nil, db.Write(r.Context(), func(tx *store.Tx) error {
				who, err := ownerMember(tx, r)
				if err != nil {
					return err
				}
				return mail.Messages.MarkRead(tx, who.Member, req.Number)
			}))
		},
	}
}

func choiceOf(c api.Choice) accounts.Choice {
	return accounts.Choice{Account: c.Account, Model: c.Model, Reasoning: provider.Reasoning(c.Reasoning), Persistent: c.Persistent}
}

func position(raw string) (int64, bool) {
	if raw == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	return n, err == nil && n >= 0
}

// abandoned returns the turns that belong to a page. It begins with its first message, or
// with the one that the client has already. It ends before the next message, because what
// comes later belongs to the page of that one.
func abandoned(tx *store.Tx, f team.Family, page api.Conversation, forward bool, after, before int64) ([]api.AbandonedTurn, error) {
	from, err := messages.SentAt(tx, f.Member, after)
	if err != nil {
		return nil, err
	}
	to, err := messages.SentAt(tx, f.Member, before)
	if err != nil {
		return nil, err
	}
	switch n := len(page.Messages); {
	case page.More && forward:
		to = page.Messages[n-1].SentAt
	case page.More:
		from = page.Messages[0].SentAt
	}
	list, err := loop.Abandoned(tx, f.Agents(), from, to)
	if err != nil {
		return nil, err
	}
	var out []api.AbandonedTurn
	for _, t := range list {
		a := api.AbandonedTurn{Turn: t.Run, After: after, At: t.At}
		for _, m := range page.Messages {
			if !m.SentAt.After(t.At) {
				a.After = m.Number
			}
		}
		if i := slices.IndexFunc(f.Subagents, func(s team.Subject) bool { return s.Agent == t.Agent }); i >= 0 {
			a.Subagent = label(f.Subagents[i])
		}
		out = append(out, a)
	}
	return out, nil
}

func messageView(m messages.Message) api.Message {
	v := api.Message{ID: m.ID, Number: m.Number, From: api.SenderMember, Content: m.Content, SentAt: m.At}
	if m.From == "human" {
		v.From = api.SenderOwner
	}
	if m.ReplyTo > 0 {
		v.Reply = &api.Reply{Number: m.ReplyTo, Excerpt: m.Excerpt}
	}
	for _, a := range m.Attachments {
		v.Attachments = append(v.Attachments, attachmentView(a))
	}
	return v
}
