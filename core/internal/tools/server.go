package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/internal/link/protocol"
)

func (commands *Registry) handler(host id.Host) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+protocol.ToolsPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var req protocol.Request
		if !protocol.Decode(r.Body, &req) || !req.Valid() {
			http.Error(w, "invalid tools request", http.StatusBadRequest)
			return
		}
		result, err := commands.Execute(r.Context(), host, req)
		// During shutdown a cancelled long poll or membership check can
		// return a CLI error before the connection closes. Report a lost
		// session so a resumable reader can reconnect at its saved cursor.
		if r.Context().Err() != nil && (err != nil || result.ExitCode != 0) {
			http.Error(w, "tools session interrupted", http.StatusServiceUnavailable)
			return
		}
		if err != nil || !result.Valid() {
			// Handler errors can contain provider credentials and internal paths.
			http.Error(w, "command failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	})
	return mux
}

// Serve binds one authenticated Host to its own listener. No header or body
// chooses a Host. All listeners use the same registry.
func (commands *Registry) Serve(ctx context.Context, host id.Host, ln net.Listener) error {
	h := commands.handler(host)
	srv := &http.Server{Handler: h, BaseContext: func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second}
	defer srv.Close()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			srv.Close()
			return err
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
