package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/problem"
)

// Clients drops what is pending under the label of a client. Every module that
// keeps such things passes its function here. It must be safe to repeat, and leave
// finished things alone.
func Clients(drops ...func(ctx context.Context, label string) error) Handlers {
	return Handlers{"DELETE /v1/clients/{client}": func(w http.ResponseWriter, r *http.Request) {
		label := r.PathValue("client")
		if !validLabel(label) {
			fail(w, r, errLabel)
			return
		}
		var first error
		for _, drop := range drops { // All of them, even if one fails.
			if err := drop(r.Context(), label); err != nil && first == nil {
				first = err
			}
		}
		reply(w, r, nil, first)
	}}
}

var errLabel = problem.Invalid.Errorf("the label of a client has 1 to 64 letters, digits, \"-\" or \"_\"")

// clientLabel returns the label of the client that sent the request. It is empty
// for an operator who gave none. Modules refuse to start something for a client
// without a label.
func clientLabel(r *http.Request) (string, error) {
	values := r.Header.Values(api.ClientHeader)
	if len(values) == 0 {
		return "", nil
	}
	if len(values) > 1 || !validLabel(values[0]) {
		return "", errLabel
	}
	return values[0], nil
}

func validLabel(s string) bool {
	const allowed = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	return s != "" && len(s) <= 64 && strings.Trim(s, allowed) == ""
}
