package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link"
)

const maxBody = 32 << 10

// decode reads exactly one JSON document without unknown fields.
func decode(w http.ResponseWriter, r *http.Request, into any) error {
	return decodeUpTo(w, r, into, maxBody)
}

func decodeUpTo(w http.ResponseWriter, r *http.Request, into any, limit int64) error {
	err := json.UnmarshalRead(http.MaxBytesReader(w, r.Body, limit), into, json.RejectUnknownMembers(true))
	if large := new(http.MaxBytesError); errors.As(err, &large) {
		return problem.TooLarge.Errorf("the request may have up to %d bytes", limit)
	}
	if err != nil {
		return problem.Invalid.Errorf("the request is not valid JSON for this route")
	}
	return nil
}

// reply writes v as JSON, or the error. A nil v answers without content. Lists
// inside v may be nil and are written as [], which the types for web rely on.
func reply(w http.ResponseWriter, r *http.Request, v any, err error) {
	if err != nil {
		fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if v == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	write(w, http.StatusOK, v)
}

func write(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		slog.Error("a response cannot be encoded", "error", err)
		status, data = http.StatusInternalServerError, []byte(`{"code":"internal","message":"internal error"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n'))
}

var statuses = map[api.ErrorCode]int{
	api.CodeInvalid:     http.StatusBadRequest,
	api.CodeDenied:      http.StatusForbidden,
	api.CodeNotFound:    http.StatusNotFound,
	api.CodeConflict:    http.StatusConflict,
	api.CodeTooLarge:    http.StatusRequestEntityTooLarge,
	api.CodeBusy:        http.StatusTooManyRequests,
	api.CodeOffline:     http.StatusServiceUnavailable,
	api.CodeUnavailable: http.StatusServiceUnavailable,
	api.CodeTimeout:     http.StatusGatewayTimeout,
	api.CodeInternal:    http.StatusInternalServerError,
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	e := describe(err)
	if e.Code == api.CodeInternal && r.Context().Err() == nil {
		slog.Error("request failed", "route", r.Pattern, "error", err)
	}
	w.Header().Set("Cache-Control", "no-store")
	write(w, statuses[e.Code], e)
}

// describe decides what a caller learns about an error. The text of a problem is
// written for callers. Any other text could contain something private.
func describe(err error) api.Error {
	if k, ok := problem.Of(err); ok {
		return api.Error{Code: api.ErrorCode(k), Message: err.Error()}
	}
	for _, m := range []struct {
		err     error
		code    api.ErrorCode
		message string
	}{
		{link.ErrOffline, api.CodeOffline, "the Machine is offline"},
		{link.ErrNotFound, api.CodeNotFound, "not found on the Machine"},
		{link.ErrConflict, api.CodeConflict, "changed on the Machine meanwhile"},
		{link.ErrDenied, api.CodeDenied, "the Machine refused access"},
		{link.ErrInvalid, api.CodeInvalid, "the Machine refused the request as invalid"},
		{link.ErrUnavailable, api.CodeUnavailable, "the Machine cannot do this"},
		{context.DeadlineExceeded, api.CodeTimeout, "this took too long"},
	} {
		if errors.Is(err, m.err) {
			return api.Error{Code: m.code, Message: m.message}
		}
	}
	return api.Error{Code: api.CodeInternal, Message: "internal error"}
}
