package tools

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/commands"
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

// failure is what a person or an agent has to deal with. A wait that ends by itself
// is none, and neither is a limit, even if the agent is paused too.
type failure struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

var refusals = map[provider.Refusal]string{
	provider.OnHold:     "it is on hold",
	provider.Unverified: "it has to be verified first",
	provider.NotAllowed: "its organization does not allow this use",
}

func agentFailure(st loop.Status) *failure {
	if st.Problem == "" || st.Problem == loop.LimitReached || st.Waiting != "" {
		return nil
	}
	text := "The agent stopped with an error."
	switch st.Problem {
	case loop.SelectionDenied:
		text = "The project no longer allows this account, model or reasoning level."
	case loop.AuthenticationRequired:
		text = "The provider account needs to sign in again."
		if why, ok := refusals[st.Refusal]; ok {
			text = "The provider does not accept this account: " + why + ". Signing in again does not help. Choose another account, or ask the owner to solve it with the provider."
		}
	case loop.ModelUnavailable:
		text = "The provider cannot use the selected model or reasoning level."
	case loop.ProviderUnavailable:
		text = "The provider could not complete the turn."
	case loop.ReconciliationRequired:
		text = "Core could not confirm the outcome of the last provider turn."
	case loop.ArchiveUnavailable:
		text = "The conversation could not be saved before moving to the new selection."
	case loop.ImagesUnavailable:
		text = "The agent could not load the images for this turn."
	}
	return &failure{string(st.Problem), text}
}

// waitingFor names what keeps an agent from working though nothing has failed.
func waitingFor(st loop.Status) string {
	switch st.Waiting {
	case loop.Limit:
		return "provider_limit"
	case loop.Failure:
		return "temporary_failure"
	case loop.Ready:
		return "manual_resume"
	}
	return string(st.Waiting)
}

// machineState describes the Machine of a member in one word, and its failure.
func machineState(st machines.Status, err error) (string, *failure) {
	switch {
	case err != nil || st.State == machines.Removing:
		return "missing", &failure{"machine_missing", "The Machine could not be found."}
	case st.Problem == "setup" && st.Setup.ExitCode != nil && *st.Setup.ExitCode != 0:
		return "failed", &failure{"machine_setup_failed", fmt.Sprintf("Setup script exited with code %d.", *st.Setup.ExitCode)}
	case st.Problem != "":
		return "failed", &failure{"machine_" + st.Problem + "_failed", "Machine " + st.Problem + " failed."}
	case st.State == machines.Attached:
		return "ready", nil
	}
	return "provisioning", nil
}

// overview is the part that member list and member get have in common.
type overview struct {
	ID         id.Member `json:"id"`
	Name       string    `json:"name"`
	Place      id.Place  `json:"place,omitempty"`
	Folder     string    `json:"folder,omitempty"`
	Topic      bool      `json:"topic"`  // The human works with it directly.
	Active     []string  `json:"active"` // What works now, see the help of member list.
	Paused     bool      `json:"paused"`
	Archived   bool      `json:"archived"`
	LastActive time.Time `json:"last_activity_at,omitzero"`
	WaitingFor string    `json:"waiting_for,omitempty"`
}

type memberRow struct {
	overview
	Error string `json:"error,omitempty"`
}

type memberPage struct {
	Members []memberRow `json:"members"`
	Next    string      `json:"next_cursor,omitempty"`
}

// activity is what the agents of a project do at one moment.
type activity struct {
	loops map[id.Agent]loop.Status
	jobs  map[id.Agent]bool // Whether one of its commands runs in the background.
}

func (m Members) activity(tx *store.Tx, list []team.Family) (a activity, err error) {
	var agents []id.Agent
	for _, p := range list {
		agents = append(agents, p.Agents()...)
	}
	if a.loops, err = m.Work.Loop.Status(tx, agents); err != nil {
		return a, err
	}
	a.jobs, err = inBackground(tx, agents)
	return a, err
}

// inBackground says which agents have a command that they do not wait for.
func inBackground(tx *store.Tx, agents []id.Agent) (map[id.Agent]bool, error) {
	running, err := commands.Active(tx, agents)
	out := map[id.Agent]bool{}
	for _, c := range running {
		out[c.Agent] = out[c.Agent] || c.Background
	}
	return out, err
}

