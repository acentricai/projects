package api

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link"
)

const (
	dialLimit = 10 * time.Second
	// For asking a port and for Gateway to record the access. Waking the Machine
	// comes before.
	checkLimit = 5 * time.Second
)

// dial opens one connection to a port of the Machine.
func (a access) dial(port uint16, deadline time.Time) (net.Conn, error) {
	ctx, cancel := context.WithDeadline(a.Context, deadline)
	defer cancel()
	conn, err := a.Machine.DialLoopback(ctx, port)
	if errors.Is(err, link.ErrNotFound) {
		return nil, problem.Unavailable.Errorf("nothing listens on port %d", port)
	}
	return conn, err
}

func (ws *workspace) checkPreview(w http.ResponseWriter, r *http.Request) {
	var in api.CheckPreview
	if err := decode(w, r, &in); err != nil {
		fail(w, r, err)
		return
	}
	if in.Port == 0 {
		fail(w, r, errPort)
		return
	}
	var out api.Preview
	err := ws.use(r, "", func(a access) error {
		deadline := time.Now().Add(checkLimit)
		conn, err := a.dial(in.Port, deadline)
		if err != nil {
			return err
		}
		err = conn.Close()
		out = api.Preview{Machine: a.ID, LeftMillis: time.Until(deadline).Milliseconds()}
		return err
	})
	reply(w, r, out, err)
}

var errPort = problem.Invalid.Errorf("a port is a number from 1 to 65535")

func (ws *workspace) connectPreview(w http.ResponseWriter, r *http.Request) {
	port, err := strconv.ParseUint(r.PathValue("port"), 10, 16)
	if err != nil || port == 0 {
		fail(w, r, errPort)
		return
	}
	want, err := id.Parse[id.Machine](r.URL.Query().Get("machine"))
	if err != nil {
		fail(w, r, err)
		return
	}
	if r.Method != http.MethodGet || !strings.EqualFold(r.Header.Get("Upgrade"), "tcp") {
		fail(w, r, problem.Invalid.Errorf("this needs an upgrade to tcp"))
		return
	}
	err = ws.use(r, want, func(a access) error {
		target, err := a.dial(uint16(port), time.Now().Add(dialLimit))
		if err != nil {
			return err
		}
		defer target.Close()
		// Ends the limits of the HTTP server too.
		client, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return err
		}
		defer client.Close()
		defer context.AfterFunc(a.Context, func() { client.Close(); target.Close() })()
		// From here on, an error can only end the connection.
		if _, err := io.WriteString(client, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n"); err != nil {
			return nil
		}
		go func() {
			_, _ = io.Copy(target, buffered) // The reader may hold the first bytes already.
			target.Close()
		}()
		_, _ = io.Copy(client, target)
		return nil
	})
	if err != nil {
		fail(w, r, err)
	}
}
