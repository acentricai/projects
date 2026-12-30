package tools

import (
	"context"
	"errors"
	"flag"
	"io"
	"strings"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/resources"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link/protocol"
)

func RegisterResources(r *Registry, c Callers, s *resources.Service) error {
	access := func(ctx context.Context, h id.Host) resources.Access {
		return s.Agent(func(tx *store.Tx) (team.Subject, error) { return c.Resolve(tx, h, Invocation(ctx)) })
	}
	manager := func(ctx context.Context, h id.Host) bool {
		who, err := c.Lookup(ctx, h)
		return err == nil && who.Role == team.Manager
	}
	for _, cmd := range resourceCommands() {
		cmd.Allowed = manager
		cmd.Run = func(ctx context.Context, call Call) (protocol.Result, error) {
			value, err := resourceOperation(ctx, access(ctx, call.Host), cmd.Path, call.Args, call.Stdin)
			if err != nil {
				return resourceFailure(err), nil
			}
			return jsonResult(value)
		}
		if err := r.Register(cmd); err != nil {
			return err
		}
	}
	return r.Register(Command{
		Path: "use", Args: "[NAME [COMMAND [ARG...]]]", Summary: "Discover or call your project resources. Run tools use NAME for its commands.",
		Allowed: func(ctx context.Context, h id.Host) bool { _, err := c.Lookup(ctx, h); return err == nil },
		Children: func(ctx context.Context, h id.Host, name string) ([]Command, error) {
			return useResources(ctx, access(ctx, h), name)
		},
	})
}

func resourceFailure(err error) protocol.Result {
	message := "Resource unavailable. A failed call may already have taken effect."
	switch {
	case errors.Is(err, problem.Invalid):
		message = "Invalid resource or arguments. Check tools help."
	case errors.Is(err, resources.ErrAuth):
		message = "Resource authentication failed."
	case errors.Is(err, problem.Denied), errors.Is(err, problem.NotFound):
		return unavailable()
	case errors.Is(err, problem.Conflict):
		message = "Resource name taken or registration changed."
	case errors.Is(err, resources.ErrResponse):
		message = "Invalid response from resource. A call may already have taken effect."
	}
	return protocol.Result{ExitCode: 1, Stderr: []byte("tools: " + message + "\n")}
}

const registrationHelp = `Supply a public HTTPS base URL without credentials, a query or a fragment. Resource and command names match [a-z][a-z0-9-]{0,63}.
GET /tools returns {"tools":[{"name":"echo","summary":"Echo input","args":"[ARG ...]","details":"Optional help","stdin":true}]}.
POST /call receives {"id":"...","resource_id":"...","grant_id":"...","caller":{"project_id":"...","member_id":"...","agent_id":"...","role":"member"},"tool":"echo","args":[],"stdin":"hello"}.
Return {"exit_code":0,"stdout":"hello","stderr":""}. Use *_base64 instead of a text stream for binary data. Stdin is optional. Human calls omit member, agent and grant IDs.
POST /revoke receives id, resource_id, project_id, member_id and grant_id. Deduplicate by id and return 204. Decide how to handle in-flight calls.
Registration grants you use and delegation. Run tools resource refresh NAME after changing the catalog.
`

func resourceCommands() []Command {
	const credential = "Pass an optional bearer token via --stdin from a file or secret source. Keep it out of command arguments."
	return []Command{
		{Path: "resource list", Args: "[--member MEMBER_ID]", Summary: "List project resources and your permissions. Filter by a member’s grants.", Details: "can_use and can_delegate describe your permissions, including when filtering by member. Run tools use for callable resources."},
		{Path: "resource get", Args: "NAME", Summary: "Show tool summaries, member grants and your permissions. Use tools use NAME for commands."},
		{Path: "resource register", Args: "--name NAME --url HTTPS_URL [--description TEXT]", Stdin: true,
			Summary: "Register an external HTTPS resource and discover its tools.",
			Details: registrationHelp + credential},
		{Path: "resource update", Args: "NAME [--name NEW_NAME] [--url HTTPS_URL] [--description TEXT] [--clear-token]", Stdin: true,
			Summary: "Edit a registration you manage. Endpoint changes require replacing or clearing any existing token.",
			Details: "Use a public HTTPS base URL. " + credential},
		{Path: "resource refresh", Args: "NAME", Summary: "Reload tools and help for a resource you manage. Failure preserves the previous commands."},
		{Path: "resource delete", Args: "NAME", Summary: "Remove a registration you manage and all its grants. The server stays running."},
		{Path: "resource grant", Args: "NAME MEMBER_ID", Summary: "Give a member and its subagents access. Requires delegation."},
		{Path: "resource revoke", Args: "NAME MEMBER_ID", Summary: "Withdraw access for a member and its subagents. In-flight calls are up to the server."},
	}
}

