package api

import (
	"net/http"

	"github.com/acentricai/projects/core/api"
)

func Pairing(newKey func() (api.PairingKey, error)) Handlers {
	return Handlers{
		"POST /v1/pairing-keys": func(w http.ResponseWriter, r *http.Request) {
			k, err := newKey()
			reply(w, r, k, err)
		},
	}
}
