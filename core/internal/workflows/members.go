package workflows

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/resources"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// Members creates members and controls them.
type Members struct {
	Mail
	Machines *machines.Service
}

// Who finds out who is asking. It is called in every transaction again, because
// the answer can change while a provider checks something.
type Who func(*store.Tx) (team.Subject, error)

// NewMember is a request for a member. Its JSON tells a retry from another request.
type NewMember struct {
	Place   id.Place `json:",omitempty"`
	Folder  string   `json:",omitempty"`
	Name    string
	Choice  accounts.Choice
	Prefer  bool            // Core chooses the reasoning. Choice has only an account and a model.
	Size    string          // Of the sandbox. Empty is what the project uses.
	Message string          // The first message. Empty leaves the member idle.
	Uploads []id.Attachment // Files of the owner that go with the message.
	Attach  []string        // Or paths on the Machine of the Manager.

	Resources []string // Names of what it may use from the start.

	// Topic makes it a topic of the owner at once. A request without it looks like one
	// from before topics, so that a retry after an upgrade is still the same request.
	Topic bool `json:",omitempty"`
}

// Create adds a member with a sandbox of its own, and returns before the sandbox is
// ready. Everything is saved together, so there is either a member with a Machine
// that will be prepared, or nothing. A repeated key returns the first member.
func (s Members) Create(ctx context.Context, who Who, key string, n NewMember) (team.Subject, error) {
	raw, err := json.Marshal(n)
	if err != nil {
		return team.Subject{}, err
	}
	if len(n.Uploads)+len(n.Attach) > 0 && n.Message == "" {
		return team.Subject{}, problem.Invalid.Errorf("files need a message")
	}
	request := store.Request{Operation: "members.create", Key: key, Digest: sha256.Sum256(raw)}
	for range 3 { // The grants can change while the choice is checked.
		member, err := s.tryCreate(ctx, who, request, n)
		if !errors.Is(err, team.ErrChanged) {
			return member, err
		}
	}
	return team.Subject{}, team.ErrChanged
}

