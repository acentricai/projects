package api

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
)

func Members(work workflows.Members) Handlers {
	db, v := work.DB, views{work.Loop, work.Machines}
	control := func(change func(*store.Tx, team.Subject) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var m api.Member
			err := db.Write(r.Context(), func(tx *store.Tx) error {
				who, err := ownerMember(tx, r)
				if err != nil {
					return err
				}
				if err = change(tx, who); err != nil {
					return err
				}
				if who, err = ownerMember(tx, r); err != nil {
					return err
				}
				m, err = v.member(tx, who)
				return err
			})
			reply(w, r, m, err)
		}
	}
	target := func(r *http.Request) workflows.Who {
		return func(tx *store.Tx) (team.Subject, error) { return ownerMember(tx, r) }
	}
	// answer shows how the member is after a change, and also after a stale one.
	answer := func(w http.ResponseWriter, r *http.Request, err error) {
		var m api.Member
		stale := errors.Is(err, team.ErrChanged)
		if err == nil || stale {
			err = db.Read(r.Context(), func(tx *store.Tx) error {
				who, err := ownerMember(tx, r)
				if err == nil {
					m, err = v.member(tx, who)
				}
				return err
			})
		}
		if stale && err == nil {
			failStale(w, m)
			return
		}
		reply(w, r, m, err)
	}
	const path = "/v1/projects/{project}/members"
	return Handlers{
		"POST " + memberPath + "/pause":  control(work.Pause),
		"POST " + memberPath + "/resume": control(work.Resume),
		"POST " + memberPath + "/abandon": func(w http.ResponseWriter, r *http.Request) {
			var in api.AbandonTurn
			err := decode(w, r, &in)
			if err == nil {
				err = work.Abandon(r.Context(), target(r), in.Turn)
			}
			answer(w, r, err)
		},
		"DELETE " + memberPath + "/topic": func(w http.ResponseWriter, r *http.Request) {
			err := db.Write(r.Context(), func(tx *store.Tx) error {
				who, err := ownerMember(tx, r)
				if err != nil {
					return err
				}
				return work.Team.DropTopic(tx, who)
			})
			reply(w, r, nil, err)
		},
		"DELETE " + memberPath: func(w http.ResponseWriter, r *http.Request) {
			err := db.Write(r.Context(), func(tx *store.Tx) error {
				if _, err := team.Resolve(tx, team.Owner(id.Project(r.PathValue("project")))); err != nil {
					return err
				}
				who, err := ownerMember(tx, r)
				if errors.Is(err, problem.NotFound) {
					return nil
				}
				if err != nil {
					return err
				}
				return work.Delete(tx, who)
			})
			reply(w, r, nil, err)
		},
		"GET " + memberPath + "/activity": func(w http.ResponseWriter, r *http.Request) {
			var out api.Activity
			err := db.Read(r.Context(), func(tx *store.Tx) (err error) { out, err = activity(tx, work, r); return err })
			reply(w, r, out, err)
		},
		"GET " + memberPath: func(w http.ResponseWriter, r *http.Request) { answer(w, r, nil) },
		"PATCH " + memberPath: func(w http.ResponseWriter, r *http.Request) {
			var in api.EditMember
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			if in.Revision < 1 {
				fail(w, r, problem.Invalid.Errorf("an edit needs the revision of the member"))
				return
			}
			e := workflows.Edit{Name: in.Name, Revision: in.Revision}
			if c := in.Choice; c != nil {
				e.Account, e.Model = c.Account, c.Model
				e.Reasoning = func(accounts.Choice) accounts.Choice { return choiceOf(*c) }
			}
			_, _, err := work.Update(r.Context(), target(r), e)
			answer(w, r, err)
		},
		"POST " + memberPath + "/provision": func(w http.ResponseWriter, r *http.Request) {
			var in api.RetrySetup
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			who, err := work.RetrySetup(r.Context(), target(r), r.Header.Get(api.KeyHeader), in.UseProjectSetup)
			var m api.MemberMachine
			if err == nil {
				err = db.Read(r.Context(), func(tx *store.Tx) (err error) { m, err = v.machine(tx, who.Machine); return err })
			}
			reply(w, r, m, err)
		},
		"GET " + memberPath + "/setup/logs": func(w http.ResponseWriter, r *http.Request) {
			var who team.Subject
			err := db.Read(r.Context(), func(tx *store.Tx) (err error) { who, err = ownerMember(tx, r); return err })
			var text string
			if err == nil {
				text, err = work.Machines.SetupLogs(r.Context(), who.Machine)
			}
			if err != nil {
				fail(w, r, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			_, _ = io.WriteString(w, text)
		},
		"GET " + path: func(w http.ResponseWriter, r *http.Request) {
			var out []api.Member
			var head int64
			err := db.Read(r.Context(), func(tx *store.Tx) error {
				owner, err := team.Resolve(tx, team.Owner(id.Project(r.PathValue("project"))))
				if err != nil {
					return err
				}
				list, err := team.Members(tx, owner.Project)
				if err != nil {
					return err
				}
				slices.Reverse(list[1:]) // The Manager stays first.
				if out, err = v.members(tx, list); err != nil {
					return err
				}
				head, err = work.Log.Head(tx)
				return err
			})
			if err != nil {
				fail(w, r, err)
				return
			}
			replyAt(w, r, head, out)
		},
		"POST " + path: func(w http.ResponseWriter, r *http.Request) {
			var in api.CreateMember
			if err := decodeUpTo(w, r, &in, 4<<20); err != nil {
				fail(w, r, err)
				return
			}
			if strings.TrimSpace(in.Content) == "" {
				fail(w, r, problem.Invalid.Errorf("a new member needs a message"))
				return
			}
			owner := func(tx *store.Tx) (team.Subject, error) {
				return team.Resolve(tx, team.Owner(id.Project(r.PathValue("project"))))
			}
			ctx, cancel := context.WithTimeout(r.Context(), sendLimit)
			defer cancel()
			who, err := work.Create(ctx, owner, r.Header.Get(api.KeyHeader), workflows.NewMember{
				Name: title(in.Content), Choice: choiceOf(in.Choice), Message: in.Content, Uploads: in.Attachments,
				Place: in.Place, Folder: in.Folder,
			})
			var m api.Member
			if err == nil {
				err = db.Read(r.Context(), func(tx *store.Tx) (err error) { m, err = v.member(tx, who); return err })
			}
			reply(w, r, m, err)
		},
	}
}

// title makes a name out of the beginning of a message.
func title(content string) string {
	runes := []rune(strings.Join(strings.Fields(content), " "))
	if len(runes) > 60 {
		return string(runes[:59]) + "…"
	}
	return string(runes)
}

// views builds what the owner sees of members.
type views struct {
	loop     *loop.Service
	machines *machines.Service
}

func (v views) member(tx *store.Tx, who team.Subject) (api.Member, error) {
	f, err := team.FindMember(tx, who.Project, who.Member)
	if err != nil {
		return api.Member{}, err
	}
	list, err := v.members(tx, []team.Family{f})
	if err != nil {
		return api.Member{}, err
	}
	return list[0], nil
}

// label is what a person sees of a subagent. Not all have a name.
func label(subagent team.Subject) string { return cmp.Or(subagent.Name, string(subagent.Agent)) }

func (v views) members(tx *store.Tx, all []team.Family) ([]api.Member, error) {
	agents := make([]id.Agent, len(all))
	var everybody []id.Agent // Also the subagents.
	memberIDs := make([]id.Member, len(all))
	machineIDs := make([]id.Machine, len(all))
	for i, f := range all {
		agents[i] = f.Agent
		memberIDs[i] = f.Member
		machineIDs[i] = f.Machine
		everybody = append(everybody, f.Agents()...)
	}
	states, err := v.loop.Status(tx, agents)
	if err != nil {
		return nil, err
	}
	worked, err := loop.LastWorked(tx, everybody)
	if err != nil {
		return nil, err
	}
	left, err := v.loop.StuckTurns(tx)
	if err != nil {
		return nil, err
	}
	// The member's own turn comes from states. Core may have stopped looking at it since,
	// and then the member would be recovering and stuck at the same time.
	stuck := map[id.Member][]api.StuckTurn{}
	for _, t := range left {
		if t.Role == team.Subagent {
			stuck[t.Member] = append(stuck[t.Member], api.StuckTurn{Turn: t.Run, Subagent: label(t.Subject)})
		}
	}
	healths, err := v.machines.Healths(tx, machineIDs)
	if err != nil {
		return nil, err
	}
	unreads, err := messages.Unreads(tx, memberIDs)
	if err != nil {
		return nil, err
	}
	out := make([]api.Member, 0, len(all))
	for _, f := range all {
		st := states[f.Agent]
		m := api.Member{
			ID:       f.Member,
			Role:     api.MemberRole(f.Role),
			Name:     f.Name,
			Archived: f.Archived,
			Revision: f.Revision,
			Choice:   api.Choice{Account: f.Choice.Account, Model: f.Choice.Model, Reasoning: string(f.Choice.Reasoning), Persistent: f.Choice.Persistent},
			Unread:   unreads[f.Member],
			Place:    healths[f.Machine].Place,
			Folder:   healths[f.Machine].Folder,

			TopicSince: f.Topic,
		}
		for _, a := range f.Agents() {
			if at := worked[a]; at.After(m.LastActive) {
				m.LastActive = at
			}
		}
		if st.Stuck {
			m.Stuck = []api.StuckTurn{{Turn: st.Run}}
		}
		m.Stuck = append(m.Stuck, stuck[f.Member]...)
		if why := stopped(st); why != "" {
			m.Stop = &api.Stop{Reason: why, Until: st.Until, Resume: st.Waiting == "" || st.Waiting == loop.Ready}
			if why == api.StopSignIn {
				m.Stop.Account = api.AccountRefusal(st.Refusal)
			}
		}
		m.Busy = !m.Archived && m.Stop == nil && (st.Run != "" || st.Inputs > 0)
		m.Phase, m.PhaseSince = phase(st)
		if m.Machine, err = v.memberMachine(tx, f.Machine, healths); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func (v views) memberMachine(tx *store.Tx, m id.Machine, healths map[id.Machine]machines.Health) (api.MemberMachine, error) {
	h, ok := healths[m]
	if !ok {
		return api.MemberMachine{State: api.MachineOffline, Reason: "The Machine does not exist any more."}, nil
	}
	out := memberMachine(h)
	if out.State == api.MachineStarting {
		if _, err := v.machines.Ready(tx, m); errors.Is(err, problem.Unavailable) {
			out.Reason, out.Retryable = "The Machine could not be set up.", true
		} else if err != nil && !errors.Is(err, problem.NotFound) {
			return api.MemberMachine{}, err
		}
	}
	return out, nil
}

// machine says how the Machine of a member is. One that is being removed is gone for
// the owner already.
func (v views) machine(tx *store.Tx, m id.Machine) (api.MemberMachine, error) {
	healths, err := v.machines.Healths(tx, []id.Machine{m})
	if err != nil {
		return api.MemberMachine{}, err
	}
	return v.memberMachine(tx, m, healths)
}

// phase leaves out what the loop still does after the end of a turn.
func phase(st loop.Status) (api.Phase, time.Time) {
	switch {
	case !st.Recovering.IsZero():
		return api.PhaseRecovering, st.Recovering.UTC()
	case st.Phase == loop.Starting, st.Phase != "" && st.Run != "":
		return api.Phase(st.Phase), st.Since.UTC()
	}
	return "", time.Time{}
}

func stopped(st loop.Status) api.StopReason {
	switch {
	case st.Activity == loop.Paused:
		return api.StopPaused
	case st.Waiting == loop.Recovery || st.Problem == loop.ReconciliationRequired:
		return api.StopChecking
	case st.Waiting == loop.Failure:
		return api.StopRetrying
	case st.Waiting == loop.Ready:
		return api.StopReady
	case st.Problem == loop.LimitReached:
		return api.StopLimit
	case st.Problem == loop.AuthenticationRequired:
		return api.StopSignIn
	case st.Problem == loop.SelectionDenied:
		return api.StopDenied
	case st.Problem == loop.ModelUnavailable:
		return api.StopModel
	case st.Problem == loop.ImagesUnavailable:
		return api.StopImages
	case st.Problem == loop.ArchiveUnavailable:
		return api.StopArchive
	case st.Problem == loop.ProviderUnavailable:
		return api.StopProvider
	case st.Problem != "":
		return api.StopFailed
	}
	return ""
}
