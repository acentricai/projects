package api

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/acentricai/projects/core/internal/automations"
)

// A success acknowledges durable admission, not execution. Only the inbound
// listener has this route, never the owner or browser API.
func webhookRoute(mux *http.ServeMux, s *automations.Service) {
	mux.HandleFunc("POST "+automations.WebhookPrefix+"{hook}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" || len(r.Header.Values("Content-Type")) != 1 || len(r.Header.Values("Content-Encoding")) != 0 {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, automations.MaxWebhookBody))
		if err != nil {
			var limit *http.MaxBytesError
			if errors.As(err, &limit) {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
			} else {
				w.WriteHeader(http.StatusBadRequest)
			}
			return
		}
		call, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		err = s.Deliver(call, r.URL.Path, r.Header, data)
		switch {
		case err == nil:
			w.WriteHeader(http.StatusAccepted)
		case errors.Is(err, automations.ErrMissing):
			w.WriteHeader(http.StatusNotFound)
		case errors.Is(err, automations.ErrInvalid):
			w.WriteHeader(http.StatusBadRequest)
		case errors.Is(err, automations.ErrConflict), errors.Is(err, automations.ErrSuspended):
			w.WriteHeader(http.StatusConflict)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})

}
