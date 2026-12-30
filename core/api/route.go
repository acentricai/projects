package api

import (
	"errors"
	"fmt"
	"strings"
)

// Audience says who may call a route.
type Audience string

const (
	// Browser routes are passed on by Gateway for a paired browser.
	Browser Audience = "browser"
	// Front routes are called by Gateway's own code, never for a browser as is.
	Front Audience = "front"
	// Operator routes exist only on operator.sock, which Gateway cannot open.
	Operator Audience = "operator"
)

// KeyHeader carries the request key.
const KeyHeader = "Idempotency-Key"

// Route is one operation of the API.
type Route struct {
	Method string
	Path   string // As in http.ServeMux, starting with /v1/.
	For    Audience
	Key    bool // The caller must choose a request key, so that a retry has no second effect.

	// Zero values of the JSON types. Nil means none.
	Request  any
	Response any
	Events   any // The route is a stream of server-sent events of this type.
}

// Pattern identifies the route, such as "GET /v1/status".
func (r Route) Pattern() string { return r.Method + " " + r.Path }

// Check finds mistakes in a list of routes. Core does not start with one.
func Check(routes []Route) error {
	var errs []error
	seen := map[string]bool{}
	for _, r := range routes {
		bad := func(why string) { errs = append(errs, fmt.Errorf("route %q: %s", r.Pattern(), why)) }
		switch r.For {
		case Browser, Front, Operator:
		case "":
			bad("has no audience")
		default:
			bad("has the unknown audience " + string(r.For))
		}
		switch r.Method {
		case "GET":
			if r.Key || r.Request != nil {
				bad("a GET takes neither a key nor a body")
			}
		case "POST", "PUT", "PATCH", "DELETE":
		default:
			bad("has an unknown method")
		}
		if !strings.HasPrefix(r.Path, "/v1/") {
			bad("is not under /v1/")
		}
		if r.Events != nil && r.Response != nil {
			bad("has both a response and events")
		}
		if seen[r.Pattern()] {
			bad("is listed twice")
		}
		seen[r.Pattern()] = true
	}
	return errors.Join(errs...)
}
