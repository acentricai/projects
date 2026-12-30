package api

import (
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
)

// activity covers the whole family unless the request names one agent.
func activity(tx *store.Tx, work workflows.Members, r *http.Request) (out api.Activity, err error) {
	q := r.URL.Query()
	window, limit, err := transcriptWindow(q)
	if err == nil && q.Has("through") {
		err = problem.Invalid.Errorf("the latest activity has no end")
	}
	if err != nil {
		return out, err
	}
	one, err := transcriptAgent(tx, r)
	if err != nil {
		return out, err
	}
	who, err := team.Find(tx, one)
	if err != nil {
		return out, err
	}
	member, err := team.FindMember(tx, who.Project, who.Member)
	if err != nil {
		return out, err
	}
	agents := member.Agents()
	if q.Has("agent") {
		agents = []id.Agent{one}
	}

	now, err := work.Active(tx, member.Machine, agents)
	if err != nil {
		return out, err
	}
	names := map[id.Agent]string{}
	for _, s := range member.Subagents {
		names[s.Agent] = s.Name
	}
	for _, x := range now {
		phase := string(x.Phase)
		if phase == "" {
			phase = "bash"
		}
		out.Current = append(out.Current, api.Work{Agent: x.Agent, Name: names[x.Agent], Since: x.Since, Phase: phase, Model: x.Model, Command: x.Command, Background: x.Background})
	}

	start := &window.After
	if !q.Has("after") {
		start = nil
	}
	recent, err := loop.Recent(tx, agents, start, window.Kind, limit)
	for _, g := range recent {
		out.Recent = append(out.Recent, api.Glance{Position: g.Position, At: g.At, Agent: g.Agent, Kind: string(g.Kind), Outcome: g.Outcome, Text: g.Text, Tool: g.Tool, Failed: g.Failed})
	}
	return out, err
}
