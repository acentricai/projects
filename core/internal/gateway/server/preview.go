package server

import (
	"context"
	"encoding/json/v2"
	"errors"
	"mime"
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/gateway/devices"
	"github.com/acentricai/projects/core/internal/gateway/previews"
)

// Core has this route too, for Gateway alone. It tells which Machine is behind the
// port. Browsers get Gateway's answer instead, a previews.Ticket.
const openPreview = "POST /v1/projects/{project}/members/{member}/previews"

func (s *Server) openPreview(w http.ResponseWriter, r *http.Request, d devices.Device) {
	var in struct {
		Port      uint16 `json:"port"`
		Preparing string `json:"preparing,omitzero"`
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		fail(w, http.StatusUnsupportedMediaType, api.CodeInvalid, "JSON is expected")
		return
	}
	if json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 1024), &in, json.RejectUnknownMembers(true)) != nil || in.Port == 0 {
		fail(w, http.StatusBadRequest, api.CodeInvalid, "a port is a number from 1 to 65535")
		return
	}
	ticket, err := s.previews.Open(r.Context(), d.ID, previews.Member{Project: r.PathValue("project"), ID: r.PathValue("member")}, in.Port, in.Preparing)
	if errors.Is(context.Cause(r.Context()), devices.ErrSignedOut) {
		err = devices.ErrSignedOut
	}
	if err != nil {
		failed(w, err)
		return
	}
	if ticket.Preparing != "" {
		reply(w, http.StatusAccepted, ticket)
		return
	}
	reply(w, http.StatusOK, ticket)
}

func (s *Server) previewAllowed(w http.ResponseWriter, r *http.Request) {
	ok, err := s.previews.Allowed(r.Context(), r.URL.Query().Get("domain"))
	if err != nil {
		failed(w, err)
		return
	}
	if !ok {
		fail(w, http.StatusForbidden, api.CodeDenied, "no preview has this address")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
