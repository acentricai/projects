package personal

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link"
)

const (
	Kind = "personal"
	Name = "Computer"
)

type registry interface {
	Machine(id.Host) (link.Machine, error)
}

type Service struct {
	machine id.Machine
	host    id.Host
	hosts   registry
}

// New binds the place to this enrollment, not to the current connection.
func New(machine id.Machine, host id.Host, hosts registry) *Service {
	return &Service{machine: machine, host: host, hosts: hosts}
}

func (s *Service) match(r places.Ref) error {
	if r.Key != string(s.machine) || r.ID != string(s.host) {
		return problem.Conflict.Errorf("This Machine does not belong to this computer")
	}
	return nil
}

func (s *Service) info() link.Info {
	m, err := s.hosts.Machine(s.host)
	if err != nil {
		return link.Info{}
	}
	return m.Info()
}

func (s *Service) Check(context.Context) (places.Info, error) {
	info := s.info()
	if !info.Online {
		return places.Info{}, problem.Offline.Errorf("The computer is offline")
	}
	return places.Info{
		Owner:    cmp.Or(info.Hostname, Name),
		Version:  strings.TrimPrefix(info.DaemonVersion, "host/"),
		Computer: &places.Computer{System: info.OS + "/" + info.Arch},
	}, nil
}

func (*Service) Create(context.Context, places.Ref, places.Options) (string, error) {
	return "", problem.Invalid.Errorf("This computer supports only its existing Machine")
}

func (s *Service) State(_ context.Context, r places.Ref) (places.State, error) {
	if err := s.match(r); err != nil {
		return "", err
	}
	if !s.info().Online {
		return places.Away, nil
	}
	return places.Awake, nil
}

func (s *Service) KeepAwake(ctx context.Context, r places.Ref, _ time.Duration, _ bool) error {
	state, err := s.State(ctx, r)
	if state == places.Away {
		return problem.Offline.Errorf("The computer is offline")
	}
	return err
}

func (*Service) Install(context.Context, places.Ref, places.Program) error {
	return problem.Invalid.Errorf("Only the owner can install the Host on this computer")
}

// The Host connects to Core, not the other way around.
func (s *Service) Address(_ context.Context, r places.Ref) (string, error) {
	return "", s.match(r)
}

// Core disconnects the Host separately. All files belong to the owner.
func (s *Service) Delete(_ context.Context, r places.Ref) error { return s.match(r) }
