package api

import (
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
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
			window, limit, err := transcriptWindow(r.URL.Query())
			if err != nil {
				fail(w, r, err)
				return
			}
			var entries []loop.Entry
			err = db.Read(r.Context(), func(tx *store.Tx) error {
				agent, err := transcriptAgent(tx, r)
				if err != nil {
					return err
				}
				entries, err = l.Transcript(tx, agent, window, limit)
				return err
			})
			if err != nil {
				fail(w, r, err)
				return
			}
			var out []api.Entry
			for _, e := range entries {
				entry, err := entryView(e)
				if err != nil {
					fail(w, r, err)
					return
				}
				out = append(out, entry)
			}
			reply(w, r, out, nil)
		},
	}
}

// transcriptAgent is the member, or the one of its subagents that ?agent= names.
func transcriptAgent(tx *store.Tx, r *http.Request) (id.Agent, error) {
	who, err := ownerMember(tx, r)
	if err != nil || !r.URL.Query().Has("agent") {
		return who.Agent, err
	}
	agent, err := team.Find(tx, id.Agent(r.URL.Query().Get("agent")))
	if err == nil && agent.Member != who.Member {
		err = problem.NotFound.Errorf("this member has no such agent")
	}
	return agent.Agent, err
}

func transcriptWindow(q url.Values) (window loop.Window, limit int, err error) {
	number := func(name string, or, most int64) int64 {
		if !q.Has(name) {
			return or
		}
		n, bad := strconv.ParseInt(q.Get(name), 10, 64)
		if bad != nil || n < 0 || n > most {
			err = problem.Invalid.Errorf("%s must be a number up to %d", name, most)
		}
		return n
	}
	window.After, window.Through = number("after", 0, math.MaxInt64), number("through", 0, math.MaxInt64)
	limit = int(number("limit", 100, 1000))
	if limit == 0 {
		err = problem.Invalid.Errorf("limit must be at least 1")
	}
	if q.Has("through") && window.Through == 0 {
		err = problem.Invalid.Errorf("through must be at least 1")
	}
	switch window.Kind = provider.EventKind(q.Get("kind")); window.Kind {
	case "", provider.KindUserMessage, provider.KindSteerMessage, provider.KindAssistantMessage, provider.KindToolCall, provider.KindToolFinished:
	default:
		err = problem.Invalid.Errorf("there is no such kind of event")
	}
	return window, limit, err
}

func entryView(e loop.Entry) (api.Entry, error) {
	event, err := json.Marshal(e.Event)
	if err != nil {
		return api.Entry{}, err
	}
	out := api.Entry{
		Position: e.Position, At: e.At, Run: id.Run(e.Event.RunID), Provider: e.Provider, Session: e.Session, Outcome: e.Outcome, Final: int64(e.Final), Event: event,
		Choice: api.Choice{Account: e.Choice.Account, Model: e.Choice.Model, Reasoning: string(e.Choice.Reasoning), Persistent: e.Choice.Persistent},
	}
	if len(e.Origins) > 0 {
		out.Origins, err = json.Marshal(e.Origins)
	}
	return out, err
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
	case st.Waiting == loop.Ready:
		why = api.StopReady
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
		m.Stop = &api.Stop{Reason: why, Until: st.Until, Resume: st.Waiting == "" || st.Waiting == loop.Ready}
	}
	m.Busy = !m.Archived && m.Stop == nil && (st.Run != "" || st.Inputs > 0)
	m.Unread, err = messages.Unread(tx, who.Member)
	return m, err
}
