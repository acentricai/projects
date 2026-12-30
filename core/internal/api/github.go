package api

import (
	"context"
	"net/http"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/github"
)

func GitHub(g *github.Service) Handlers {
	settings := func(w http.ResponseWriter, r *http.Request) {
		label, err := clientLabel(r)
		if err != nil {
			fail(w, r, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		if r.Method == http.MethodPost {
			if err := g.Check(ctx); err != nil {
				fail(w, r, err)
				return
			}
		}
		s, err := g.Settings(ctx, label)
		if err != nil {
			fail(w, r, err)
			return
		}
		out := api.GitHubSettings{AccessURL: g.AccessURL()}
		for _, a := range s.Accounts {
			account := api.GitHubAccount{ID: a.ID, Name: a.Login, Connected: a.Connected}
			if a.Picture != "" {
				account.Picture = "/v1/github/picture/" + a.Picture
			}
			out.Accounts = append(out.Accounts, account)
		}
		if login := s.Login; login != nil {
			out.Login = &api.GitHubLogin{
				ID: login.ID, Account: login.Account, Status: api.GitHubLoginStatus(login.Status), Problem: login.Problem,
				URL: login.URL, UserCode: login.UserCode, ExpiresAt: login.ExpiresAt,
			}
		}
		replyAt(w, r, s.Number, out)
	}
	return Handlers{
		"GET /v1/github":        settings,
		"POST /v1/github/check": settings,
		"GET /v1/github/picture/{version}": func(w http.ResponseWriter, r *http.Request) {
			data, kind, err := g.Picture(r.Context(), r.PathValue("version"))
			if err != nil {
				fail(w, r, err)
				return
			}
			w.Header().Set("Content-Type", kind)
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			_, _ = w.Write(data)
		},
		"POST /v1/github/sign-in": func(w http.ResponseWriter, r *http.Request) {
			var in api.GitHubSignIn
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			label, err := clientLabel(r)
			if err != nil {
				fail(w, r, err)
				return
			}
			reply(w, r, nil, g.Start(r.Context(), label, in.Account))
		},
		"DELETE /v1/github/sign-in/{login}": func(w http.ResponseWriter, r *http.Request) {
			label, err := clientLabel(r)
			if err != nil {
				fail(w, r, err)
				return
			}
			reply(w, r, nil, g.Cancel(r.Context(), label, r.PathValue("login")))
		},
		"DELETE /v1/github/{account}": func(w http.ResponseWriter, r *http.Request) {
			reply(w, r, nil, g.Disconnect(r.Context(), r.PathValue("account"), r.URL.Query().Get("next")))
		},
	}
}
