package tools

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
	"github.com/acentricai/projects/internal/link/protocol"
)

func RegisterTemplates(r *Registry, c Callers) error {
	commands := []Command{
		{Path: "project template get", Summary: "Show the template draft, active snapshot status, build time and unbuilt changes as JSON."},
		{Path: "project template update", Stdin: true, Summary: "Save a Bash build script without running it.", Details: "Use tools --stdin project template update < build.sh. Builds start from a fresh sandbox. GitHub access is temporary. Never write credentials into the template."},
		{Path: "project template build", Summary: "Build the saved draft asynchronously on a fresh sandbox. Uses compute.", Details: "A successful build replaces the snapshot for future sandboxes at this place. You will receive a completion notice. Existing Machines keep their disks."},
		{Path: "project template logs", Summary: "Print recent output and any error from the current or last template build."},
		{Path: "project template clear", Summary: "Delete the snapshot and build script. Future sandboxes at this place use its defaults."},
	}
	for _, cmd := range commands {
		cmd.Args = "[--place ID]"
		cmd.Details = strings.TrimSpace(cmd.Details + " Choose --place from tools project get when more than one place is granted.")
		cmd.Allowed = func(ctx context.Context, h id.Host) bool {
			return c.DB.Read(ctx, func(tx *store.Tx) error {
				who, err := c.Resolve(tx, h, Invocation(ctx))
				if err != nil || who.Role != team.Manager {
					return problem.Denied
				}
				allowed, explicit, err := team.MemberPlaces(tx, who.Project)
				if err != nil {
					return err
				}
				if !explicit {
					allowed = []id.Place{""}
				}
				for _, p := range allowed {
					if c.Machines.SupportsTemplates(tx, p) {
						return nil
					}
				}
				return problem.Denied
			}) == nil
		}
		action := strings.TrimPrefix(cmd.Path, "project template ")
		cmd.Run = func(ctx context.Context, call Call) (protocol.Result, error) {
			return templateCommand(ctx, c, call, action)
		}
		if err := r.Register(cmd); err != nil {
			return err
		}
	}
	return nil
}

func templateCommand(ctx context.Context, c Callers, call Call, action string) (protocol.Result, error) {
	f := newFlags()
	place := f.String("place", "", "")
	if err := f.read(call.Args); err != nil {
		return refused(err), nil
	}
	var requested id.Place
	if *place != "" {
		var err error
		requested, err = id.Parse[id.Place](*place)
		if err != nil {
			return refused(err), nil
		}
	}
	if (action == "update") != (call.Stdin != nil) {
		return usage("template update requires --stdin; other template commands take no input"), nil
	}
	var v machines.Template
	transaction := c.DB.Write
	if action == "get" || action == "logs" {
		transaction = c.DB.Read
	}
	err := transaction(ctx, func(tx *store.Tx) error {
		from, err := c.Resolve(tx, call.Host, Invocation(ctx))
		if err != nil || from.Role != team.Manager {
			return problem.Denied
		}
		v, err = managerTemplate(tx, c.Machines, from, requested, action, call.Stdin)
		return err
	})
	if errors.Is(err, problem.Denied) || errors.Is(err, problem.NotFound) {
		return unavailable(), nil
	}
	if err != nil {
		text := "Template operation failed. Check tools project template get."
		if _, ok := problem.Of(err); ok {
			text = err.Error()
		}
		return protocol.Result{ExitCode: 1, Stderr: []byte("tools: " + text + "\n")}, nil
	}
	switch action {
	case "get":
		v.Logs = ""
		return jsonResult(v)
	case "logs":
		if v.Error != "" {
			v.Logs = strings.TrimRight(v.Logs, "\n") + "\n" + v.Error + "\n"
		}
		return protocol.Result{Stdout: []byte(v.Logs)}, nil
	default:
		return jsonResult(map[string]any{"state": v.State, "active": v.Active, "changed": v.Changed})
	}
}

// Resolve the current grant and use it in the same transaction. Even logs
// and drafts must not reveal templates from a place the Manager lost.
func managerTemplate(tx *store.Tx, ms *machines.Service, from team.Subject, requested id.Place, action string, stdin []byte) (machines.Template, error) {
	place, err := workflows.MemberPlace(tx, ms, from.Project, requested)
	if err != nil {
		return machines.Template{}, err
	}
	v, err := ms.TemplateAt(tx, from.Project, place)
	if err != nil || action == "get" || action == "logs" {
		return v, err
	}
	in := machines.TemplateAction{Place: place, Action: action, Revision: v.Revision}
	if action == "update" {
		in.Script = new(string(stdin))
	}
	return ms.ChangeTemplate(tx, from.Project, in, string(from.Agent), "cli:"+rand.Text())
}
