package tools

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func TestManagerPlaces(t *testing.T) {
	ctx := t.Context()
	r := placestest.Config()
	computer := placestest.NewComputer()
	r.Automatic = &places.Automatic{Provider: "local", Name: "Core", Service: computer}
	o := officeAt(t, r)
	var local, sandbox id.Place
	o.check(o.DB.Write(ctx, func(tx *store.Tx) error {
		if err := r.Bootstrap(tx, "test-value"); err != nil {
			return err
		}
		var err error
		sandbox, err = r.First(tx)
		if err != nil {
			return err
		}
		return tx.QueryRow(`SELECT id FROM places WHERE automatic`).Scan(&local)
	}))
	hidden := id.New[id.Place]()
	o.write(`INSERT INTO places(id,provider,name) VALUES(?,'test','hidden')`, hidden)
	grant := func(ids ...id.Place) {
		t.Helper()
		o.check(o.DB.Write(ctx, func(tx *store.Tx) error {
			p, err := team.ProjectByID(tx, o.manager.Project)
			if err != nil {
				return err
			}
			_, ok, err := o.Work.Team.EditProject(tx, p.ID, p.Revision, team.ProjectEdit{Places: &ids})
			if err == nil && !ok {
				t.Error("grant not saved")
			}
			return err
		}))
	}
	manager := o.manager
	o.manager = o.project("Another")
	grant(local)
	o.add("OtherProject")
	o.manager = manager
	grant(local, sandbox)
	who := func(tx *store.Tx) (team.Subject, error) { return team.Find(tx, manager.Agent) }
	args := []string{"--name", "Worker", "--account", o.account, "--model", scripted.Model, "--idempotency-key", "once"}
	o.call(o.create, problem.Invalid, args...)
	o.call(o.create, problem.Denied, append(args, "--place", string(hidden))...)
	args = append(args, "--place", string(local), "--folder", "work/here")
	create := func() (out struct {
		ID    id.Member    `json:"id"`
		Place *placeDetail `json:"place"`
	}) {
		t.Helper()
		v, err := o.create(ctx, who, Call{Args: args})
		o.check(err)
		result, err := jsonResult(v)
		o.check(err)
		o.check(json.Unmarshal(result.Stdout, &out))
		return out
	}
	first := create()
	if first.Place == nil || first.Place.ID != local || first.Place.Computer == nil || len(first.Place.Members) != 1 || first.Place.Members[0].ID != first.ID {
		t.Fatalf("missing place after create: %+v", first.Place)
	}
	if d := o.details(string(first.ID)); d.Place != local || d.Folder != "work/here" {
		t.Fatal("wrong member assignment", d)
	}
	page, err := o.list(ctx, who, Call{})
	o.check(err)
	if row := page.(memberPage).Members[0]; row.Place != local || row.Folder != "work/here" {
		t.Fatal("wrong list assignment", row)
	}
	computer.Cut(true)
	if replay := create(); replay.ID != first.ID || replay.Place == nil || replay.Place.State != "away" || replay.Place.Computer != nil {
		t.Fatal("inspection failure lost the receipt or reported stale load")
	}
	computer.Cut(false)
	changed := slices.Clone(args)
	changed[len(changed)-1] = "another"
	o.call(o.create, store.ErrConflict, changed...)
	worker := o.add("Remote", "--place", string(sandbox), "--message", "start")
	if _, err := o.listPlaces(ctx, func(tx *store.Tx) (team.Subject, error) { return team.Primary(tx, manager.Project, id.Member(worker)) }, Call{}); !errors.Is(err, errManager) {
		t.Fatal("member could list places", err)
	}
	// Work in the sandbox contributes to active turns on Core, not to
	// the load or number of members on the Core computer.
	life, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = o.loop.Run(life, &Native{}) }()
	defer func() { stop(); <-done }()
	select {
	case turn := <-o.turns:
		defer turn.Finish("done")
	case <-time.After(10 * time.Second):
		t.Fatal("turn never started")
	}
	view, err := o.listPlaces(ctx, who, Call{})
	o.check(err)
	result, err := jsonResult(view)
	o.check(err)
	for _, private := range []string{"test-value", "owner-", "OtherProject", "credential", "service", "revision", string(hidden)} {
		if strings.Contains(string(result.Stdout), private) {
			t.Fatal("private detail in place list", private)
		}
	}
	list := view.([]placeDetail)
	if len(list) != 3 {
		t.Fatalf("unexpected places: %+v", list)
	}
	for _, p := range list {
		if len(p.Members) != 1 {
			t.Fatalf("wrong project membership: %+v", p)
		}
		switch p.ID {
		case local:
			if !p.CoreRunsHere || p.ActiveTurns == nil || *p.ActiveTurns != 1 || !p.ForMembers || p.YouWorkHere || p.Computer == nil || p.Computer.MemoryFree == 0 || p.Members[0].ID != first.ID {
				t.Fatalf("wrong local place: %+v", p)
			}
		case sandbox:
			if p.ActiveTurns != nil || !p.ForMembers || p.Computer != nil || !slices.Contains(p.Sizes, "small") || !slices.Contains(p.Members[0].Active, "agent") {
				t.Fatalf("wrong sandbox: %+v", p)
			}
		default:
			if !p.YouWorkHere || p.ForMembers || p.Members[0].ID != manager.Member {
				t.Fatalf("wrong Manager place: %+v", p)
			}
		}
	}
	grant(sandbox)
	if replay := create(); replay.ID != first.ID || replay.Place != nil {
		t.Fatal("replay disclosed a revoked place")
	}
	if d := o.details(string(first.ID)); d.Place != "" || d.Folder != "" {
		t.Fatal("member get disclosed a revoked place")
	}
}