func (s Members) tryCreate(ctx context.Context, who Who, request store.Request, n NewMember) (team.Subject, error) {
	var by, prior team.Subject
	var found bool
	var grants accounts.Grants
	var revision int64
	var use []id.Resource
	err := s.DB.Read(ctx, func(tx *store.Tx) (err error) {
		if by, err = creator(tx, who, &request); err != nil {
			return err
		}
		if prior, found, err = replayed(tx, by.Project, request); err != nil || found {
			return err
		}
		if err := s.settled(tx, by.Project); err != nil {
			return err
		}
		if use, err = resources.PrepareGrants(tx, by, n.Resources); err != nil {
			return err
		}
		if grants, err = team.Grants(tx, by.Project); err != nil {
			return err
		}
		revision, err = team.Revision(tx, by.Project)
		return err
	})
	if err != nil || found {
		return prior, err
	}
	// The provider may have to be asked, which can take long.
	if n.Prefer {
		n.Choice, err = s.Accounts.InitialChoice(ctx, n.Choice.Account, n.Choice.Model, grants)
	} else {
		n.Choice, err = s.Accounts.ValidateChoice(ctx, n.Choice, grants)
	}
	if err != nil {
		return team.Subject{}, unchecked(ctx, err)
	}
	first := messages.Draft{From: by, Content: n.Message, Key: "create:" + rand.Text(), Attachments: n.Attach}
	if len(n.Attach) > 0 {
		first.Files = s.Messages.Capture(ctx, first)
		defer s.discard(ctx, first.Files)
	} else {
		first.Files = s.Messages.Uploads(ctx, by.Project, n.Uploads)
		for _, a := range n.Uploads {
			first.Attachments = append(first.Attachments, string(a))
		}
	}
	var member team.Subject
	err = s.DB.Write(ctx, func(tx *store.Tx) (err error) {
		member, err = s.create(tx, who, request, revision, n, use, first)
		return err
	})
	return member, err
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

func (s Members) create(tx *store.Tx, who Who, r store.Request, revision int64, n NewMember, use []id.Resource, first messages.Draft) (team.Subject, error) {
	by, err := creator(tx, who, &r)
	if err != nil {
		return team.Subject{}, err
	}
	if prior, found, err := replayed(tx, by.Project, r); err != nil || found {
		return prior, err
	}
	if now, err := team.Revision(tx, by.Project); err != nil {
		return team.Subject{}, err
	} else if now != revision || by.Agent != first.From.Agent || by.Machine != first.From.Machine {
		return team.Subject{}, team.ErrChanged
	}
	if err := s.settled(tx, by.Project); err != nil {
		return team.Subject{}, err
	}
	place, err := MemberPlace(tx, s.Machines, by.Project, n.Place)
	if err != nil {
		return team.Subject{}, err
	}
	size, setup, err := team.SandboxAt(tx, by.Project, place)
	if err != nil {
		return team.Subject{}, err
	}
	project, err := team.ProjectByID(tx, by.Project)
	if err != nil {
		return team.Subject{}, err
	}
	spec, err := placement(tx, s.Machines, by.Project, place, project.Name, n.Name, n.Size, n.Folder)
	if err != nil {
		return team.Subject{}, err
	}
	if spec.Folder == "" && spec.Size == "" {
		spec.Size = size
	}
	spec.SetupScript = setup
	machine, err := s.Machines.Reserve(tx, spec)
	if err != nil {
		return team.Subject{}, err
	}
	member, err := s.Team.CreateMember(tx, by, team.NewMember{Name: n.Name, Machine: machine, Choice: n.Choice})
	if err != nil {
		return team.Subject{}, err
	}
	if err := resources.InitialGrants(tx, by, member.Member, use); err != nil {
		return team.Subject{}, err
	}
	if n.Topic {
		if err := s.Team.AddTopic(tx, member, time.Now()); err != nil {
			return team.Subject{}, err
		}
	}
	if n.Message != "" {
		first.From, first.To = by, string(member.Member)
		if _, err := s.Deliver(tx, first); err != nil {
			return team.Subject{}, err
		}
	}
	if err := store.Save(tx, r, string(member.Member)); err != nil {
		return team.Subject{}, err
	}
	return member, s.Machines.Provision(tx, machine)
}

// Edit is what changes about a member. The zero value of a field keeps what there is.
type Edit struct {
	Revision int64 // The one that somebody saw, see team.MemberRevision. Zero is any.

	Name    string
	Topic   *bool      // Whether it is a topic of the owner.
	Account id.Account // Another account needs a model too.
	Model   string
	// Reasoning changes the reasoning of a choice. Without it, another model gets
	// what Core prefers for it.
	Reasoning func(accounts.Choice) accounts.Choice
}

// Update changes a member, all of it or nothing. A new account is for its subagents
// too, see Choose. A running turn keeps its choice, and nothing resumes. While the new
// choice is checked, somebody else can change the member. This edit was then meant for
// something that is no more, and returns team.ErrChanged.
func (s Members) Update(ctx context.Context, find Who, e Edit) (member team.Subject, choice accounts.Choice, err error) {
	var plan move
	var grants accounts.Grants
	seen := func(tx *store.Tx) error {
		now, err := team.MemberRevision(tx, member.Member)
		if err == nil && e.Revision != 0 && now != e.Revision {
			err = team.ErrChanged
		}
		return err
	}
	err = s.DB.Read(ctx, func(tx *store.Tx) error {
		if member, err = find(tx); err != nil {
			return err
		}
		if err := seen(tx); err != nil {
			return err
		}
		plan.before, grants, err = team.Selections(tx, member.Member)
		return err
	})
	if err != nil {
		return member, choice, err
	}
	choice = plan.before[0].Choice
	if e.Account != "" || e.Model != "" || e.Reasoning != nil {
		if choice, err = s.edited(ctx, choice, e, grants); err != nil {
			return member, choice, err
		}
		if plan.next, err = Choose(ctx, s.Accounts, plan.before, grants, choice); err != nil {
			return member, choice, err
		}
		choice = plan.next[0].Choice
	}
	err = s.DB.Write(ctx, func(tx *store.Tx) error {
		now, err := find(tx)
		if err != nil {
			return err
		}
		if now.Member != member.Member || e.Name != "" && now.Name != member.Name {
			return team.ErrChanged
		}
		if err := seen(tx); err != nil {
			return err
		}
		if plan.next != nil {
			if err := s.move(tx, member.Member, plan); err != nil {
				return err
			}
		}
		if e.Topic != nil && *e.Topic {
			err = s.Team.AddTopic(tx, now, time.Now())
		} else if e.Topic != nil {
			err = s.Team.DropTopic(tx, now)
		}
		if err != nil || e.Name == "" {
			return err
		}
		if err := s.Team.Rename(tx, member.Member, e.Name); err != nil {
			return err
		}
		member, err = find(tx)
		return err
	})
	return member, choice, err
}

func (s Members) edited(ctx context.Context, c accounts.Choice, e Edit, g accounts.Grants) (accounts.Choice, error) {
	moves := e.Account != "" && e.Account != c.Account
	if moves && e.Model == "" {
		return c, problem.Invalid.Errorf("another account needs a model too")
	}
	other := moves || e.Model != "" && e.Model != c.Model
	if other {
		c = accounts.Choice{Account: c.Account, Model: e.Model}
		if moves {
			c.Account = e.Account
		}
	}
	if e.Reasoning != nil {
		return e.Reasoning(c), nil
	}
	if !other {
		return c, nil
	}
	c, err := s.Accounts.InitialChoice(ctx, c.Account, c.Model, g)
	if err != nil {
		err = unchecked(ctx, err)
	}
	return c, err
}
