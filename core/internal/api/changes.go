package api

import (
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

const (
	changesPage = 500
	heartbeat   = 20 * time.Second // Keeps proxies from closing a quiet stream.
)

func Changes(db *store.DB, log *events.Log) Handlers {
	return Handlers{"GET /v1/changes": func(w http.ResponseWriter, r *http.Request) {
		if err := streamChanges(w, r, db, log); err != nil && r.Context().Err() == nil {
			slog.Error("the stream of changes ended", "error", err)
		}
	}}
}

// streamChanges returns when the client leaves or something fails. The client
// then connects again and continues from the last number it has seen.
func streamChanges(w http.ResponseWriter, r *http.Request, db *store.DB, log *events.Log) error {
	asked := r.Header.Get("Last-Event-ID")
	if asked == "" {
		asked = r.URL.Query().Get("after")
	}
	after := int64(-1)
	if asked != "" {
		n, err := strconv.ParseInt(asked, 10, 64)
		if err != nil || n < 0 {
			fail(w, r, problem.Invalid.Errorf("a number of a change is expected"))
			return nil
		}
		after = n
	}
	hints := log.Hints() // From here on, because the client reads everything after the start.
	defer hints.Close()
	var head int64
	if err := db.Read(r.Context(), func(tx *store.Tx) (err error) { head, err = log.Head(tx); return err }); err != nil {
		fail(w, r, err)
		return nil
	}
	if after < 0 || after > head {
		after = head
	}
	out := http.NewResponseController(w)
	// The server's limit for reading a request would end the stream.
	if err := out.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	send := func(name string, number int64, v any) error {
		data, err := json.Marshal(v)
		if err == nil {
			_, err = fmt.Fprintf(w, "%sid: %d\ndata: %s\n\n", name, number, data)
		}
		return err
	}
	if err := send("event: start\n", after, api.ChangesStart{Number: after}); err != nil {
		return err
	}
	beat := time.NewTicker(heartbeat)
	defer beat.Stop()
	for {
		next := log.Next()
		var page []events.Change
		if err := db.Read(r.Context(), func(tx *store.Tx) (err error) { page, err = log.Changes(tx, after, changesPage); return err }); err != nil {
			return err
		}
		for _, c := range page {
			if err := send("", c.Number, api.Change{Number: c.Number, Kind: api.ObjectKind(c.Kind), ID: c.ID, Project: c.Project}); err != nil {
				return err
			}
			after = c.Number
		}
		if err := out.Flush(); err != nil {
			return err
		}
		if len(page) == changesPage {
			continue
		}
		for waiting := true; waiting; {
			select {
			case <-next:
				waiting = false
			case <-hints.New:
				for _, c := range hints.Take() {
					if err := send("", after, api.Change{Number: after, Kind: api.ObjectKind(c.Kind), ID: c.ID, Project: c.Project}); err != nil {
						return err
					}
				}
				if err := out.Flush(); err != nil {
					return err
				}
			case <-beat.C:
				if _, err := fmt.Fprint(w, ":\n\n"); err != nil {
					return err
				}
				if err := out.Flush(); err != nil {
					return err
				}
			case <-r.Context().Done():
				return nil
			}
		}
	}
}
