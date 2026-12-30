package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/resources"
	"github.com/acentricai/projects/internal/link/protocol"
)

// Only the use group is global. Its children belong to this particular
// lookup, and Invoke rechecks the pinned actor, grant and catalog revision.
func useResources(ctx context.Context, access resources.Access, name string) ([]Command, error) {
	visible := func(context.Context, id.Host) bool { return true }
	if name == "" {
		page, err := access.List(ctx, "")
		if err != nil {
			return nil, err
		}
		out := make([]Command, 0, len(page.Rows))
		for _, v := range page.Rows {
			if !v.CanUse {
				continue
			}
			summary := strings.Join(strings.Fields(v.Description), " ")
			if summary == "" {
				summary = "List resource commands."
			}
			out = append(out, Command{Path: "use " + v.Name, Summary: summary, Allowed: visible})
		}
		return out, nil
	}
	v, err := access.Lookup(ctx, name)
	if errors.Is(err, resources.ErrMissing) || err == nil && !v.CanUse {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	path := "use " + v.Name
	return []Command{{Path: path, Allowed: visible, Children: func(_ context.Context, _ id.Host, next string) ([]Command, error) {
		out := []Command{}
		for _, t := range v.Tools {
			if next != "" && next != t.Name {
				continue
			}
			out = append(out, Command{Path: path + " " + t.Name, Summary: t.Summary, Args: t.Args, Details: t.Details, Stdin: t.Stdin, Allowed: visible,
				Run: func(ctx context.Context, c Call) (protocol.Result, error) {
					res, err := access.Invoke(ctx, v.Ref, resources.Input{Tool: t.Name, Args: c.Args, Stdin: c.Stdin})
					if err != nil {
						return resourceFailure(err), nil
					}
					return protocol.Result(res), nil
				},
			})
		}
		return out, nil
	}}}, nil
}
