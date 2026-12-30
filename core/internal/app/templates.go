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
)

func templateHandlers(git *github.Service, engine *loop.Service) machines.TemplateHandlers {
	return machines.TemplateHandlers{
		Environment: git.Environment,
		// Replace with team.SandboxSize when project defaults land.
		Project: func(tx *store.Tx, p id.Project) (string, error) {
			_, err := team.Resolve(tx, team.Owner(p))
			return "small", err
		},
		Notice: func(tx *store.Tx, p id.Project, key, text string) error {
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
