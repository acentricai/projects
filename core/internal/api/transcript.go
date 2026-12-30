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
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func Transcript(db *store.DB, l *loop.Service) Handlers {
	return Handlers{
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
		"GET " + memberPath + "/transcript/export": func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			window, _, err := transcriptWindow(q)
			format := loop.Format(q.Get("format"))
			if err == nil && format != loop.Markdown && format != loop.JSONL {
				err = problem.Invalid.Errorf("format must be markdown or jsonl")
			}
			if err == nil && (q.Has("kind") || q.Has("limit")) {
				err = problem.Invalid.Errorf("an export has all kinds of events and no limit")
			}
			var agent id.Agent
			if err == nil {
				err = db.Read(r.Context(), func(tx *store.Tx) (err error) { agent, err = transcriptAgent(tx, r); return err })
			}
			if err != nil {
				fail(w, r, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			if format == loop.JSONL {
				w.Header().Set("Content-Type", "application/x-ndjson")
			}
			d := &download{ResponseWriter: w}
			err = l.Export(r.Context(), agent, window, 0, format, d)
			if err != nil && d.begun {
				panic(http.ErrAbortHandler) // The status is sent. Only a broken transfer can still say it.
			}
			if err != nil {
				fail(w, r, err)
			}
		},
	}
}

// download remembers whether a part of the response has left.
type download struct {
	http.ResponseWriter
	begun bool
}

func (d *download) Write(p []byte) (int, error) {
	d.begun = true
	return d.ResponseWriter.Write(p)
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

// transcriptWindow reads the filters of a request. One that is empty or given twice is
// a mistake, and must not quietly show something else.
func transcriptWindow(q url.Values) (window loop.Window, limit int, err error) {
	for _, name := range []string{"agent", "after", "through", "limit", "kind"} {
		if q.Has(name) && (len(q[name]) != 1 || q[name][0] == "") {
			return window, 0, problem.Invalid.Errorf("%s needs exactly one value", name)
		}
	}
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
		Position: e.Position, At: e.At, Run: id.Run(e.Event.RunID), Provider: e.Provider, Session: e.Session, Outcome: e.Outcome, Final: int64(e.Final), Event: event, Compaction: e.Compaction,
		Choice: api.Choice{Account: e.Choice.Account, Model: e.Choice.Model, Reasoning: string(e.Choice.Reasoning), Persistent: e.Choice.Persistent},
	}
	if len(e.Origins) > 0 {
		out.Origins, err = json.Marshal(e.Origins)
	}
	return out, err
}
