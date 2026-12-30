package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

var expiring = grant{Scope: "repo", AccessToken: "initial", RefreshToken: "one-use", ExpiresIn: 600}

func TestConcurrentRefresh(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	g := service(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" {
			fmt.Fprint(w, `{"id":42,"login":"fixture"}`)
			return
		}
		calls.Add(1)
		cancel()
		if r.Context().Err() != nil {
			t.Error("caller cancelled one-use refresh")
		}
		fmt.Fprint(w, `{"access_token":"updated","refresh_token":"new","expires_in":3600}`)
	})
	id, err := g.save(ctx, expiring, "")
	must(t, err)
	var wg sync.WaitGroup
	wg.Go(func() {
		if token, err := g.token(ctx, id, ""); err != nil || token != "updated" {
			t.Error("cancelled the first refresh", err)
		}
	})
	<-ctx.Done()
	for i := range 16 {
		wg.Go(func() {
			token, err := g.token(t.Context(), id, "")
			if err != nil || token != "updated" {
				t.Errorf("renewal %d failed: %v", i, err)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal("wrong number of renewals")
	}
}

func TestRefreshDoesNotReplaceReconnect(t *testing.T) {
	for _, reply := range []string{`{"access_token":"stale"}`, `{"error":"bad_refresh_token"}`} {
		t.Run("delayed", func(t *testing.T) {
			ctx := t.Context()
			g := service(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/user" {
					fmt.Fprint(w, `{"id":42,"login":"fixture"}`)
					return
				}
				fmt.Fprint(w, reply)
			})
			id, err := g.save(ctx, expiring, "")
			must(t, err)
			reached, release := faulttest.Block(t, "github/refresh/after-send")
			done := make(chan error, 1)
			go func() { _, err := g.Environment(ctx); done <- err }()
			<-reached
			_, err = g.save(ctx, grant{Scope: "repo", AccessToken: "reconnected"}, id)
			must(t, err)
			release()
			if <-done == nil {
				t.Fatal("stale refresh should fail dispatch")
			}
			if env, err := g.Environment(ctx); err != nil || env["GH_TOKEN"] != "reconnected" {
				t.Fatal("lost reconnect", err)
			}
		})
	}
}

func TestCheckRetriesRejection(t *testing.T) {
	ctx := t.Context()
	var reject atomic.Bool
	g := service(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" {
			if !reject.Load() {
				fmt.Fprint(w, `{"id":42,"login":"original"}`)
				return
			}
			if r.Header.Get("Authorization") != "Bearer renewed" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"id":42,"login":"renamed"}`)
			return
		}
		fmt.Fprint(w, `{"access_token":"renewed","scope":"repo"}`)
	})
	_, err := g.save(ctx, grant{Scope: "repo", AccessToken: "initial", RefreshToken: "one-use"}, "")
	must(t, err)
	reject.Store(true)
	must(t, g.Check(ctx))
	if a := settings(t, g).Accounts[0]; !a.Connected || a.Login != "renamed" {
		t.Fatal("did not renew and retry /user")
	}
}

func TestLostRefresh(t *testing.T) {
	ctx := t.Context()
	if point := os.Getenv("GITHUB_CRASH_AT"); point != "" {
		db, err := store.Open(ctx, os.Getenv("GITHUB_CRASH_DIR"), events.Schema, Schema)
		must(t, err)
		g := New(ctx, db, events.New(), Production)
		g.http.Transport = transport(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/user" {
				fmt.Fprint(w, `{"id":42,"login":"fixture"}`)
				return
			}
			fmt.Fprint(w, `{"access_token":"updated"}`)
		})
		_, err = g.save(ctx, expiring, "")
		must(t, err)
		faulttest.StopAt(point)
		_, _ = g.Environment(ctx)
		t.Fatal("missed crash point")
	}
	for _, point := range []string{"github/refresh/before-send", "github/refresh/after-send"} {
		t.Run(point, func(t *testing.T) {
			dir := storetest.Dir(t)
			cmd := exec.Command(os.Args[0], "-test.run=^TestLostRefresh$")
			cmd.Env = append(os.Environ(), "GITHUB_CRASH_AT="+point, "GITHUB_CRASH_DIR="+dir)
			err := cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("missing crash: %v", err)
			}
			db, err := store.Open(ctx, dir, events.Schema, Schema)
			must(t, err)
			defer db.Close()
			g := New(ctx, db, events.New(), Production)
			defer g.Close()
			g.http.Transport = transport(func(w http.ResponseWriter, r *http.Request) { t.Fatal("replayed one-use token") })
			must(t, g.Recover(ctx))
			if a := settings(t, g).Accounts[0]; a.Connected {
				t.Fatal("not marked for reconnect")
			}
			if env, err := g.Environment(ctx); err != nil || len(env) != 0 {
				t.Fatal("lost grant exposed to a command")
			}
		})
	}
}
