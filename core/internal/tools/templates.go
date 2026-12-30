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
	"github.com/acentricai/projects/internal/link/protocol"
)

func RegisterTemplates(r *Registry, c Callers) error {
	commands := []Command{
		{Path: "project template get", Summary: "Show the template draft, active snapshot status, build time and unbuilt changes as JSON."},
		{Path: "project template update", Stdin: true, Summary: "Save a Bash build script without running it.", Details: "Use tools --stdin project template update < build.sh. Builds start from fresh Boat defaults. GitHub access is temporary. Never write credentials into the template."},
		{Path: "project template build", Summary: "Build the saved draft asynchronously on a fresh Boat sandbox. Uses compute.", Details: "A successful build replaces the project snapshot for future sandboxes. You will receive a completion notice. Existing Machines keep their disks."},
		{Path: "project template logs", Summary: "Print recent output and any error from the current or last template build."},
		{Path: "project template clear", Summary: "Delete the snapshot and build script. Future sandboxes use Boat defaults."},
	}
	for _, cmd := range commands {
		cmd.Allowed = func(ctx context.Context, h id.Host) bool {
			who, err := c.Lookup(ctx, h)
			return err == nil && who.Role == team.Manager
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
	if len(call.Args) != 0 || (action == "update") != (call.Stdin != nil) {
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
		v, err = c.Machines.Template(tx, from.Project)
		if err != nil || action == "get" || action == "logs" {
			return err
		}
		in := machines.TemplateAction{Action: action, Revision: v.Revision}
		if action == "update" {
			script := string(call.Stdin)
			in.Script = &script
		}
		v, err = c.Machines.ChangeTemplate(tx, from.Project, in, string(from.Agent), "cli:"+rand.Text())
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
