package app

import (
	"errors"

	"github.com/acentricai/projects/core/internal/github"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
)

func templateHandlers(git *github.Service, engine *loop.Service, ms *machines.Service) machines.TemplateHandlers {
	return machines.TemplateHandlers{
		Environment: git.Environment,
		Project:     team.SandboxAt,
		Notice: func(tx *store.Tx, p id.Project, place id.Place, key, text string) error {
			// The owner can build at a place the Manager cannot use. A grant
			// may also have been revoked while this build was running.
			if _, err := workflows.MemberPlace(tx, ms, p, place); err != nil {
				if errors.Is(err, problem.Denied) || errors.Is(err, problem.NotFound) {
					return nil
				}
				return err
			}
			manager, err := team.Route(tx, team.Subject{Role: team.Human, Project: p}, string(team.Manager))
			if errors.Is(err, problem.NotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			return engine.Enqueue(tx, manager.Agent, loop.Input{Key: key, Kind: loop.KindSystem, Delivery: team.Notice, Text: text})
		},
	}
}
