package team

import (
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

func TestMembers(t *testing.T) {
	f := newFamily(t)
	var unnamed Subject
	check(t, f.write(t, func(tx *store.Tx) (err error) {
		if unnamed, err = f.s.CreateSubagent(tx, f.member, NewSubagent{Name: "gone"}); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE agents SET name=NULL WHERE id=?`, unnamed.Agent)
		return err
	}))
	unnamed.Name = "" // And not that of its member.
	check(t, f.db.Read(t.Context(), func(tx *store.Tx) error {
		list, err := Members(tx, f.manager.Project)
		if err != nil {
			return err
		}
		if len(list) != 3 || list[0].Subject != f.manager || list[0].Creator != Human {
			t.Fatal("the Manager is not the first", list)
		}
		for _, p := range list[1:] {
			one, err := FindMember(tx, f.manager.Project, p.Member)
			if err != nil || one.Subject != p.Subject || len(one.Subagents) != len(p.Subagents) || one.Created != p.Created {
				t.Error("alone it is another one", p, one, err)
			}
			switch p.Member {
			case f.member.Member:
				if p.Subject != f.member || p.Creator != Manager || p.Created.IsZero() || len(p.Subagents) != 2 {
					t.Error("member", p)
				}
				for _, s := range p.Subagents {
					if s != f.helper && s != unnamed {
						t.Error("subagent", s)
					}
				}
			case f.second.Member:
				if p.Subject != f.second || p.Creator != Human || len(p.Subagents) != 0 {
					t.Error("second", p)
				}
			}
		}
		for _, m := range []id.Member{"", "mb-unknown", f.otherMember.Member} {
			_, err := FindMember(tx, f.manager.Project, m)
			want(t, err, problem.NotFound)
		}
		return nil
	}))
	rename := func(name string) error {
		return f.write(t, func(tx *store.Tx) error { return f.s.Rename(tx, f.second.Member, name) })
	}
	check(t, rename(" Ada ")) // Like the first one.
	for _, name := range []string{"", " ", "a\x00", strings.Repeat("x", 257)} {
		want(t, rename(name), problem.Invalid)
	}
	check(t, f.db.Read(t.Context(), func(tx *store.Tx) error {
		s, err := Find(tx, f.second.Agent)
		if s.Name != "Ada" {
			t.Error(s)
		}
		return err
	}))
}

func TestFamilyChoiceRevisionAndAgentStates(t *testing.T) {
	f := newFamily(t)
	check(t, f.write(t, func(tx *store.Tx) error { return f.s.SetArchived(tx, f.second.Agent, true) }))
	var beforeRev int64
	check(t, f.db.Read(t.Context(), func(tx *store.Tx) error {
		all, err := Members(tx, f.manager.Project)
		if err != nil {
			return err
		}
		for _, fam := range all {
			wantChoice, _, _, err := Assignment(tx, fam.Agent)
			if err != nil {
				return err
			}
			wantRev, err := MemberRevision(tx, fam.Member)
			if err != nil {
				return err
			}
			if fam.Choice != wantChoice || fam.Revision != wantRev {
				t.Fatalf("member %s: got (%+v, %d), want (%+v, %d)", fam.Member, fam.Choice, fam.Revision, wantChoice, wantRev)
			}
			if fam.Member == f.member.Member {
				beforeRev = fam.Revision
			}
		}
		states, err := AgentStates(tx, []id.Agent{f.manager.Agent, f.member.Agent, f.second.Agent, "ag-missing"})
		if err != nil {
			return err
		}
		if len(states) != 3 || !states[f.manager.Agent] || !states[f.member.Agent] || states[f.second.Agent] {
			t.Fatalf("unexpected AgentStates: %+v", states)
		}
		if _, ok := states["ag-missing"]; ok {
			t.Fatalf("missing agent included: %+v", states)
		}
		empty, err := AgentStates(tx, nil)
		if err != nil || len(empty) != 0 {
			t.Fatalf("empty AgentStates: %v %v", empty, err)
		}
		return nil
	}))
	check(t, f.write(t, func(tx *store.Tx) error { return f.s.Rename(tx, f.member.Member, "Renamed") }))
	check(t, f.db.Read(t.Context(), func(tx *store.Tx) error {
		fam, err := FindMember(tx, f.manager.Project, f.member.Member)
		if err != nil {
			return err
		}
		if fam.Revision != beforeRev+1 {
			t.Fatalf("revision did not increment: got %d, want %d", fam.Revision, beforeRev+1)
		}
		return nil
	}))
}
