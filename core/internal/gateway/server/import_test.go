package server

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/acentricai/projects/core/internal/gateway"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

// TEMPORARY, like gateway/import.go. The database was written by the program Gateway of
// December 2026, in the name of origin: a laptop with an open preview, and a phone that
// was removed while Core was down. The bubble has the year 2000, so nothing expires.
func TestImportOfOldGateway(t *testing.T) {
	const (
		laptop  = "nZHT0yp8cHXJohu2QAmUI7iAB6ySksaLIr30wvf0aAY"
		phone   = "nfeIQ4tMk6s1t0M0UUNiTR8J1MRdl1x1yKEcYttyebk"
		phoneID = "CMTFZJG3F4QOKAZBV4RFJRLHQY"
		preview = "p-3dc0bb930e125905779145b673205da2.preview.projects.example.test"
	)
	old, err := os.ReadFile("testdata/gateway.db")
	check(t, err)
	synctest.Test(t, func(t *testing.T) {
		dir := storetest.Dir(t)
		var s *Server
		dropped := make(chan string, 10)
		start := func() (stop func()) {
			t.Helper()
			db, err := store.Open(t.Context(), dir, gateway.Schema)
			check(t, err)
			check(t, gateway.Import(t.Context(), db, dir))
			if left, _ := filepath.Glob(filepath.Join(dir, "gateway-import.db*")); len(left) > 0 {
				t.Fatal("the copy is still there", left)
			}
			s, err = build(Config{Origin: origin, DB: db, Routes: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				dropped <- r.Method + " " + r.URL.Path
				w.WriteHeader(http.StatusNoContent)
			})}, testRoutes)
			check(t, err)
			return func() { check(t, db.Close()) }
		}
		signedIn := func(token, want string) {
			t.Helper()
			call(t, s, &http.Cookie{Name: "__Host-projects", Value: token}, "GET", "/api/session", "", want)
		}
		previewKnows := func(want bool) {
			t.Helper()
			r := httptest.NewRequest("GET", "/preview-allowed?domain="+preview, nil)
			r.Host = "127.0.0.1:8788"
			w := httptest.NewRecorder()
			if s.ServeHTTP(w, r); (w.Code == http.StatusNoContent) != want {
				t.Fatalf("preview: %d", w.Code)
			}
		}
		put := func() { t.Helper(); check(t, os.WriteFile(filepath.Join(dir, "gateway-import.db"), old, 0600)) }

		put()
		stop := start()
		signedIn(laptop, "200")
		signedIn(phone, "401 signed_out")
		previewKnows(true)
		ctx, cancel := context.WithCancel(t.Context())
		go s.Run(ctx)
		if got := <-dropped; got != "DELETE /v1/clients/"+phoneID {
			t.Fatal(got)
		}
		cancel()
		synctest.Wait()
		_, later := pairBrowser(t, s)
		stop()

		stop = start() // Without a copy everything stays.
		signedIn(laptop, "200")
		signedIn(later.Value, "200")
		call(t, s, later, "DELETE", "/api/devices/NPO6TFOBFRPS24TTLEWIJFYYKQ", "", "204")
		stop()
		stop = start()
		signedIn(laptop, "401 signed_out")
		previewKnows(false)
		stop()

		put() // After going back to the old program, its list counts.
		stop = start()
		signedIn(laptop, "200")
		signedIn(phone, "401 signed_out")
		signedIn(later.Value, "401 signed_out")
		previewKnows(true)
		stop()

		put() // Releases before December did not note whose Machine a preview shows.
		copied, err := sql.Open("sqlite", filepath.Join(dir, "gateway-import.db"))
		check(t, err)
		_, err = copied.Exec(`UPDATE previews SET member=''`)
		check(t, err)
		check(t, copied.Close())
		stop = start()
		signedIn(laptop, "200")
		previewKnows(false)
		stop()
	})
}

func TestImportRefusesDamage(t *testing.T) {
	dir := storetest.Dir(t)
	db, err := store.Open(t.Context(), dir, gateway.Schema)
	check(t, err)
	defer db.Close()
	file := filepath.Join(dir, "gateway-import.db")
	check(t, os.WriteFile(file, []byte("this is not a database, however long you look at it"), 0600))
	if gateway.Import(t.Context(), db, dir) == nil {
		t.Fatal("accepted anything")
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal("threw the copy away", err)
	}
}
