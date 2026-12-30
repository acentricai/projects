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
