package workflows

import (
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

func TestPlaceMetadata(t *testing.T) {
	ctx := t.Context()
	s := openPlaceVersion(t, storetest.Dir(t), true)
	defer s.DB.Close()
	project := oldPlaceProject(t, s)
	s.Registry.ReadHardware(ctx)
	account, err := s.Connect(ctx, store.Request{Actor: "owner", Operation: "places/connect", Key: "key"}, s.Registry.Provider, "Account in another project", "credential")
	check(t, err)
	check(t, s.DB.Write(ctx, func(tx *store.Tx) error {
		ids, err := s.Registry.All(tx)
		if err != nil {
			return err
		}
		_, _, err = team.New(s.Log).EditProject(tx, project, 1, team.ProjectEdit{Places: &[]id.Place{ids[0]}})
		return err
	}))
	check(t, s.DB.Read(ctx, func(tx *store.Tx) error {
		members, err := team.Members(tx, project)
		if err != nil {
			return err
		}
		manager := members[0].Subject
		sandbox, visible, err := s.Environment(tx, manager)
		if err != nil {
			return err
		}
		if sandbox || len(visible) != 2 || !visible[0].ForMembers || visible[0].YouWorkHere || !visible[0].CoreRunsHere || visible[1].ForMembers || !visible[1].YouWorkHere {
			t.Fatalf("unexpected placement %+v", visible)
		}
		prompt, err := team.Instructions(tx, manager, time.Now(), sandbox, visible...)
		if err != nil {
			return err
		}
		_, metadata, _ := strings.Cut(prompt, "\n# Environment\n")
		for _, want := range []string{`"cores": 12`, `"memory": 38654705664`, `"system": "macOS`, `"for_members": false`} {
			if !strings.Contains(metadata, want) {
				t.Errorf("missing %s: %s", want, metadata)
			}
		}
		for _, omit := range []string{`"load"`, `"disk_free"`, `"memory_free"`, string(account.ID), account.Owner, account.Name} {
			if strings.Contains(metadata, omit) {
				t.Errorf("unexpected %q in prompt metadata", omit)
			}
		}
		manager.Role = team.Member
		_, other, err := s.Environment(tx, manager)
		if len(other) > 0 {
			t.Errorf("places disclosed to a member: %+v", other)
		}
		return err
	}))
}
