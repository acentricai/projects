package tools

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
	"github.com/acentricai/projects/internal/link/protocol"
)

func RegisterProjects(r *Registry, c Callers, group *team.Service) error {
	for _, cmd := range []Command{
		{Path: "project get", Summary: "Show the project ID, name, description, timezone and Machine settings for new members."},
		{Path: "project update", Args: "--description TEXT", Stdin: true, Summary: "Replace the project description with Markdown.", Details: "Use tools --stdin project update --description - < description.md for a file. Pass an empty string to clear the description."},
		{Path: "project machine-setup get", Summary: "Print the Bash script that runs once when a new Machine is provisioned. Empty if unset."},
		{Path: "project machine-setup update", Args: "[--clear]", Stdin: true, Summary: "Replace or clear the Bash setup script for future Machines.", Details: "Use tools --stdin project machine-setup update < setup.sh or tools project machine-setup update --clear. Existing reservations keep their original script."},
	} {
		cmd.Allowed = func(ctx context.Context, h id.Host) bool {
			who, err := c.Lookup(ctx, h)
			return err == nil && who.Role == team.Manager
		}
		cmd.Run = func(ctx context.Context, call Call) (protocol.Result, error) {
			return projectCommand(ctx, c, group, cmd.Path, call)
		}
		if err := r.Register(cmd); err != nil {
			return err
		}
	}
	return nil
}

func projectEdit(path string, call Call) (team.ProjectEdit, bool) {
	switch path {
	case "project machine-setup update":
		switch {
		case len(call.Args) == 1 && call.Args[0] == "--clear" && call.Stdin == nil:
			return team.ProjectEdit{Script: new("")}, true
		case len(call.Args) == 0 && len(call.Stdin) > 0:
			return team.ProjectEdit{Script: new(string(call.Stdin))}, true
		}
	case "project update":
		var text string
		switch {
		case len(call.Args) == 2 && call.Args[0] == "--description":
			text = call.Args[1]
		case len(call.Args) == 1 && strings.HasPrefix(call.Args[0], "--description="):
			text = strings.TrimPrefix(call.Args[0], "--description=")
		default:
			return team.ProjectEdit{}, false
		}
		if (text == "-") != (call.Stdin != nil) {
			return team.ProjectEdit{}, false
		}
		if text == "-" {
			text = string(call.Stdin)
		}
		return team.ProjectEdit{Description: &text}, true
	}
	return team.ProjectEdit{}, false
}

func projectCommand(ctx context.Context, c Callers, group *team.Service, path string, call Call) (protocol.Result, error) {
	edits, update := projectEdit(path, call)
	read := path == "project get" || path == "project machine-setup get"
	if read && (len(call.Args) != 0 || call.Stdin != nil) || !read && !update {
		return cliFailure(problem.Invalid), nil
	}
	transaction := c.DB.Read
	if update {
		transaction = c.DB.Write
	}
	var result any
	var script string
	err := transaction(ctx, func(tx *store.Tx) error {
		who, err := c.Resolve(tx, call.Host, Invocation(ctx))
		if err != nil || who.Role != team.Manager {
			return problem.Denied
		}
		p, err := team.ProjectByID(tx, who.Project)
		if err != nil {
			return err
		}
		if p.Agent != who.Agent {
			return problem.Denied
		}
		if update {
			// Use the latest revision inside the write. CLI edits replace one
			// field and can never write back an old copy of other settings.
			_, ok, err := group.EditProject(tx, p.ID, p.Revision, edits)
			if err != nil {
				return err
			}
			if !ok {
				return problem.Conflict
			}
			result = map[string]any{"id": p.ID, "updated_at": time.Now().UTC()}
			return nil
		}
		_, script, err = team.SandboxAt(tx, p.ID, "")
		if err != nil || path == "project machine-setup get" {
			return err
		}
		description, err := team.Description(tx, p.ID)
		if err != nil {
			return err
		}
		machine := map[string]any{"has_setup_script": script != ""}
		allowed, explicit, err := team.MemberPlaces(tx, p.ID)
		if err != nil {
			return err
		}
		if explicit && len(allowed) != 1 {
			// There is no single place whose size or template applies.
			machine["places"] = allowed
		} else {
			place, err := workflows.MemberPlace(tx, c.Machines, p.ID, "")
			if err != nil {
				return err
			}
			machine["place"] = place
			if c.Machines.SupportsTemplates(tx, place) {
				size, _, err := team.SandboxAt(tx, p.ID, place)
				if err != nil {
					return err
				}
				template, err := c.Machines.TemplateAt(tx, p.ID, place)
				if err != nil {
					return err
				}
				machine["size"], machine["has_template"] = size, template.Active
			}
		}
		result = map[string]any{"id": p.ID, "name": p.Name, "description": description, "timezone": p.Timezone, "machine": machine}
		return nil
	})
	if errors.Is(err, problem.Denied) || errors.Is(err, problem.NotFound) {
		return unavailable(), nil
	}
	if err != nil {
		text := "Project operation failed. Check tools project get."
		if _, ok := problem.Of(err); ok {
			text = err.Error()
		}
		return protocol.Result{ExitCode: 1, Stderr: []byte("tools: " + text + "\n")}, nil
	}
	if path == "project machine-setup get" {
		return protocol.Result{Stdout: []byte(script)}, nil
	}
	return jsonResult(result)
}
