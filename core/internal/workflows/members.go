package workflows

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// Members creates members and controls them.
type Members struct {
	Mail
	Machines *machines.Service
	Loop     *loop.Service
}

// Who finds out who is asking. It is called in every transaction again, because
// the answer can change while a provider checks something.
type Who func(*store.Tx) (team.Subject, error)

// NewMember is a request for a member. Its JSON tells a retry from another request.
type NewMember struct {
	Name    string
	Choice  accounts.Choice
	Prefer  bool            // Core chooses the reasoning. Choice has only an account and a model.
	Size    string          // Of the sandbox. Empty is what the project uses.
	Message string          // The first message. Empty leaves the member idle.
	Uploads []id.Attachment // Files of the owner that go with the message.
}

// Create adds a member with a sandbox of its own, and returns before the sandbox is
// ready. Everything is saved together, so there is either a member with a Machine
// that will be prepared, or nothing. A repeated key returns the first member.
func (s Members) Create(ctx context.Context, who Who, key string, n NewMember) (team.Subject, error) {
	raw, err := json.Marshal(n)
	if err != nil {
		return team.Subject{}, err
	}
	if len(n.Uploads) > 0 && n.Message == "" {
		return team.Subject{}, problem.Invalid.Errorf("files need a message")
	}
	request := store.Request{Operation: "members.create", Key: key, Digest: sha256.Sum256(raw)}
	asked := n.Choice
	for range 3 { // The grants can change while the choice is checked.
		var prior team.Subject
		var found bool
		var project id.Project
		var grants accounts.Grants
		var revision int64
		err := s.DB.Read(ctx, func(tx *store.Tx) error {
			by, err := creator(tx, who, &request)
			if err != nil {
				return err
			}
			project = by.Project
			if prior, found, err = replayed(tx, project, request); err != nil || found {
				return err
			}
			if err := s.settled(tx, project); err != nil {
				return err
			}
			if grants, err = team.Grants(tx, project); err != nil {
				return err
			}
			revision, err = team.Revision(tx, project)
			return err
		})
		if err != nil || found {
			return prior, err
		}
		// The provider may have to be asked, which can take long.
		choice := asked
		if n.Prefer {
			choice, err = s.Accounts.InitialChoice(ctx, asked.Account, asked.Model, grants)
		} else {
			choice, err = s.Accounts.ValidateChoice(ctx, asked, grants)
		}
		if err != nil {
			return team.Subject{}, unchecked(ctx, err)
		}
		n.Choice = choice
		files := s.Messages.Uploads(ctx, project, n.Uploads)
		var member team.Subject
		err = s.DB.Write(ctx, func(tx *store.Tx) (err error) {
			member, err = s.create(tx, who, request, revision, n, files)
			return err
		})
		if !errors.Is(err, team.ErrChanged) {
			return member, err
		}
	}
	return team.Subject{}, team.ErrChanged
}

// creator returns who asks and completes the request with it. Each creator has keys
// of its own.
func creator(tx *store.Tx, who Who, r *store.Request) (team.Subject, error) {
	by, err := who(tx)
	if err != nil {
		return team.Subject{}, err
	}
	if by.Role != team.Human && by.Role != team.Manager {
		return team.Subject{}, problem.Denied.Errorf("only the owner and the Manager can add members")
	}
	r.Scope, r.Actor = string(by.Project), string(by.Role)
	return by, nil
}

// replayed looks for the member that this request has created before. If that member
// is gone, the key still cannot create another one.
func replayed(tx *store.Tx, p id.Project, r store.Request) (team.Subject, bool, error) {
	prior, found, err := store.Replay(tx, r)
	if err != nil || !found {
		return team.Subject{}, false, err
	}
	m, err := team.Primary(tx, p, id.Member(prior))
	return m, true, err
}

// settled refuses members in a project that is still being set up.
func (s Members) settled(tx *store.Tx, p id.Project) error {
	manager, err := team.Primary(tx, p, "")
	if err != nil {
		return err
	}
	ready, err := s.Machines.Ready(tx, manager.Machine)
	if err == nil && !ready {
		err = problem.Busy.Errorf("the project is still being set up")
	}
	return err
}

func (s Members) create(tx *store.Tx, who Who, r store.Request, revision int64, n NewMember, files messages.Files) (team.Subject, error) {
	by, err := creator(tx, who, &r)
	if err != nil {
		return team.Subject{}, err
	}
	if prior, found, err := replayed(tx, by.Project, r); err != nil || found {
		return prior, err
	}
	if now, err := team.Revision(tx, by.Project); err != nil {
		return team.Subject{}, err
	} else if now != revision {
		return team.Subject{}, team.ErrChanged
	}
	if _, err := accounts.Get(tx, n.Choice.Account); err != nil {
		return team.Subject{}, err
	}
	if err := s.settled(tx, by.Project); err != nil {
		return team.Subject{}, err
	}
	size, setup, err := team.Sandbox(tx, by.Project)
	if err != nil {
		return team.Subject{}, err
	}
	if n.Size != "" {
		size = n.Size
	}
	machine, err := s.Machines.Reserve(tx, machines.Spec{Project: by.Project, Size: size, SetupScript: setup})
	if err != nil {
		return team.Subject{}, err
	}
	member, err := s.Team.CreateMember(tx, by, team.NewMember{Name: n.Name, Machine: machine, Choice: n.Choice})
	if err != nil {
		return team.Subject{}, err
	}
	if n.Message != "" {
		first := messages.Draft{From: by, To: string(member.Member), Content: n.Message, Files: files, Key: "create:" + string(member.Member)}
		if _, err := s.Deliver(tx, first); err != nil {
			return team.Subject{}, err
		}
	}
	if err := store.Save(tx, r, string(member.Member)); err != nil {
		return team.Subject{}, err
	}
	return member, s.Machines.Provision(tx, machine)
}