// overview adds up a member with its subagents. The failure of the Machine matters
// most, then that of the first agent.
func (a activity) overview(p team.Family, broken *failure) (overview, *failure) {
	st := a.loops[p.Agent]
	v := overview{ID: p.Member, Name: p.Name, Topic: !p.Topic.IsZero(), Active: []string{}, Paused: st.Paused, Archived: p.Archived, WaitingFor: waitingFor(st)}
	if broken == nil {
		broken = agentFailure(st)
	}
	if st.Phase != "" {
		v.Active = append(v.Active, "agent")
	}
	background, working := a.jobs[p.Agent], false
	for _, s := range p.Subagents {
		sub := a.loops[s.Agent]
		working = working || sub.Phase != ""
		background = background || a.jobs[s.Agent]
		if f := agentFailure(sub); f != nil && !s.Archived && broken == nil {
			broken = &failure{"subagent_failed", fmt.Sprintf("Subagent %s stopped. %s", label(s), f.Message)}
		}
	}
	if working {
		v.Active = append(v.Active, "subagents")
	}
	if background {
		v.Active = append(v.Active, "background_commands")
	}
	return v, broken
}

func label(s team.Subject) string {
	if s.Name != "" {
		return s.Name
	}
	return string(s.Agent)
}

// lastActive is when something about a member last changed, or when one of its agents
// received or did something.
func (m Members) lastActive(tx *store.Tx, p team.Family) (time.Time, error) {
	agents := []id.Agent{p.Agent}
	for _, s := range p.Subagents {
		agents = append(agents, s.Agent)
	}
	all, err := loop.LastActive(tx, agents)
	if err != nil {
		return time.Time{}, err
	}
	last, err := messages.LastAt(tx, p.Member)
	if p.Updated.After(last) {
		last = p.Updated
	}
	for _, at := range all {
		if at.After(last) {
			last = at
		}
	}
	return last, err
}

type memberFilter struct {
	active, paused, failed *bool
	archived               bool
	after                  string
	limit                  int
}

func parseMemberList(args []string) (memberFilter, error) {
	f := newFlags()
	active, paused, failed := f.Bool("active", false, ""), f.Bool("paused", false, ""), f.Bool("error", false, "")
	var q memberFilter
	f.BoolVar(&q.archived, "archived", false, "")
	f.StringVar(&q.after, "after", "", "")
	f.IntVar(&q.limit, "limit", 100, "")
	if f.read(args) != nil || q.limit < 1 || q.limit > 1000 {
		return q, errUsage
	}
	for name, v := range map[string]struct{ from, to **bool }{"active": {&active, &q.active}, "paused": {&paused, &q.paused}, "error": {&failed, &q.failed}} {
		if f.set[name] {
			*v.to = *v.from
		}
	}
	return q, nil
}

// cursor is a position in the order of creation. It stays valid when the member is
// removed.
func cursor(p team.Family) string {
	return strconv.FormatInt(p.Created.UnixMilli(), 10) + "." + string(p.Member)
}

func parseCursor(text string) (at time.Time, m id.Member, err error) {
	raw, member, ok := strings.Cut(text, ".")
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || !ok || n < 0 || member == "" {
		return at, "", errUsage
	}
	return time.UnixMilli(n).UTC(), id.Member(member), nil
}

func (m Members) list(ctx context.Context, who workflows.Who, call Call) (any, error) {
	q, err := parseMemberList(call.Args)
	if err != nil {
		return nil, err
	}
	var from time.Time
	var last id.Member
	if q.after != "" {
		if from, last, err = parseCursor(q.after); err != nil {
			return nil, err
		}
	}
	page := memberPage{Members: []memberRow{}}
	states, err := m.Machines.List(ctx)
	if err != nil {
		return nil, err
	}
	status := make(map[id.Machine]machines.Status, len(states))
	for _, st := range states {
		status[st.ID] = st
	}
	err = m.DB.Read(ctx, func(tx *store.Tx) error {
		by, err := who(tx)
		if err != nil {
			return err
		}
		visible, err := workflows.VisiblePlaces(tx, m.Machines, by)
		if err != nil {
			return err
		}
		all, err := team.Members(tx, by.Project)
		if err != nil {
			return err
		}
		now, err := m.activity(tx, all)
		if err != nil {
			return err
		}
		is := func(want *bool, v bool) bool { return want == nil || *want == v }
		before := ""
		for _, p := range all {
			if p.Role != team.Member || p.Archived != q.archived || p.Created.Before(from) || p.Created.Equal(from) && p.Member <= last {
				continue
			}
			st := status[p.Machine]
			_, broken := machineState(st, nil)
			v, f := now.overview(p, broken)
			v.setPlace(st, visible)
			if !is(q.active, len(v.Active) > 0) || !is(q.paused, v.Paused) || !is(q.failed, f != nil) {
				continue
			}
			if len(page.Members) == q.limit { // There is another one, so the page has a next.
				page.Next = before
				return nil
			}
			if v.LastActive, err = m.lastActive(tx, p); err != nil {
				return err
			}
			row := memberRow{overview: v}
			if f != nil {
				row.Error = f.Type
			}
			page.Members, before = append(page.Members, row), cursor(p)
		}
		return nil
	})
	return page, err
}

