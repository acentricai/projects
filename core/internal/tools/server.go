package tools

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/internal/link/protocol"
)

// Serve binds one authenticated Host to one tools listener. Invocation names
// a command; it never chooses a Host. Only the connectivity probe is available
// until the command registry is installed.
func Serve(ctx context.Context, _ id.Host, ln net.Listener) error {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+protocol.ToolsPath, func(w http.ResponseWriter, r *http.Request) {
		var req protocol.Request
		if !protocol.Decode(r.Body, &req) || !req.Valid() || len(req.Args) != 1 || req.Args[0] != "ping" || req.Stdin != nil {
			http.Error(w, "invalid tools request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.Result{Stdout: []byte(protocol.Pong)})
	})
	srv := http.Server{Handler: mux, BaseContext: func(net.Listener) context.Context { return ctx }, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second}
	defer srv.Close()
	return srv.Serve(ln)
}