type resourceToolSummary struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
}

type registration struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	ManagedBy   team.Role `json:"managed_by"`
	CanUse      bool      `json:"can_use"`
	CanDelegate bool      `json:"can_delegate"`
}

func resourceRow(v resources.Resource) registration {
	return registration{v.Name, v.Description, v.Policy.ManagedBy, v.CanUse, v.Policy.Manager.Delegate}
}

type resourceDetail struct {
	registration
	Members  []id.Member           `json:"members"`
	Tools    []resourceToolSummary `json:"tools"`
	URL      string                `json:"url,omitempty"`
	HasToken *bool                 `json:"has_bearer_token,omitempty"`
}

func resourceView(v resources.Resource) resourceDetail {
	out := resourceDetail{registration: resourceRow(v), Members: v.Policy.Members}
	if v.Policy.ManagedBy == team.Manager {
		out.URL, out.HasToken = v.Endpoint.URL, &v.HasBearerToken
	}
	for _, t := range v.Tools {
		out.Tools = append(out.Tools, resourceToolSummary{t.Name, t.Summary})
	}
	return out
}

func resourceReceipt(v resources.Resource, err error) (any, error) {
	return map[string]any{"name": v.Name, "tool_count": v.ToolCount}, err
}

func resourceOperation(ctx context.Context, access resources.Access, op string, args []string, stdin []byte) (any, error) {
	switch op {
	case "resource register":
		return resourceReceipt(editResource(ctx, access, resources.Ref{}, args, stdin))
	case "resource list":
		f := flag.NewFlagSet(op, flag.ContinueOnError)
		f.SetOutput(io.Discard)
		member := f.String("member", "", "")
		if f.Parse(args) != nil || f.NArg() != 0 || f.NFlag() != 0 && *member == "" {
			return nil, problem.Invalid
		}
		page, err := access.List(ctx, id.Member(*member))
		if err != nil {
			return nil, err
		}
		var rows []registration
		for _, v := range page.Rows {
			if v.Policy == nil {
				return nil, problem.Denied
			}
			rows = append(rows, resourceRow(v))
		}
		return rows, nil
	}
	if len(args) == 0 {
		return nil, problem.Invalid
	}
	v, err := access.Lookup(ctx, args[0])
	if err != nil {
		return nil, err
	}
	if v.Policy == nil {
		return nil, problem.Denied
	}
	if op == "resource update" {
		return resourceReceipt(editResource(ctx, access, v.Ref, args[1:], stdin))
	}
	if len(args) == 2 && (op == "resource grant" || op == "resource revoke") {
		grant := op == "resource grant"
		err := access.SetMember(ctx, id.Member(args[1]), v.ID, grant)
		return map[string]any{"name": v.Name, "member_id": args[1], "granted": grant}, err
	}
	if len(args) == 1 {
		switch op {
		case "resource get":
			return resourceView(v), nil
		case "resource refresh":
			return resourceReceipt(access.Refresh(ctx, v.Ref))
		case "resource delete":
			return map[string]string{"deleted": v.Name}, access.Delete(ctx, v.Ref)
		}
	}
	return nil, problem.Invalid
}

func editResource(ctx context.Context, access resources.Access, ref resources.Ref, args []string, stdin []byte) (resources.Resource, error) {
	f := flag.NewFlagSet("resource", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	name := f.String("name", "", "")
	desc := f.String("description", "", "")
	url := f.String("url", "", "")
	var clear bool
	if ref.ID != "" {
		f.BoolVar(&clear, "clear-token", false, "")
	}
	if f.Parse(args) != nil || f.NArg() != 0 {
		return resources.Resource{}, problem.Invalid
	}
	token := strings.TrimSuffix(strings.TrimSuffix(string(stdin), "\n"), "\r")
	if stdin != nil && (clear || token == "") {
		return resources.Resource{}, problem.Invalid
	}
	if ref.ID == "" {
		return access.Register(ctx, "", resources.Spec{Name: *name, Description: *desc, Endpoint: resources.Endpoint{URL: *url}}, token, nil)
	}
	var edits resources.Edits
	f.Visit(func(arg *flag.Flag) {
		switch arg.Name {
		case "name":
			edits.Name = name
		case "description":
			edits.Description = desc
		case "url":
			edits.URL = url
		}
	})
	if clear || stdin != nil {
		edits.BearerToken = &token
	}
	return access.Update(ctx, ref, edits)
}
