package api

import (
	"encoding/json"
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func Transcript(db *store.DB, l *loop.Service) Handlers {
	control := func(change func(*store.Tx, id.Agent) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var member api.Member
			err := db.Write(r.Context(), func(tx *store.Tx) error {
				who, err := ownerMember(tx, r)
				if err != nil {
					return err
				}
				if err = change(tx, who.Agent); err != nil {
					return err
				}
				member, err = memberView(tx, l, who)
				return err
			})
			reply(w, r, member, err)
		}
	}
	return Handlers{
		"POST " + memberPath + "/pause":  control(l.Pause),
		"POST " + memberPath + "/resume": control(l.Resume),
		"GET " + memberPath + "/transcript": func(w http.ResponseWriter, r *http.Request) {
			after, ok := position(r.URL.Query().Get("after"))
			if !ok {
				fail(w, r, problem.Invalid.Errorf("invalid transcript position"))
				return
			}
			var entries []loop.Entry
			err := db.Read(r.Context(), func(tx *store.Tx) error {
				who, err := ownerMember(tx, r)
				if err != nil {
					return err
				}
				entries, err = l.Transcript(tx, who.Agent, loop.Window{After: after}, 100)
				return err
			})
			if err != nil {
				fail(w, r, err)
				return
			}
			var out []api.Entry
			for _, e := range entries {
				event, err := json.Marshal(e.Event)
				if err != nil {
					fail(w, r, err)
					return
				}
				out = append(out, api.Entry{Position: e.Position, At: e.At, Run: id.Run(e.Event.RunID), Outcome: e.Outcome, Event: event})
			}
			reply(w, r, out, nil)
		},
	}
}

func memberView(tx *store.Tx, l *loop.Service, who team.Subject) (api.Member, error) {
	saved, _, _, err := team.Assignment(tx, who.Agent)
	if err != nil {
		return api.Member{}, err
	}
	states, err := l.Status(tx, []id.Agent{who.Agent})
	if err != nil {
		return api.Member{}, err
	}
	st := states[who.Agent]
	m := api.Member{ID: who.Member, Role: api.MemberRole(who.Role), Name: who.Name, Archived: who.Archived, Choice: api.Choice{Account: saved.Account, Model: saved.Model, Reasoning: string(saved.Reasoning), Persistent: saved.Persistent}}
	var why api.StopReason
	switch {
	case st.Activity == loop.Paused:
		why = api.StopPaused
	case st.Waiting == loop.Recovery || st.Problem == loop.ReconciliationRequired:
		why = api.StopChecking
	case st.Waiting == loop.Failure:
		why = api.StopRetrying
	case st.Problem == loop.LimitReached:
		why = api.StopLimit
	case st.Problem == loop.AuthenticationRequired:
		why = api.StopSignIn
	case st.Problem == loop.SelectionDenied:
		why = api.StopDenied
	case st.Problem == loop.ModelUnavailable:
		why = api.StopModel
	case st.Problem == loop.ImagesUnavailable:
		why = api.StopImages
	case st.Problem == loop.HandoffUnsupported:
		why = api.StopArchive
	case st.Problem == loop.ProviderUnavailable:
		why = api.StopProvider
	case st.Problem != "":
		why = api.StopFailed
	}
	if why != "" {
		m.Stop = &api.Stop{Reason: why, Until: st.Until, Resume: st.Waiting == ""}
	}
	m.Busy = !m.Archived && m.Stop == nil && (st.Run != "" || st.Inputs > 0)
	m.Unread, err = messages.Unread(tx, who.Member)
	return m, err
}
