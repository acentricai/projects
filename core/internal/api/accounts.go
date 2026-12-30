package api

import (
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

func accountView(s *accounts.Service, a accounts.Account) api.Account {
	v := s.Observation(a.ID)
	return api.Account{ID: a.ID, Name: a.Name, Provider: api.AccountProvider(a.Provider), Revision: a.Revision, Compaction: a.Compaction,
		State: api.AccountState(v.State), Email: v.Email, Plan: v.Plan, Workspace: v.Workspace, Problem: v.Problem}
}

func Accounts(db *store.DB, s *accounts.Service) Handlers {
	return Handlers{
		"GET /v1/accounts": func(w http.ResponseWriter, r *http.Request) {
			label, err := clientLabel(r)
			if err != nil {
				fail(w, r, err)
				return
			}
			var out api.AccountSettings
			var head int64
			err = db.Read(r.Context(), func(tx *store.Tx) error {
				v, n, err := s.Login(tx, label)
				if err != nil {
					return err
				}
				head = n
				if v != nil {
					out.Login = &api.AccountLogin{
						ID: v.ID, Provider: api.AccountProvider(v.Provider), Account: v.Account,
						Flow: api.AccountFlow(v.Flow), Status: api.AccountLoginStatus(v.Status),
						URL: v.URL, UserCode: v.UserCode, ExpiresAt: v.ExpiresAt, Problem: v.Problem,
					}
				}
				all, err := accounts.List(tx)
				if err != nil {
					return err
				}
				for _, a := range all {
					out.Accounts = append(out.Accounts, accountView(s, a))
				}
				return nil
			})
			if err != nil {
				fail(w, r, err)
				return
			}
			replyAt(w, r, head, out)
		},
		"GET /v1/accounts/{account}": func(w http.ResponseWriter, r *http.Request) {
			a, err := s.Inspect(r.Context(), id.Account(r.PathValue("account")))
			reply(w, r, accountView(s, a), err)
		},
		"POST /v1/accounts/{account}/sign-out": func(w http.ResponseWriter, r *http.Request) {
			a, err := s.SignOut(r.Context(), id.Account(r.PathValue("account")))
			reply(w, r, accountView(s, a), err)
		},
		"POST /v1/account-logins": func(w http.ResponseWriter, r *http.Request) {
			var in api.AccountSignIn
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			label, err := clientLabel(r)
			if err == nil {
				err = s.StartLogin(r.Context(), label, string(in.Provider), in.Account, provider.SignInFlow(in.Flow))
			}
			reply(w, r, nil, err)
		},
		"POST /v1/account-logins/{login}": func(w http.ResponseWriter, r *http.Request) {
			var in api.AccountCode
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			label, err := clientLabel(r)
			if err == nil {
				err = s.Submit(label, r.PathValue("login"), in.Code)
			}
			reply(w, r, nil, err)
		},
		"DELETE /v1/account-logins/{login}": func(w http.ResponseWriter, r *http.Request) {
			label, err := clientLabel(r)
			if err == nil {
				s.CancelLogin(label, r.PathValue("login"))
			}
			reply(w, r, nil, err)
		},
	}
}
