package api

import (
	"net/http"
	"strconv"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
)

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

func Messages(db *store.DB, log *events.Log, l *loop.Service, mail *messages.Service) Handlers {
	return Handlers{
		"POST " + memberPath + "/messages": func(w http.ResponseWriter, r *http.Request) {
			var req api.SendMessage
			if err := decodeUpTo(w, r, &req, 4<<20); err != nil {
				fail(w, r, err)
				return
			}
			if len(req.Attachments) != 0 || req.Change != nil {
				fail(w, r, problem.Invalid.Errorf("only plain messages are supported so far"))
				return
			}
			key := r.Header.Get(api.KeyHeader)
			var m messages.Message
			err := db.Write(r.Context(), func(tx *store.Tx) error {
				to, err := id.Parse[id.Member](r.PathValue("member"))
				if err != nil {
					return err
				}
				m, err = workflows.Send(tx, mail, id.Project(r.PathValue("project")), to, key, req.Content)
				return err
			})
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
				page.Member, err = memberView(tx, l, who)
				if err != nil {
					return err
				}
				const limit = 50
				var list []messages.Message
				if q.Has("after") {
					list, err = messages.WithHuman(tx, who.Member, after, limit+1)
				} else {
					list, err = messages.Before(tx, who.Member, before, limit+1)
				}
				if err != nil {
					return err
				}
				if page.More = len(list) > limit; page.More {
					if q.Has("after") {
						list = list[:limit]
					} else {
						list = list[1:]
					}
				}
				for _, m := range list {
					page.Messages = append(page.Messages, messageView(m))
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
	}
}

func position(raw string) (int64, bool) {
	if raw == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	return n, err == nil && n >= 0
}

func messageView(m messages.Message) api.Message {
	v := api.Message{ID: m.ID, Number: m.Number, From: api.SenderMember, Content: m.Content, SentAt: m.At}
	if m.From == "human" {
		v.From = api.SenderOwner
	}
	if m.ReplyTo > 0 {
		v.Reply = &api.Reply{Number: m.ReplyTo, Excerpt: m.Excerpt}
	}
	return v
}