type memberMachine struct {
	ID    id.Machine `json:"id"`
	State string     `json:"state"`
	Size  string     `json:"size,omitempty"`
	Host  string     `json:"hostname,omitempty"` // In the network of the project.
}

type subagentRow struct {
	ID         id.Agent  `json:"id"`
	Name       string    `json:"name,omitempty"`
	Model      string    `json:"model"`
	Active     bool      `json:"active"`
	Archived   bool      `json:"archived,omitempty"`
	Paused     bool      `json:"paused,omitempty"`
	WaitingFor string    `json:"waiting_for,omitempty"`
	ResumeAt   time.Time `json:"resume_at,omitzero"`
	Error      string    `json:"error,omitempty"`
	Stuck      id.Run    `json:"stuck_turn,omitempty"` // See member abandon.
}

type commandRow struct {
	Agent      id.Agent  `json:"subagent_id,omitempty"`
	Command    string    `json:"command"` // Its beginning.
	Background bool      `json:"background"`
	StartedAt  time.Time `json:"started_at"`
}

// commandRows are the commands in what agents do. A row of the agent that is shown
// does not name it.
func commandRows(all []workflows.Work, shown id.Agent) (out []commandRow) {
	for _, x := range all {
		if x.Phase != "" {
			continue
		}
		row := commandRow{Agent: x.Agent, Command: x.Command, Background: x.Background, StartedAt: x.Since}
		if x.Agent == shown {
			row.Agent = ""
		}
		out = append(out, row)
	}
	return out
}

type memberDetails struct {
	overview
	CreatedBy team.Role `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	assignment
	Current   *assignment   `json:"active_choice,omitempty"` // Of the running turn.
	Machine   memberMachine `json:"machine"`
	Subagents []subagentRow `json:"subagents"`
	Commands  []commandRow  `json:"commands,omitempty"` // Of all its agents.
	ResumeAt  time.Time     `json:"resume_at,omitzero"`
	Error     *failure      `json:"error,omitempty"`
	Stuck     id.Run        `json:"stuck_turn,omitempty"` // See member abandon.
}

// stuck returns the turn that can be abandoned now, if there is one.
func stuck(st loop.Status) id.Run {
	if st.Stuck {
		return st.Run
	}
	return ""
}

func (m Members) get(ctx context.Context, who workflows.Who, call Call) (any, error) {
	member, err := m.one(ctx, who, call.Args)
	if err != nil {
		return nil, err
	}
	st, err := m.Machines.Status(ctx, member.Machine)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	state, broken := machineState(st, err)
	var d memberDetails
	err = m.DB.Read(ctx, func(tx *store.Tx) error {
		by, err := who(tx)
		if err != nil {
			return err
		}
		visible, err := workflows.VisiblePlaces(tx, m.Machines, by)
		if err != nil {
			return err
		}
		p, err := team.FindMember(tx, member.Project, member.Member)
		if err != nil {
			return err
		}
		now, err := m.activity(tx, []team.Family{p})
		if err != nil {
			return err
		}
		choices := map[id.Agent]accounts.Choice{}
		saved, _, err := team.Selections(tx, p.Member)
		if err != nil {
			return err
		}
		for _, s := range saved {
			choices[s.Agent] = s.Choice
		}
		v, f := now.overview(p, broken)
		v.setPlace(st, visible)
		if v.LastActive, err = m.lastActive(tx, p); err != nil {
			return err
		}
		first := now.loops[p.Agent]
		d = memberDetails{overview: v, CreatedBy: p.Creator, CreatedAt: p.Created, assignment: assigned(choices[p.Agent]),
			Machine: memberMachine{ID: p.Machine, State: state, Size: st.Size}, Subagents: []subagentRow{}, ResumeAt: first.Until, Error: f, Stuck: stuck(first)}
		if first.Run != "" {
			d.Current = new(assigned(first.Choice))
		}
		for _, s := range p.Subagents {
			sub := now.loops[s.Agent]
			row := subagentRow{ID: s.Agent, Name: s.Name, Model: choices[s.Agent].Model, Active: sub.Phase != "", Archived: s.Archived,
				Paused: sub.Paused, WaitingFor: waitingFor(sub), ResumeAt: sub.Until, Stuck: stuck(sub)}
			if f := agentFailure(sub); f != nil {
				row.Error = f.Type
			}
			d.Subagents = append(d.Subagents, row)
		}
		net, err := m.Machines.Network(tx, p.Machine)
		if err != nil && !errors.Is(err, problem.NotFound) {
			return err
		}
		d.Machine.Host = net.Hostname
		all, err := m.Work.Active(tx, p.Machine, p.Agents())
		d.Commands = commandRows(all, p.Agent)
		return err
	})
	if problemOf, _ := problem.Of(err); problemOf == problem.NotFound {
		err = problem.NotFound.Errorf("There is no member %s.", member.Member)
	}
	return d, err
}
