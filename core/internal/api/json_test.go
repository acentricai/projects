package api

import (
	"net/http/httptest"
	"testing"

	"github.com/acentricai/projects/core/api"
)

func TestReplyAt(t *testing.T) {
	w := httptest.NewRecorder()
	replyAt(w, httptest.NewRequest("GET", "/", nil), 42, []api.Project{})
	if w.Code != 200 || w.Header().Get("Projects-Change") != "42" || w.Body.String() != "[]\n" {
		t.Fatal(w.Code, w.Header(), w.Body)
	}
}

func TestStaleEdit(t *testing.T) {
	w := httptest.NewRecorder()
	failStale(w, api.Owner{Name: "A", Revision: 3})
	const want = `{"code":"conflict","message":"this was changed meanwhile","current":{"name":"A","avatar":{},"timezone":"","revision":3}}` + "\n"
	if w.Code != 409 || w.Body.String() != want {
		t.Fatal(w.Code, w.Body)
	}
}
